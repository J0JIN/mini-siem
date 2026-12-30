package metastore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// RuleSpec은 사용자가 정하는 규칙의 내용이다.
type RuleSpec struct {
	Name            string
	Description     string
	Enabled         bool
	Query           string // 길이만 확인한다. 문법은 호출하는 쪽이 검증한다.
	WindowSeconds   int32
	Threshold       int32
	GroupBy         string // 비어 있으면 그룹을 나누지 않는다.
	DistinctField   string // 비어 있으면 이벤트 수를, 있으면 이 필드의 서로 다른 값의 수를 Threshold와 비교한다.
	Severity        int16
	CooldownSeconds int32
	ScheduleSeconds int32
	SingleAlert     bool // 억제 시간 안에 걸린 그룹을 Alert 하나에 모은다. GroupBy가 있어야 한다.
}

// Rule은 저장된 규칙이다.
type Rule struct {
	ID string
	RuleSpec
	CreatedAt time.Time
	UpdatedAt time.Time
	LastRun   *Run // 끝난 실행이 없으면 nil이다. Claim에서는 읽지 않는다.
}

// Run은 끝난 실행 하나다. ErrorCode가 비어 있으면 성공이다.
type Run struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	ErrorCode  string    `json:"error_code"`
}

// lastRunColumn은 규칙마다 (rule_id, id) 인덱스의 마지막 항목 하나만 읽는다.
// rule_id를 등호로 비교하면 planner가 PK를 최신부터 거꾸로 읽는 계획을 고를 수 있다. 그러면 오래 실행하지 않은 규칙 하나를
// 찾느라 이력을 모두 읽는다. 범위로 비교하고 rule_id까지 정렬하면 이 순서를 가진 인덱스만 쓸 수 있다.
const lastRunColumn = `, (SELECT to_jsonb(run) FROM (SELECT started_at, finished_at, error_code FROM rule_runs
	WHERE rule_id >= rules.id AND rule_id <= rules.id ORDER BY rule_id DESC, id DESC LIMIT 1) run) AS last_run`

const ruleColumns = `id, name, description, enabled, query, window_seconds, threshold, group_by, distinct_field, severity,
	cooldown_seconds, schedule_seconds, single_alert, created_at, updated_at`

// Validate는 저장할 수 있는 값인지 확인한다. 오류는 event.ValidationError다.
func (r RuleSpec) Validate() error {
	var v validator
	v.text("name", r.Name, 1, 200)
	v.check(r.Name == "" || strings.TrimSpace(r.Name) != "", "name", "must not be blank")
	v.text("description", r.Description, 0, 4096)
	v.text("query", r.Query, 1, 4096)
	v.text("group_by", r.GroupBy, 0, 200)
	v.text("distinct_field", r.DistinctField, 0, 200)
	v.check(r.Severity >= 1 && r.Severity <= 5, "severity", "must be between 1 and 5")
	for _, f := range []struct {
		name  string
		value int32
	}{
		{"window_seconds", r.WindowSeconds}, {"threshold", r.Threshold},
		{"cooldown_seconds", r.CooldownSeconds}, {"schedule_seconds", r.ScheduleSeconds},
	} {
		v.check(f.value > 0, f.name, "must be positive")
	}
	v.check(!r.SingleAlert || r.GroupBy != "", "single_alert", "needs group_by")
	return v.err()
}

// args는 사용자가 정하는 모든 열의 이름과 값이다. 감사 로그에도 이 이름으로 적는다.
func (r RuleSpec) args() pgx.NamedArgs {
	return pgx.NamedArgs{
		"name": r.Name, "description": r.Description, "enabled": r.Enabled, "query": r.Query,
		"window_seconds": r.WindowSeconds, "threshold": r.Threshold, "group_by": r.GroupBy, "distinct_field": r.DistinctField, "severity": r.Severity,
		"cooldown_seconds": r.CooldownSeconds, "schedule_seconds": r.ScheduleSeconds, "single_alert": r.SingleAlert,
	}
}

