package metastore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"minisiem/internal/auth"
	"minisiem/internal/event"
)

// 대소문자나 전각 문자만 다른 이름은 사람이 구별하지 못한다.
var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func checkName(name string) error {
	if accountName.MatchString(name) {
		return nil
	}
	return event.ValidationError{{Field: "name", Message: "must be 1 to 64 of a-z, 0-9, '.', '_', '-', starting with a letter or digit"}}
}

// CreateUser는 계정을 만든다. 끈 계정을 포함해 같은 이름이 있으면 ErrExists다.
func (s *Store) CreateUser(ctx context.Context, by Actor, username string, p auth.Password) error {
	return s.create(ctx, "create user", by, actionUserCreate, username, `
		INSERT INTO users (username, password_salt, password_iterations, password_hash, created_at, updated_at)
		SELECT $1, $2, $3, $4, now, now FROM (SELECT `+s.clock+` AS now) t
		ON CONFLICT DO NOTHING`, username, p.Salt, p.Iterations, p.Hash)
}

// CreateIngestToken은 digest로 확인할 수집 토큰을 더한다. 끈 토큰을 포함해 같은 이름이 있으면 ErrExists다.
func (s *Store) CreateIngestToken(ctx context.Context, by Actor, name string, digest []byte) error {
	return s.create(ctx, "create ingest token", by, actionTokenCreate, name,
		"INSERT INTO ingest_tokens (name, token_hash, created_at) VALUES ($1, $2, "+s.clock+") ON CONFLICT DO NOTHING", name, digest)
}

func (s *Store) create(ctx context.Context, step string, by Actor, action, name, query string, args ...any) error {
	if err := checkName(name); err != nil {
		return err
	}
	return s.change(ctx, step, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrExists
		}
		return s.audit(ctx, tx, by, action, name, nil)
	})
}

// SetPassword는 비밀번호를 바꾸고 그 계정의 세션을 모두 끝낸다. 끈 계정이면 다시 켠다.
func (s *Store) SetPassword(ctx context.Context, by Actor, username string, p auth.Password) error {
	return s.updateUser(ctx, "set password", by, actionUserPassword, username, `
		UPDATE users SET password_salt = $2, password_iterations = $3, password_hash = $4, disabled_at = NULL, updated_at = `+s.clock+`
		WHERE username = $1 RETURNING old.disabled_at IS NOT NULL`, p.Salt, p.Iterations, p.Hash)
}

// DisableUser는 계정을 끄고 그 계정의 세션을 모두 끝낸다. 이미 끈 계정이면 감사 로그에 적지 않는다.
func (s *Store) DisableUser(ctx context.Context, by Actor, username string) error {
	return s.updateUser(ctx, "disable user", by, actionUserDisable, username,
		"UPDATE users SET disabled_at = coalesce(disabled_at, "+s.clock+"), updated_at = "+s.clock+
			" WHERE username = $1 RETURNING old.disabled_at IS NOT NULL")
}

// updateUser의 query는 바꾸기 전에 꺼져 있었는지를 반환한다.
func (s *Store) updateUser(ctx context.Context, step string, by Actor, action, username, query string, args ...any) error {
	// 계정을 먼저 바꿔야 한다. CreateSession은 계정을 잠그므로, 지우는 문장은 그보다 먼저 만든 세션을 모두 본다.
	return s.change(ctx, step, func(tx pgx.Tx) error {
		var disabled bool
		err := tx.QueryRow(ctx, query, append([]any{username}, args...)...).Scan(&disabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE username = $1", username); err != nil {
			return err
		}
		var detail map[string]any
		if disabled {
			if action == actionUserDisable {
				return nil
			}
			detail = map[string]any{"enabled": [2]bool{false, true}}
		}
		return s.audit(ctx, tx, by, action, username, detail)
	})
}

