package metastore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Actor는 변경을 한 사람이다. 사람이 하는 변경은 모두 Actor를 받으며, 비어 있으면 DB가 기록을 거부해 변경도 되지 않는다.
// worker가 부르는 메서드는 Actor를 받지 않고 감사 로그에 적지도 않는다.
type Actor string

// AdminCommand는 서버에서 admin 명령을 실행한 사람이다. 계정의 이름은 _로 시작할 수 없어 겹치지 않는다.
const AdminCommand Actor = "_admin"

// 감사 로그의 action이다. 저장된 기록과 맞아야 하므로 값을 바꾸지 않는다.
const (
	actionLogin         = "login"
	actionLoginFailed   = "login.failed"
	actionLogout        = "logout"
	actionRuleCreate    = "rule.create"
	actionRuleUpdate    = "rule.update"
	actionRuleDelete    = "rule.delete"
	actionRuleRun       = "rule.run"
	actionAlertStatus   = "alert.status"
	actionAlertAssignee = "alert.assignee"
	actionAlertNote     = "alert.note"
	actionUserCreate    = "user.create"
	actionUserPassword  = "user.password"
	actionUserDisable   = "user.disable"
	actionTokenCreate   = "token.create"
	actionTokenDisable  = "token.disable"
)

const (
	// maxAuditedFailures는 계정 하나에, 그리고 없는 아이디를 모두 합쳐 한 시간에 적는 로그인 실패의 수다.
	// 계정마다 따로 세어, 없는 아이디로 채워도 있는 계정을 노린 시도가 가려지지 않는다.
	maxAuditedFailures = 30
	// MaxAuditEntries는 한 번에 읽는 감사 로그의 수다.
	MaxAuditEntries = 1000
)

// change는 변경과 그 기록을 한 트랜잭션에서 한다. fn이 오류를 반환하면 둘 다 남지 않는다.
// READ COMMITTED여야 잠금을 기다린 뒤의 문장이 그동안 바뀐 행을 볼 수 있다.
// fn에서 문장을 묶어 보내지 않는다. 그래야 연결이 멈췄을 때 idle_in_transaction_session_timeout이 잠금을 푼다.
func (s *Store) change(ctx context.Context, action string, fn func(tx pgx.Tx) error) error {
	if err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn); err != nil {
		return fmt.Errorf("%s: %w", action, safeError(ctx, err))
	}
	return nil
}

// audit은 변경 하나를 적는다. 바꾼 행을 잠근 채 그 뒤의 문장으로 적으므로, 같은 대상의 기록은 바꾼 순서대로 남는다.
// detail에 비밀번호, 토큰, 세션, 메모의 내용을 넣지 않는다.
func (s *Store) audit(ctx context.Context, tx pgx.Tx, by Actor, action, target string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	_, err := tx.Exec(ctx, "INSERT INTO audit_log (at, actor, action, target, detail) VALUES ("+s.clock+", $1, $2, $3, $4)",
		string(by), action, target, detail)
	return err
}

// LoginFailed는 실패한 로그인을 적는다. 계정이 없으면 username을 적지 않는다. 아이디 칸에 비밀번호를 넣었을 수 있다.
// 한 시간에 maxAuditedFailures건까지만 적고 마지막 것에 limit_reached를 남긴다.
//
// 없는 아이디의 상한을 먼저 채우면 적는지에 따라 걸리는 시간이 달라 계정이 있는지 알 수 있다. 그래서 상한에 닿아도 똑같이 적은 뒤
// 되돌리고, commit이 디스크를 기다리지 않게 한다. 대신 DB가 죽으면 직전 1초쯤의 실패 기록은 사라질 수 있다.
func (s *Store) LoginFailed(ctx context.Context, username string) error {
	if checkName(username) != nil { // PostgreSQL이 받지 못하는 값일 수 있다.
		username = ""
	}
	err := s.change(ctx, "record failed login", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL synchronous_commit = off"); err != nil {
			return err
		}
		var full bool
		// 잠그지 않고 센다. 동시에 실패하면 그 수만큼 상한을 넘을 수 있지만 다음부터는 막힌다.
		err := tx.QueryRow(ctx, `
			WITH account AS (SELECT (SELECT username FROM users WHERE username = $1) AS name),
			recent AS (
				SELECT count(*) AS n FROM audit_log
				WHERE at > `+s.clock+` - interval '1 hour' AND action = $2 AND actor IS NOT DISTINCT FROM (SELECT name FROM account)
			)
			INSERT INTO audit_log (at, actor, action, target, detail)
			SELECT `+s.clock+`, name, $2, '', CASE WHEN n + 1 >= $3 THEN '{"limit_reached": true}' ELSE '{}' END::jsonb
			FROM account, recent
			RETURNING (SELECT n >= $3 FROM recent)`, username, actionLoginFailed, maxAuditedFailures).Scan(&full)
		if err == nil && full {
			return errAuditFull
		}
		return err
	})
	if errors.Is(err, errAuditFull) {
		return nil
	}
	return err
}

// AuditEntry는 감사 로그 한 건이다.
type AuditEntry struct {
	At     time.Time
	Actor  string // 없는 아이디로 실패한 로그인이면 비어 있다.
	Action string
	Target string
	Detail string // JSON 객체
}

// AuditFilter에서 값이 없는 조건은 적용하지 않는다.
type AuditFilter struct {
	Actor    string
	From, To *time.Time // From은 포함하고 To는 포함하지 않는다.
	Limit    int        // 1~MaxAuditEntries
}

// ListAudit은 감사 로그를 최근 것부터 반환한다. Limit보다 더 있으면 more가 true다.
func (s *Store) ListAudit(ctx context.Context, f AuditFilter) (entries []AuditEntry, more bool, err error) {
	var v validator
	v.check(f.Limit >= 1 && f.Limit <= MaxAuditEntries, "limit", "must be between 1 and %d", MaxAuditEntries)
	if err := v.err(); err != nil {
		return nil, false, err
	}
	rows, _ := s.pool.Query(ctx, `
		SELECT at, coalesce(actor, '') AS actor, action, target, detail::text AS detail FROM audit_log
		WHERE ($1 = '' OR actor = $1) AND at >= coalesce($2::timestamptz, '-infinity') AND at < coalesce($3::timestamptz, 'infinity')
		ORDER BY at DESC, id DESC LIMIT $4`, f.Actor, f.From, f.To, f.Limit+1)
	entries, err = pgx.CollectRows(rows, pgx.RowToStructByName[AuditEntry])
	if err != nil {
		return nil, false, fmt.Errorf("list audit log: %w", safeError(ctx, err))
	}
	if len(entries) > f.Limit {
		return entries[:f.Limit], true, nil
	}
	return entries, false, nil
}