// detail은 감사 로그에 적는 규칙의 모든 필드다. single_alert는 켰을 때만 적는다.
func (r RuleSpec) detail() map[string]any {
	detail := r.args()
	if !r.SingleAlert {
		delete(detail, "single_alert")
	}
	return detail
}

// changes는 after에서 달라진 열마다 앞뒤의 값이다.
func (r RuleSpec) changes(after RuleSpec) map[string]any {
	changes, values := map[string]any{}, after.args()
	for column, old := range r.args() {
		if values[column] != old {
			changes[column] = [2]any{old, values[column]}
		}
	}
	return changes
}

// CreateRule은 규칙을 저장한다. 활성화된 규칙은 바로 실행 대상이 된다.
func (s *Store) CreateRule(ctx context.Context, by Actor, spec RuleSpec) (Rule, error) {
	if err := spec.Validate(); err != nil {
		return Rule{}, err
	}
	var rule Rule
	err := s.change(ctx, "create rule", func(tx pgx.Tx) (err error) {
		rule, err = readRule(ctx, tx, `
		INSERT INTO rules (name, description, enabled, query, window_seconds, threshold, group_by, distinct_field, severity,
			cooldown_seconds, schedule_seconds, single_alert, next_run_at, created_at, updated_at)
		VALUES (@name, @description, @enabled, @query, @window_seconds, @threshold, @group_by, @distinct_field, @severity,
			@cooldown_seconds, @schedule_seconds, @single_alert, `+s.clock+`, `+s.clock+`, `+s.clock+`)
		RETURNING `+ruleColumns+lastRunColumn, spec.args())
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, by, actionRuleCreate, rule.ID, rule.detail())
	})
	if err != nil {
		return Rule{}, err
	}
	return rule, nil
}

// GetRule은 규칙이 없으면 ErrNotFound를 반환한다.
func (s *Store) GetRule(ctx context.Context, id string) (Rule, error) {
	rule, err := readRule(ctx, s.pool, "SELECT "+ruleColumns+lastRunColumn+" FROM rules WHERE id = $1", parseID(id))
	if err != nil {
		return Rule{}, fmt.Errorf("get rule: %w", safeError(ctx, err))
	}
	return rule, nil
}

// GetRuleNow는 규칙과 지금의 DB 시각을 함께 읽는다. 규칙을 맡지 않고 평가할 때 쓴다.
func (s *Store) GetRuleNow(ctx context.Context, id string) (Rule, time.Time, error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+ruleColumns+", "+s.clock+" AS started_at FROM rules WHERE id = $1", parseID(id))
	claim, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByNameLax[Claim])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return Rule{}, time.Time{}, fmt.Errorf("get rule: %w", safeError(ctx, err))
	}
	return claim.Rule, claim.StartedAt, nil
}

// ListRules는 모든 규칙을 만든 순서로 반환한다.
func (s *Store) ListRules(ctx context.Context) ([]Rule, error) {
	// 규칙은 사람이 직접 만들어 수가 적으므로 나누어 읽지 않는다.
	rows, _ := s.pool.Query(ctx, "SELECT "+ruleColumns+lastRunColumn+" FROM rules ORDER BY created_at, id")
	rules, err := pgx.CollectRows(rows, pgx.RowToStructByName[Rule])
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", safeError(ctx, err))
	}
	return rules, nil
}