// DisableIngestToken은 토큰을 끈다. 이미 끈 토큰이면 감사 로그에 적지 않는다.
func (s *Store) DisableIngestToken(ctx context.Context, by Actor, name string) error {
	return s.change(ctx, "disable ingest token", func(tx pgx.Tx) error {
		var disabled bool
		err := tx.QueryRow(ctx, "UPDATE ingest_tokens SET disabled_at = coalesce(disabled_at, "+s.clock+") WHERE name = $1 RETURNING old.disabled_at IS NOT NULL",
			name).Scan(&disabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || disabled {
			return err
		}
		return s.audit(ctx, tx, by, actionTokenDisable, name, nil)
	})
}

// UserPassword는 로그인할 수 있는 계정의 비밀번호를 읽는다. 없거나 끈 계정이면 ErrNotFound다.
func (s *Store) UserPassword(ctx context.Context, username string) (auth.Password, error) {
	var p auth.Password
	if checkName(username) != nil {
		return p, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, "SELECT password_salt, password_iterations, password_hash FROM users WHERE username = $1 AND disabled_at IS NULL",
		username).Scan(&p.Salt, &p.Iterations, &p.Hash)
	return p, found(ctx, "read user", err)
}

// CreateSession은 verified가 아직 그 계정의 비밀번호일 때만 세션을 만든다. 그사이 바꾸거나 껐으면 ErrNotFound다.
// 만료된 세션과 같은 브라우저가 쓰던 세션인 previous도 지운다.
func (s *Store) CreateSession(ctx context.Context, username string, verified auth.Password, digest, previous []byte, ttl time.Duration) error {
	return s.change(ctx, "create session", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			WITH account AS (
				SELECT username FROM users WHERE username = $1 AND password_hash = $2 AND disabled_at IS NULL FOR SHARE
			)
			INSERT INTO sessions (token_hash, username, created_at, expires_at)
			SELECT $3, username, now, now + $4::interval FROM account, (SELECT `+s.clock+` AS now) t`, username, verified.Hash, digest, ttl)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		// 함께 로그인하는 요청이 같은 행을 다른 순서로 지우며 서로 기다리지 않게 한다.
		if _, err = tx.Exec(ctx, `DELETE FROM sessions WHERE token_hash IN (
			SELECT token_hash FROM sessions WHERE expires_at <= `+s.clock+` OR token_hash = $1 FOR UPDATE SKIP LOCKED)`, previous); err != nil {
			return err
		}
		return s.audit(ctx, tx, Actor(username), actionLogin, "", nil)
	})
}

// SessionUser는 끝나지 않은 세션의 계정을 찾는다. 없으면 ErrNotFound다. 계정을 끄면 세션이 지워지므로 계정은 다시 보지 않는다.
func (s *Store) SessionUser(ctx context.Context, digest []byte) (username string, err error) {
	err = s.pool.QueryRow(ctx, "SELECT username FROM sessions WHERE token_hash = $1 AND expires_at > "+s.clock, digest).Scan(&username)
	return username, found(ctx, "read session", err)
}

// DeleteSession은 세션을 끝내고 그 세션의 계정이 로그아웃한 것으로 적는다. 이미 없으면 적지 않으며 오류도 아니다.
func (s *Store) DeleteSession(ctx context.Context, digest []byte) error {
	return s.change(ctx, "delete session", func(tx pgx.Tx) error {
		var username Actor
		err := tx.QueryRow(ctx, "DELETE FROM sessions WHERE token_hash = $1 RETURNING username", digest).Scan(&username)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, username, actionLogout, "", nil)
	})
}

// CheckIngestToken은 쓸 수 있는 토큰인지 본다. 없거나 끈 토큰이면 ErrNotFound다.
func (s *Store) CheckIngestToken(ctx context.Context, digest []byte) error {
	var one int
	return found(ctx, "read ingest token",
		s.pool.QueryRow(ctx, "SELECT 1 FROM ingest_tokens WHERE token_hash = $1 AND disabled_at IS NULL", digest).Scan(&one))
}

func found(ctx context.Context, action string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("%s: %w", action, safeError(ctx, err))
	}
	return nil
}
