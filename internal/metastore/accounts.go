package metastore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
func (s *Store) CreateUser(ctx context.Context, username string, p auth.Password) error {
	return s.create(ctx, "create user", username, `
		INSERT INTO users (username, password_salt, password_iterations, password_hash, created_at, updated_at)
		SELECT $1, $2, $3, $4, now, now FROM (SELECT `+s.clock+` AS now) t
		ON CONFLICT DO NOTHING`, username, p.Salt, p.Iterations, p.Hash)
}

// CreateIngestToken은 digest로 확인할 수집 토큰을 더한다. 끈 토큰을 포함해 같은 이름이 있으면 ErrExists다.
func (s *Store) CreateIngestToken(ctx context.Context, name string, digest []byte) error {
	return s.create(ctx, "create ingest token", name,
		"INSERT INTO ingest_tokens (name, token_hash, created_at) VALUES ($1, $2, "+s.clock+") ON CONFLICT DO NOTHING", name, digest)
}

func (s *Store) create(ctx context.Context, action, name, query string, args ...any) error {
	if err := checkName(name); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, query, args...)
	return changed(ctx, action, tag, err, ErrExists)
}

func changed(ctx context.Context, action string, tag pgconn.CommandTag, err, none error) error {
	if err == nil && tag.RowsAffected() == 0 {
		err = none
	}
	if err != nil {
		return fmt.Errorf("%s: %w", action, safeError(ctx, err))
	}
	return nil
}

// SetPassword는 비밀번호를 바꾸고 그 계정의 세션을 모두 끝낸다. 끈 계정이면 다시 켠다.
func (s *Store) SetPassword(ctx context.Context, username string, p auth.Password) error {
	return s.updateUser(ctx, "set password", username, `
		UPDATE users SET password_salt = $2, password_iterations = $3, password_hash = $4, disabled_at = NULL, updated_at = `+s.clock+`
		WHERE username = $1`, p.Salt, p.Iterations, p.Hash)
}

// DisableUser는 계정을 끄고 그 계정의 세션을 모두 끝낸다.
func (s *Store) DisableUser(ctx context.Context, username string) error {
	return s.updateUser(ctx, "disable user", username,
		"UPDATE users SET disabled_at = coalesce(disabled_at, "+s.clock+"), updated_at = "+s.clock+" WHERE username = $1")
}

func (s *Store) updateUser(ctx context.Context, action, username, query string, args ...any) error {
	// 계정을 먼저 바꿔야 한다. CreateSession은 계정을 잠그므로, 지우는 문장은 그보다 먼저 만든 세션을 모두 본다.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, query, append([]any{username}, args...)...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, "DELETE FROM sessions WHERE username = $1", username)
		return err
	})
	if err != nil {
		return fmt.Errorf("%s: %w", action, safeError(ctx, err))
	}
	return nil
}

// DisableIngestToken은 토큰을 끈다.
func (s *Store) DisableIngestToken(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE ingest_tokens SET disabled_at = coalesce(disabled_at, "+s.clock+") WHERE name = $1", name)
	return changed(ctx, "disable ingest token", tag, err, ErrNotFound)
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
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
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
		_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE token_hash IN (
			SELECT token_hash FROM sessions WHERE expires_at <= `+s.clock+` OR token_hash = $1 FOR UPDATE SKIP LOCKED)`, previous)
		return err
	})
	if err != nil {
		return fmt.Errorf("create session: %w", safeError(ctx, err))
	}
	return nil
}

// SessionUser는 끝나지 않은 세션의 계정을 찾는다. 없으면 ErrNotFound다. 계정을 끄면 세션이 지워지므로 계정은 다시 보지 않는다.
func (s *Store) SessionUser(ctx context.Context, digest []byte) (username string, err error) {
	err = s.pool.QueryRow(ctx, "SELECT username FROM sessions WHERE token_hash = $1 AND expires_at > "+s.clock, digest).Scan(&username)
	return username, found(ctx, "read session", err)
}

// DeleteSession은 세션을 끝낸다. 이미 없어도 오류가 아니다.
func (s *Store) DeleteSession(ctx context.Context, digest []byte) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE token_hash = $1", digest); err != nil {
		return fmt.Errorf("delete session: %w", safeError(ctx, err))
	}
	return nil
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