// UpdateRule은 규칙의 내용을 모두 바꾸고 바로 실행 대상으로 만든다. 규칙이 없으면 ErrNotFound를 반환한다.
// 실행 중이던 평가는 이전 내용으로 계산한 것이므로 lease를 없애 그 결과를 버린다.
// 내용이 그대로면 감사 로그에 적지 않는다. UpdatedAt은 켜고 끄는 것 말고 다른 내용이 달라졌을 때만 바뀐다.
// Alert의 관련 검색이 이 시각으로 탐지할 때의 검색식이 지금과 같은지 판단한다.
func (s *Store) UpdateRule(ctx context.Context, by Actor, id string, spec RuleSpec) (Rule, error) {
	if err := spec.Validate(); err != nil {
		return Rule{}, err
	}
	args := spec.args()
	args["id"] = parseID(id)
	var rule Rule
	err := s.change(ctx, "update rule", func(tx pgx.Tx) error {
		// UPDATE와 같은 잠금이다.
		before, err := readRule(ctx, tx, "SELECT "+ruleColumns+lastRunColumn+" FROM rules WHERE id = $1 FOR NO KEY UPDATE", args["id"])
		if err != nil {
			return err
		}
		content := before.RuleSpec
		content.Enabled = spec.Enabled
		args["touch"] = content != spec
		rule, err = readRule(ctx, tx, `
		UPDATE rules SET name = @name, description = @description, enabled = @enabled, query = @query,
			window_seconds = @window_seconds, threshold = @threshold, group_by = @group_by, distinct_field = @distinct_field, severity = @severity,
			cooldown_seconds = @cooldown_seconds, schedule_seconds = @schedule_seconds, single_alert = @single_alert,
			next_run_at = `+s.clock+`, updated_at = CASE WHEN @touch THEN `+s.clock+` ELSE updated_at END, lease_token = NULL, lease_expires_at = NULL
		WHERE id = @id RETURNING `+ruleColumns+lastRunColumn, args)
		if err != nil {
			return err
		}
		changes := before.changes(rule.RuleSpec)
		if len(changes) == 0 {
			return nil
		}
		return s.audit(ctx, tx, by, actionRuleUpdate, rule.ID, map[string]any{"name": before.Name, "changes": changes})
	})
	if err != nil {
		return Rule{}, err
	}
	return rule, nil
}

// DeleteRule은 규칙과 실행 이력을 지운다. Alert는 남는다. 규칙이 없으면 ErrNotFound를 반환한다.
func (s *Store) DeleteRule(ctx context.Context, by Actor, id string) error {
	return s.change(ctx, "delete rule", func(tx pgx.Tx) error {
		rule, err := readRule(ctx, tx, "DELETE FROM rules WHERE id = $1 RETURNING "+ruleColumns+lastRunColumn, parseID(id))
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, by, actionRuleDelete, rule.ID, rule.detail())
	})
}

// querier는 연결 풀이나 트랜잭션이다.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// readRule의 오류는 드라이버의 것이다. 호출하는 쪽이 safeError로 바꾼다.
func readRule(ctx context.Context, db querier, query string, args ...any) (Rule, error) {
	rows, _ := db.Query(ctx, query, args...) // 오류는 CollectExactlyOneRow가 반환한다.
	rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Rule])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return rule, err
}

// Claim은 worker 하나가 lease 동안 맡은 규칙이다.
type Claim struct {
	Rule
	DueAt      time.Time // 실행이 예정됐던 DB 시각
	StartedAt  time.Time // 규칙을 가져온 DB 시각. 평가 구간의 끝으로 쓴다.
	LeaseToken pgtype.UUID
}

// ClaimRule은 실행할 때가 됐고 아무도 맡지 않은 활성 규칙 중 가장 오래 기다린 것을 lease 동안 맡는다.
// 맡을 규칙이 없으면 ok가 false다. lease는 연장할 수 없으므로 평가의 제한 시간보다 길어야 한다.
func (s *Store) ClaimRule(ctx context.Context, lease time.Duration) (claim Claim, ok bool, err error) {
	claim, ok, err = s.claim(ctx, s.pool, lease, "enabled AND next_run_at <= "+s.clock)
	if err != nil {
		return Claim{}, false, fmt.Errorf("claim rule: %w", safeError(ctx, err))
	}
	return claim, ok, nil
}

// ClaimRuleByID는 실행할 때나 활성화 여부와 관계없이 규칙 하나를 맡는다. 나머지는 ClaimRule과 같다.
// 규칙이 없으면 ErrNotFound, 이미 실행 중이거나 다른 트랜잭션이 바꾸는 중이면 ErrRuleBusy를 반환한다.
// 사람이 직접 실행할 때만 쓴다. 맡은 때 감사 로그에 적으며, 실행의 결과는 실행 이력에 있다.
func (s *Store) ClaimRuleByID(ctx context.Context, by Actor, id string, lease time.Duration) (Claim, error) {
	var claim Claim
	var ok bool
	err := s.change(ctx, "claim rule", func(tx pgx.Tx) (err error) {
		if claim, ok, err = s.claim(ctx, tx, lease, "id = $2", parseID(id)); err != nil || !ok {
			return err
		}
		return s.audit(ctx, tx, by, actionRuleRun, claim.ID, map[string]any{"name": claim.Name})
	})
	if err != nil {
		return Claim{}, err
	}
	if !ok {
		if _, err := s.GetRule(ctx, id); err != nil {
			return Claim{}, err
		}
		return Claim{}, ErrRuleBusy
	}
	return claim, nil
}

// claim은 condition에 맞고 아무도 맡지 않은 규칙 중 가장 오래 기다린 것을 맡는다. condition의 인자는 $2부터다.
// 오류는 readRule처럼 호출하는 쪽이 바꾼다.
func (s *Store) claim(ctx context.Context, db querier, lease time.Duration, condition string, args ...any) (claim Claim, ok bool, err error) {
	if lease <= 0 {
		return Claim{}, false, errLease
	}
	rows, _ := db.Query(ctx, `
		UPDATE rules SET lease_token = gen_random_uuid(), lease_expires_at = `+s.clock+` + $1::interval
		WHERE id = (
			SELECT id FROM rules
			WHERE `+condition+` AND (lease_expires_at IS NULL OR lease_expires_at <= `+s.clock+`)
			ORDER BY next_run_at, id LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING `+ruleColumns+`, next_run_at AS due_at, `+s.clock+` AS started_at, lease_token`, append([]any{lease}, args...)...)
	claim, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByNameLax[Claim])
	if errors.Is(err, pgx.ErrNoRows) {
		return Claim{}, false, nil
	}
	return claim, err == nil, err
}

// Result는 규칙을 한 번 평가한 결과다.
type Result struct {
	Detections []Detection // 임계치를 넘은 그룹. GroupKey가 서로 달라야 한다.
	// ErrorCode는 평가가 실패한 원인의 분류다. 성공이면 비워 둔다.
	// 접속 정보, SQL, 입력값이 저장되지 않도록 영문자, 숫자, _, :으로 된 64자까지만 받는다.
	ErrorCode string
}

var errorCodePattern = regexp.MustCompile(`^[A-Za-z0-9_:]{0,64}$`)

func (r Result) validate() error {
	var v validator
	v.check(errorCodePattern.MatchString(r.ErrorCode), "error_code", "must be a short code")
	v.check(r.ErrorCode == "" || len(r.Detections) == 0, "detections", "must be empty when the run failed")
	seen := make(map[string]bool, len(r.Detections))
	for _, d := range r.Detections {
		d.validate(&v)
		v.check(!seen[d.GroupKey], "group_key", "must be unique in a run")
		seen[d.GroupKey] = true
	}
	return v.err()
}

// CompleteRule은 한 트랜잭션에서 Alert와 실행 이력을 기록하고, 다음 실행을 지금부터 schedule_seconds 뒤로 잡고,
// lease를 해제한다. 실패한 실행은 남은 예정을 미루지 않도록 최대 60초 뒤에 다시 실행한다. lease를 잃었으면 아무것도 바꾸지 않고 ErrLeaseLost를 반환한다.
//
// 그 밖의 오류에서도 기록된 것은 없고 lease가 남아 있어 다시 호출할 수 있다. 다만 commit 응답을 받기 전에 연결이
// 끊기면 이미 기록됐을 수 있으며, 이때 다시 호출하면 ErrLeaseLost가 나온다.
func (s *Store) CompleteRule(ctx context.Context, claim Claim, result Result) error {
	if err := result.validate(); err != nil {
		return err
	}
	// READ COMMITTED여야 잠금을 기다린 뒤의 문장이 그동안 바뀐 규칙을 볼 수 있다.
	// Alert는 여러 문장을 묶어 보낸다. 서버가 그중 일부를 받고 끝을 알리는 Sync를 받기 전에 연결이 멈추면 트랜잭션을 실행 중으로 보아
	// idle_in_transaction_session_timeout을 적용하지 않는다. transaction_timeout이 없으면 규칙이 계속 잠겨 lease가 끝나도 아무도 맡지 못한다.
	begin := pgx.TxOptions{BeginQuery: "BEGIN ISOLATION LEVEL READ COMMITTED; SET LOCAL transaction_timeout = '5s'"}
	err := pgx.BeginTxFunc(ctx, s.pool, begin, func(tx pgx.Tx) error {
		// 잠금을 얻은 다음 문장에서 시각을 읽어야 기다리는 동안 만료된 lease를 걸러낸다.
		if _, err := tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", parseID(claim.ID)); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `
			UPDATE rules SET next_run_at = CASE WHEN $3 = '' THEN `+s.clock+` + schedule_seconds * interval '1 second'
					ELSE greatest(next_run_at, `+s.clock+` + least(schedule_seconds, 60) * interval '1 second') END,
				lease_token = NULL, lease_expires_at = NULL
			WHERE id = $1 AND lease_token = $2 AND lease_expires_at > `+s.clock+`
			RETURNING `+ruleColumns, parseID(claim.ID), claim.LeaseToken, result.ErrorCode)
		rule, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByNameLax[Rule])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		record := s.recordDetections
		if rule.SingleAlert && rule.GroupBy != "" { // 이전 버전으로 되돌린 동안 group_by를 비웠을 수 있다.
			record = s.recordGroups
		}
		if err := record(ctx, tx, rule, result.Detections); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO rule_runs (rule_id, started_at, finished_at, error_code) VALUES ($1, $2, "+s.clock+", $3)",
			parseID(claim.ID), claim.StartedAt, result.ErrorCode)
		return err
	})
	if err != nil {
		return fmt.Errorf("complete rule: %w", safeError(ctx, err))
	}
	return nil
}

// pruneBatch는 PruneRuns가 한 번에 지우는 행의 수다. 1분마다 지우면 하루 720만 행이고, 15초 규칙 하나는 하루 5,760행을 만든다.
const pruneBatch = 5000

// PruneRuns는 끝난 지 7일이 지난 실행 이력을 오래된 것부터 pruneBatch개까지 지운다. 규칙마다 마지막 실행은 남긴다.
// 여러 worker가 동시에 불러도 서로 기다리지 않는다.
func (s *Store) PruneRuns(ctx context.Context) error {
	// id는 끝난 순서로 커지므로 7일이 안 된 첫 행보다 앞의 행만 지운다. 이력 전체를 읽지 않아도 된다.
	_, err := s.pool.Exec(ctx, `
		WITH recent AS MATERIALIZED (
			SELECT id FROM rule_runs WHERE finished_at >= `+s.clock+` - interval '7 days' ORDER BY id LIMIT 1)
		DELETE FROM rule_runs WHERE id = ANY(ARRAY(
			SELECT id FROM rule_runs old
			WHERE id < coalesce((SELECT id FROM recent), 9223372036854775807)
				AND id <> (SELECT id FROM rule_runs WHERE rule_id >= old.rule_id AND rule_id <= old.rule_id
					ORDER BY rule_id DESC, id DESC LIMIT 1) -- lastRunColumn과 같은 이유로 범위로 비교한다.
			ORDER BY id LIMIT $1
			FOR UPDATE SKIP LOCKED))`, pruneBatch)
	if err != nil {
		return fmt.Errorf("prune rule runs: %w", safeError(ctx, err))
	}
	return nil
}
