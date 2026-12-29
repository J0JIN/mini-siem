package metastore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/event"
	"minisiem/internal/platform/database"
	"minisiem/internal/postgrestest"
	migrations "minisiem/migrations/postgres"
)

const (
	unknownID = "00000000-0000-4000-8000-000000000000"
	eventA    = "11111111-1111-4111-8111-111111111111"
	eventB    = "22222222-2222-4222-8222-222222222222"
	lease     = time.Minute
)

var base = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func openStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	pool := postgrestest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	if _, err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM rules"); err != nil { // migration이 넣는 기본 규칙
		t.Fatal(err)
	}
	return New(pool), ctx
}

// at은 시각이 base+offset에 멈춘 Store를 만든다.
func (s *Store) at(offset time.Duration) *Store {
	return &Store{pool: s.pool, clock: "'" + base.Add(offset).Format(time.RFC3339Nano) + "'::timestamptz"}
}

func spec(name string) RuleSpec {
	return RuleSpec{
		Name: name, Description: "d", Enabled: true, Query: "action=failure", WindowSeconds: 300, Threshold: 5,
		GroupBy: "src_ip", Severity: 4, CooldownSeconds: 600, ScheduleSeconds: 15,
	}
}

func detection(count int64, evidence ...string) Detection {
	return Detection{
		GroupKey: "src_ip=10.0.0.8", Title: "t", Summary: "s", EventCount: count, EvidenceEventIDs: evidence,
		FirstSeen: base.Add(-time.Minute), LastSeen: base,
	}
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func mustClaim(t *testing.T, ctx context.Context, s *Store) Claim {
	t.Helper()
	claim, ok, err := s.ClaimRule(ctx, lease)
	if err != nil || !ok {
		t.Fatalf("ClaimRule = %v, %v", ok, err)
	}
	return claim
}

func expectNoClaim(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if claim, ok, err := s.ClaimRule(ctx, lease); ok || err != nil {
		t.Fatalf("ClaimRule = %q, %v, %v; want none", claim.Name, ok, err)
	}
}

func expectErr(t *testing.T, step string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: err = %v, want %v", step, err, want)
	}
}

func expectInvalid(t *testing.T, step string, err error, field string) {
	t.Helper()
	var invalid event.ValidationError
	if !errors.As(err, &invalid) || invalid[0].Field != field {
		t.Errorf("%s: err = %v, want invalid %s", step, err, field)
	}
}

func count(t *testing.T, ctx context.Context, s *Store, table string) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func alerts(t *testing.T, ctx context.Context, s *Store) []Alert {
	t.Helper()
	return must[[]Alert](t)(s.ListAlerts(ctx, AlertFilter{Limit: maxAlertPage}))
}

func TestRuleCRUD(t *testing.T) {
	s, ctx := openStore(t)
	first := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("first")))
	if first.RuleSpec != spec("first") || !first.CreatedAt.Equal(base) || !first.UpdatedAt.Equal(base) {
		t.Errorf("created = %+v", first)
	}
	second := must[Rule](t)(s.at(time.Second).CreateRule(ctx, "tester", spec("second")))
	if got := must[Rule](t)(s.GetRule(ctx, first.ID)); got != first {
		t.Errorf("GetRule = %+v, want %+v", got, first)
	}

	changed := RuleSpec{
		Name: "바뀜", Query: "severity>=4", DistinctField: "username", WindowSeconds: 1, Threshold: 2, Severity: 1, CooldownSeconds: 3, ScheduleSeconds: 4,
	}
	updated := must[Rule](t)(s.at(time.Minute).UpdateRule(ctx, "tester", first.ID, changed))
	if updated.RuleSpec != changed || updated.ID != first.ID || !updated.CreatedAt.Equal(base) || !updated.UpdatedAt.Equal(base.Add(time.Minute)) {
		t.Errorf("updated = %+v", updated)
	}
	// 켜고 끄기만 하면 UpdatedAt이 그대로다. Alert의 관련 검색이 이 시각으로 검색식이 그대로인지 판단한다.
	// 다른 내용을 함께 바꾸면 바뀐다. 어느 쪽이든 바로 실행 대상이 된다.
	at := time.Minute
	for i, tt := range []struct {
		step   string
		change func(*RuleSpec)
		moved  bool
	}{
		{"켬", func(r *RuleSpec) { r.Enabled = true }, false},
		{"그대로", func(*RuleSpec) {}, false},
		{"끔", func(r *RuleSpec) { r.Enabled = false }, false},
		{"검색식", func(r *RuleSpec) { r.Query = "severity>=5" }, true},
		{"켜면서 임계치", func(r *RuleSpec) { r.Enabled, r.Threshold = true, 3 }, true},
	} {
		now := time.Duration(i+2) * time.Minute
		if tt.moved {
			at = now
		}
		tt.change(&changed)
		updated = must[Rule](t)(s.at(now).UpdateRule(ctx, "tester", first.ID, changed))
		var next time.Time
		if err := s.pool.QueryRow(ctx, "SELECT next_run_at FROM rules WHERE id::text = $1", first.ID).Scan(&next); err != nil {
			t.Fatal(err)
		}
		if updated.RuleSpec != changed || !updated.UpdatedAt.Equal(base.Add(at)) || !next.Equal(base.Add(now)) {
			t.Errorf("%s: %+v, 다음 실행 %v", tt.step, updated, next)
		}
	}
	if got := must[[]Rule](t)(s.ListRules(ctx)); !slices.Equal(got, []Rule{updated, second}) {
		t.Errorf("ListRules = %+v", got)
	}

	if err := s.DeleteRule(ctx, "tester", first.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.ID, unknownID, "", "not-a-uuid", "00000000x0000x4000x8000x000000000000"} {
		_, err := s.GetRule(ctx, id)
		expectErr(t, "get "+id, err, ErrNotFound)
		_, err = s.UpdateRule(ctx, "tester", id, changed)
		expectErr(t, "update "+id, err, ErrNotFound)
		expectErr(t, "delete "+id, s.DeleteRule(ctx, "tester", id), ErrNotFound)
	}
}

// 값의 범위는 Go에서 막고, Go를 거치지 않아도 DB 제약이 막아야 한다.
func TestLimits(t *testing.T) {
	s, ctx := openStore(t)
	longest := spec(strings.Repeat("가", 66) + "aa")
	longest.Description, longest.Query, longest.GroupBy = strings.Repeat("d", 4096), strings.Repeat("q", 4096), strings.Repeat("g", 200)
	longest.DistinctField, longest.Severity, longest.WindowSeconds = strings.Repeat("d", 200), 5, 1<<31-1
	rule := must[Rule](t)(s.CreateRule(ctx, "tester", longest))

	for _, tt := range []struct {
		field  string
		change func(*RuleSpec)
	}{
		{"name", func(r *RuleSpec) { r.Name = "" }},
		{"name", func(r *RuleSpec) { r.Name = " " }},
		{"name", func(r *RuleSpec) { r.Name = strings.Repeat("가", 67) }},
		{"name", func(r *RuleSpec) { r.Name = "a\x00" }},
		{"name", func(r *RuleSpec) { r.Name = "\xff" }},
		{"description", func(r *RuleSpec) { r.Description = strings.Repeat("d", 4097) }},
		{"query", func(r *RuleSpec) { r.Query = "" }},
		{"query", func(r *RuleSpec) { r.Query = strings.Repeat("q", 4097) }},
		{"group_by", func(r *RuleSpec) { r.GroupBy = strings.Repeat("g", 201) }},
		{"distinct_field", func(r *RuleSpec) { r.DistinctField = strings.Repeat("d", 201) }},
		{"severity", func(r *RuleSpec) { r.Severity = 0 }},
		{"severity", func(r *RuleSpec) { r.Severity = 6 }},
		{"window_seconds", func(r *RuleSpec) { r.WindowSeconds = 0 }},
		{"threshold", func(r *RuleSpec) { r.Threshold = 0 }},
		{"cooldown_seconds", func(r *RuleSpec) { r.CooldownSeconds = -1 }},
		{"schedule_seconds", func(r *RuleSpec) { r.ScheduleSeconds = 0 }},
	} {
		bad := spec("bad")
		tt.change(&bad)
		_, err := s.CreateRule(ctx, "tester", bad)
		expectInvalid(t, "create", err, tt.field)
		_, err = s.UpdateRule(ctx, "tester", rule.ID, bad)
		expectInvalid(t, "update", err, tt.field)
	}

	claim := mustClaim(t, ctx, s)
	for _, tt := range []struct {
		field  string
		change func(*Detection)
	}{
		{"group_key", func(d *Detection) { d.GroupKey = strings.Repeat("k", 2049) }},
		{"group_key", func(d *Detection) { d.GroupKey = "\x00" }},
		{"title", func(d *Detection) { d.Title = "" }},
		{"summary", func(d *Detection) { d.Summary = strings.Repeat("s", 4097) }},
		{"last_seen", func(d *Detection) { d.LastSeen = d.FirstSeen.Add(-1) }},
		{"event_count", func(d *Detection) { d.EventCount = 0 }},
		{"evidence_event_ids", func(d *Detection) { d.EvidenceEventIDs = slices.Repeat([]string{eventA}, 101) }},
		{"evidence_event_ids", func(d *Detection) { d.EvidenceEventIDs = []string{"x"} }},
		{"evidence_event_ids", func(d *Detection) { d.EvidenceEventIDs = []string{"00000000x0000x4000x8000x000000000000"} }},
	} {
		bad := detection(5)
		tt.change(&bad)
		expectInvalid(t, "complete", s.CompleteRule(ctx, claim, Result{Detections: []Detection{bad}}), tt.field)
	}
	expectInvalid(t, "same group", s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(5), detection(6)}}), "group_key")
	expectInvalid(t, "failed with detections",
		s.CompleteRule(ctx, claim, Result{ErrorCode: "timeout", Detections: []Detection{detection(5)}}), "detections")
	for _, code := range []string{"dial tcp 10.0.0.1:5432", "postgres://u:p@h/db", strings.Repeat("a", 65), "a\n"} {
		expectInvalid(t, "error code", s.CompleteRule(ctx, claim, Result{ErrorCode: code}), "error_code")
	}

	// 압축되지 않는 가장 긴 그룹 키도 고유 인덱스에 들어가야 한다.
	widest := detection(5, slices.Repeat([]string{eventA}, 100)...)
	var key strings.Builder
	for i := uint32(1); key.Len() < 2048; i++ {
		fmt.Fprintf(&key, "%08x", i*2654435761)
	}
	widest.GroupKey, widest.Title, widest.Summary = key.String(), strings.Repeat("t", 4096), strings.Repeat("s", 4096)
	if err := s.CompleteRule(ctx, claim, Result{Detections: []Detection{widest}}); err != nil {
		t.Fatal(err)
	}

	for _, statement := range []string{
		"UPDATE rules SET name = ''", "UPDATE rules SET name = repeat('n', 201)", "UPDATE rules SET description = repeat('d', 4097)",
		"UPDATE rules SET query = ''", "UPDATE rules SET query = repeat('q', 4097)", "UPDATE rules SET group_by = repeat('g', 201)",
		"UPDATE rules SET distinct_field = repeat('d', 201)",
		"UPDATE rules SET severity = 0", "UPDATE rules SET severity = 6",
		"UPDATE rules SET window_seconds = 0", "UPDATE rules SET threshold = 0",
		"UPDATE rules SET cooldown_seconds = 0", "UPDATE rules SET schedule_seconds = 0",
		"UPDATE rules SET lease_token = gen_random_uuid()",
		"UPDATE alerts SET severity = 0", "UPDATE alerts SET severity = 6", "UPDATE alerts SET status = 'new'",
		"UPDATE alerts SET group_key = repeat('k', 2049)", "UPDATE alerts SET title = ''", "UPDATE alerts SET summary = repeat('s', 4097)",
		"UPDATE alerts SET last_seen = first_seen - interval '1 second'", "UPDATE alerts SET event_count = 0",
		"UPDATE alerts SET evidence_event_ids = array_fill(gen_random_uuid(), ARRAY[101])",
		"UPDATE alerts SET assignee = repeat('a', 201)",
		"INSERT INTO alert_notes (alert_id, body, created_at) SELECT id, '', now() FROM alerts",
		"INSERT INTO alert_notes (alert_id, body, created_at) SELECT id, repeat('b', 4097), now() FROM alerts",
		"UPDATE rule_runs SET error_code = 'a b'", "UPDATE rule_runs SET error_code = repeat('a', 65)",
	} {
		var pgErr *pgconn.PgError
		if _, err := s.pool.Exec(ctx, statement); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("%s: err = %v, want check violation", statement, err)
		}
	}
}

func TestClaimRule(t *testing.T) {
	s, ctx := openStore(t)
	disabled := spec("disabled")
	disabled.Enabled = false
	must[Rule](t)(s.at(-time.Hour).CreateRule(ctx, "tester", disabled))
	later := must[Rule](t)(s.at(time.Second).CreateRule(ctx, "tester", spec("later")))
	created := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("first")))

	expectNoClaim(t, ctx, s.at(-time.Microsecond))
	first := mustClaim(t, ctx, s.at(time.Second))
	if first.Rule != created || !first.DueAt.Equal(base) || !first.StartedAt.Equal(base.Add(time.Second)) || !first.LeaseToken.Valid {
		t.Errorf("claim = %+v", first)
	}
	if second := mustClaim(t, ctx, s.at(time.Second)); second.ID != later.ID || second.LeaseToken == first.LeaseToken {
		t.Errorf("second claim = %+v", second)
	}
	expectNoClaim(t, ctx, s.at(time.Second+lease-time.Microsecond))

	// 만료 시각이 되면 다른 worker가 새 token으로 가져간다.
	again := mustClaim(t, ctx, s.at(time.Second+lease))
	if again.ID != first.ID || again.LeaseToken == first.LeaseToken {
		t.Errorf("reclaim = %+v", again)
	}
	if _, _, err := s.ClaimRule(ctx, 0); err == nil {
		t.Error("lease 0: err = nil")
	}
}

// 다른 트랜잭션이 잠근 규칙을 기다리지 않고 다음 규칙을 가져온다.
func TestClaimSkipsLockedRule(t *testing.T) {
	s, ctx := openStore(t)
	locked := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("locked")))
	free := must[Rule](t)(s.at(time.Second).CreateRule(ctx, "tester", spec("free")))
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", locked.ID); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if got := mustClaim(t, short, s); got.ID != free.ID {
		t.Errorf("claimed %q", got.Name)
	}
	expectNoClaim(t, short, s)
}

func TestClaimConcurrently(t *testing.T) {
	s, ctx := openStore(t)
	const rules, workers = 20, 8
	for i := range rules {
		must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec(fmt.Sprint(i))))
	}
	// 처음에는 모두 새로 가져오고, 다음에는 만료된 lease를 회수한다.
	for round, now := range []*Store{s.at(0), s.at(lease)} {
		var (
			mu     sync.Mutex
			wg     sync.WaitGroup
			claims = map[string]int{}
		)
		for range workers {
			wg.Go(func() {
				for {
					claim, ok, err := now.ClaimRule(ctx, lease)
					if err != nil {
						t.Error(err)
					}
					if !ok {
						return
					}
					mu.Lock()
					claims[claim.ID]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		// 잠긴 행을 건너뛴 worker는 일찍 끝날 수 있지만, 잠근 worker가 그 규칙을 가져간다.
		if len(claims) != rules {
			t.Errorf("round %d: %d rules claimed, want %d", round, len(claims), rules)
		}
		for id, n := range claims {
			if n != 1 {
				t.Errorf("round %d: rule %s claimed %d times", round, id, n)
			}
		}
	}
}

// 규칙을 지정하면 비활성이거나 실행할 때가 아니어도 맡을 수 있지만, 실행 중이면 맡을 수 없다.
func TestClaimRuleByID(t *testing.T) {
	s, ctx := openStore(t)
	disabled := spec("disabled")
	disabled.Enabled = false
	rule := must[Rule](t)(s.at(time.Hour).CreateRule(ctx, "tester", disabled))
	other := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("other")))

	claim := must[Claim](t)(s.at(0).ClaimRuleByID(ctx, "tester", rule.ID, lease))
	if claim.Rule != rule || !claim.StartedAt.Equal(base) || !claim.LeaseToken.Valid {
		t.Errorf("claim = %+v", claim)
	}
	_, err := s.at(lease-time.Microsecond).ClaimRuleByID(ctx, "tester", rule.ID, lease)
	expectErr(t, "leased", err, ErrRuleBusy)
	again := must[Claim](t)(s.at(lease).ClaimRuleByID(ctx, "tester", rule.ID, lease))
	expectErr(t, "late", s.at(lease).CompleteRule(ctx, claim, Result{}), ErrLeaseLost)
	if err := s.at(lease).CompleteRule(ctx, again, Result{}); err != nil {
		t.Error(err)
	}
	// worker가 맡은 규칙도 마찬가지다.
	if got := mustClaim(t, ctx, s.at(0)); got.ID != other.ID {
		t.Errorf("claimed %q", got.Name)
	}
	_, err = s.at(0).ClaimRuleByID(ctx, "tester", other.ID, lease)
	expectErr(t, "claimed by worker", err, ErrRuleBusy)
	for _, id := range []string{unknownID, "not-a-uuid"} {
		_, err := s.ClaimRuleByID(ctx, "tester", id, lease)
		expectErr(t, id, err, ErrNotFound)
	}
	if _, err := s.ClaimRuleByID(ctx, "tester", rule.ID, 0); err == nil {
		t.Error("lease 0: err = nil")
	}

	// 다른 트랜잭션이 잠근 규칙을 기다리지 않는다.
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", rule.ID))
	_, err = s.ClaimRuleByID(ctx, "tester", rule.ID, lease)
	expectErr(t, "locked", err, ErrRuleBusy)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var errs [8]error
	for i := range errs {
		wg.Go(func() { _, errs[i] = s.at(2*time.Hour).ClaimRuleByID(ctx, "tester", rule.ID, lease) })
	}
	wg.Wait()
	claimed := 0
	for _, err := range errs {
		if err == nil {
			claimed++
		} else {
			expectErr(t, "concurrent", err, ErrRuleBusy)
		}
	}
	if claimed != 1 {
		t.Errorf("%d번 맡았다", claimed)
	}
}

func TestLastRun(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	never := must[Rule](t)(s.at(time.Second).CreateRule(ctx, "tester", spec("never")))
	for i, code := range []string{"", "timeout"} {
		now := s.at(time.Duration(i) * time.Hour)
		claim := must[Claim](t)(now.ClaimRuleByID(ctx, "tester", rule.ID, lease))
		finished := s.at(time.Duration(i)*time.Hour + 1500*time.Microsecond)
		if err := finished.CompleteRule(ctx, claim, Result{ErrorCode: code}); err != nil {
			t.Fatal(err)
		}
		list := must[[]Rule](t)(s.ListRules(ctx))
		if len(list) != 2 || list[1].LastRun != nil || list[1].ID != never.ID {
			t.Fatalf("ListRules = %+v", list)
		}
		for _, got := range []Rule{list[0], must[Rule](t)(s.GetRule(ctx, rule.ID)), must[Rule](t)(s.UpdateRule(ctx, "tester", rule.ID, rule.RuleSpec))} {
			run := got.LastRun
			if run == nil || !run.StartedAt.Equal(claim.StartedAt) || !run.FinishedAt.Equal(claim.StartedAt.Add(1500*time.Microsecond)) || run.ErrorCode != code {
				t.Errorf("LastRun = %+v", run)
			}
		}
	}
	got, now, err := s.at(time.Minute).GetRuleNow(ctx, never.ID)
	if err != nil || got != never || !now.Equal(base.Add(time.Minute)) {
		t.Errorf("GetRuleNow = %+v, %v, %v", got, now, err)
	}
	_, _, err = s.GetRuleNow(ctx, unknownID)
	expectErr(t, "GetRuleNow", err, ErrNotFound)
}

// 이력이 많아도 규칙마다 인덱스의 항목 하나만 읽는다. 오래 실행하지 않은 규칙이 있으면 PK를 거꾸로 읽는 계획은 이력을 모두 읽는다.
func TestLastRunPlan(t *testing.T) {
	s, ctx := openStore(t)
	quiet := must[Rule](t)(s.CreateRule(ctx, "tester", spec("quiet")))
	busy := must[Rule](t)(s.CreateRule(ctx, "tester", spec("busy")))
	insertRuns(t, ctx, s, quiet.ID, "10 days", 1)
	insertRuns(t, ctx, s, busy.ID, "1 day", 50_000)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "ANALYZE rules, rule_runs"))
	plan := explain(t, ctx, s, "SELECT "+ruleColumns+lastRunColumn+" FROM rules")
	if !strings.Contains(plan, "using rule_runs_rule_id_id on rule_runs") || strings.Contains(plan, "rule_runs_pkey") || strings.Contains(plan, "Sort") {
		t.Errorf("실행 계획:\n%s", plan)
	}
}

func explain(t *testing.T, ctx context.Context, s *Store, query string, args ...any) string {
	t.Helper()
	rows, _ := s.pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) "+query, args...)
	return strings.Join(must[[]string](t)(pgx.CollectRows(rows, pgx.RowTo[string])), "\n")
}

// insertRuns는 base보다 age만큼 전에 끝난 실행 n개를 넣는다.
func insertRuns(t *testing.T, ctx context.Context, s *Store, ruleID, age string, n int) {
	t.Helper()
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `INSERT INTO rule_runs (rule_id, started_at, finished_at, error_code)
		SELECT $1, at, at, '' FROM (SELECT $2::timestamptz - $3::interval AS at), generate_series(1, $4)`, parseID(ruleID), base, age, n))
}

func TestPruneRuns(t *testing.T) {
	s, ctx := openStore(t)
	remaining := func(rule Rule) (ages []string) {
		t.Helper()
		rows, _ := s.pool.Query(ctx, "SELECT ($2 - finished_at)::text FROM rule_runs WHERE rule_id = $1 ORDER BY id", rule.ID, base)
		return must[[]string](t)(pgx.CollectRows(rows, pgx.RowTo[string]))
	}
	prune := func() {
		t.Helper()
		if err := s.at(0).PruneRuns(ctx); err != nil {
			t.Fatal(err)
		}
	}
	prune() // 이력이 없어도 된다.

	quiet, active := must[Rule](t)(s.CreateRule(ctx, "tester", spec("quiet"))), must[Rule](t)(s.CreateRule(ctx, "tester", spec("active")))
	for _, age := range []string{"30 days", "20 days"} {
		insertRuns(t, ctx, s, quiet.ID, age, 1)
	}
	insertRuns(t, ctx, s, active.ID, "7 days 00:00:00.000001", 1)
	prune() // 지울 때가 안 된 이력이 하나도 없는 경우
	if q, a := remaining(quiet), remaining(active); !slices.Equal(q, []string{"20 days"}) || len(a) != 1 {
		t.Errorf("마지막 실행만 남아야 한다: %v, %v", q, a)
	}
	for _, age := range []string{"7 days", "1 day"} {
		insertRuns(t, ctx, s, active.ID, age, 1)
	}
	prune()
	if got := remaining(quiet); !slices.Equal(got, []string{"20 days"}) {
		t.Errorf("오래 실행하지 않은 규칙 = %v", got)
	}
	if got := remaining(active); !slices.Equal(got, []string{"7 days", "1 day"}) {
		t.Errorf("계속 실행하는 규칙 = %v", got)
	}
	if got := must[Rule](t)(s.GetRule(ctx, quiet.ID)); got.LastRun == nil {
		t.Error("마지막 실행이 지워졌다")
	}
}

// 한 번에 pruneBatch개만 지우고, 여러 worker가 함께 지워도 기다리거나 실패하지 않고 서로 다른 행을 지운다.
func TestPruneRunsConcurrently(t *testing.T) {
	s, ctx := openStore(t)
	const workers = 3
	rule := must[Rule](t)(s.CreateRule(ctx, "tester", spec("r")))
	insertRuns(t, ctx, s, rule.ID, "8 days", workers*pruneBatch+10)
	insertRuns(t, ctx, s, rule.ID, "1 day", 1)

	// 다른 worker가 지우는 중인 행은 건너뛴다.
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "DELETE FROM rule_runs WHERE id IN (SELECT id FROM rule_runs ORDER BY id LIMIT 5)"))
	if err := s.at(0).PruneRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, ctx, s, "rule_runs"); n != (workers-1)*pruneBatch+11 {
		t.Errorf("한 번 지운 뒤 %d개", n)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range workers { // 겹친 만큼 덜 지울 수 있어 여러 번 부른다.
				if err := s.at(0).PruneRuns(ctx); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := count(t, ctx, s, "rule_runs"); n != 1 {
		t.Errorf("모두 지운 뒤 %d개", n)
	}
}

func TestCompleteRule(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	claim := mustClaim(t, ctx, s.at(0))
	if err := s.at(2*time.Second).CompleteRule(ctx, claim, Result{Detections: []Detection{detection(5, eventA, eventB)}}); err != nil {
		t.Fatal(err)
	}
	got := alerts(t, ctx, s)
	if len(got) != 1 {
		t.Fatalf("alerts = %+v", got)
	}
	a := got[0]
	if a.RuleID != rule.ID || a.RuleName != "r" || a.Severity != 4 || a.Status != StatusOpen || a.GroupKey != "src_ip=10.0.0.8" ||
		a.Title != "t" || a.Summary != "s" || !a.FirstSeen.Equal(base.Add(-time.Minute)) || !a.LastSeen.Equal(base) ||
		a.EventCount != 5 || !slices.Equal(a.EvidenceEventIDs, []string{eventA, eventB}) ||
		!a.CreatedAt.Equal(base.Add(2*time.Second)) || !a.UpdatedAt.Equal(a.CreatedAt) {
		t.Errorf("alert = %+v", a)
	}
	expectErr(t, "twice", s.at(2*time.Second).CompleteRule(ctx, claim, Result{}), ErrLeaseLost)

	// 끝난 시각부터 schedule_seconds가 지나야 다시 실행한다. 실패도 이력을 남기고 다음 실행을 잡는다.
	expectNoClaim(t, ctx, s.at(17*time.Second-time.Microsecond))
	claim = mustClaim(t, ctx, s.at(17*time.Second))
	if err := s.at(20*time.Second).CompleteRule(ctx, claim, Result{ErrorCode: "clickhouse:241"}); err != nil {
		t.Fatal(err)
	}
	expectNoClaim(t, ctx, s.at(35*time.Second-time.Microsecond))
	mustClaim(t, ctx, s.at(35*time.Second))

	rows, _ := s.pool.Query(ctx, "SELECT started_at, finished_at, error_code FROM rule_runs WHERE rule_id = $1 ORDER BY id", rule.ID)
	type run struct {
		StartedAt, FinishedAt time.Time
		ErrorCode             string
	}
	runs := must[[]run](t)(pgx.CollectRows(rows, pgx.RowToStructByName[run]))
	if len(runs) != 2 || !runs[0].StartedAt.Equal(base) || !runs[0].FinishedAt.Equal(base.Add(2*time.Second)) || runs[0].ErrorCode != "" ||
		!runs[1].StartedAt.Equal(base.Add(17*time.Second)) || !runs[1].FinishedAt.Equal(base.Add(20*time.Second)) || runs[1].ErrorCode != "clickhouse:241" {
		t.Errorf("runs = %+v", runs)
	}
}

// 실패한 실행은 남은 예정을 거의 그대로 두고, 예정이 지났으면 쉬었다가 다시 실행한다.
func TestFailedRunKeepsSchedule(t *testing.T) {
	s, ctx := openStore(t)
	hourly := spec("hourly")
	hourly.ScheduleSeconds = 3600
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", hourly))
	complete := func(at time.Duration, claim Claim, code string) {
		t.Helper()
		if err := s.at(at).CompleteRule(ctx, claim, Result{ErrorCode: code}); err != nil {
			t.Fatal(err)
		}
	}
	complete(0, mustClaim(t, ctx, s.at(0)), "")
	const due = time.Hour
	// 수동 실행이 예정 100초 전에 실패하면 예정은 그대로다.
	complete(due-100*time.Second, must[Claim](t)(s.at(due-100*time.Second).ClaimRuleByID(ctx, "tester", rule.ID, lease)), "canceled")
	expectNoClaim(t, ctx, s.at(due-time.Microsecond))
	// worker의 실행이 실패하면 60초를 쉰다.
	complete(due, mustClaim(t, ctx, s.at(due)), "timeout")
	expectNoClaim(t, ctx, s.at(due+time.Minute-time.Microsecond))
	complete(due+time.Minute, mustClaim(t, ctx, s.at(due+time.Minute)), "")
	expectNoClaim(t, ctx, s.at(2*due+time.Minute-time.Microsecond))
	mustClaim(t, ctx, s.at(2*due+time.Minute))

	// 간격이 60초보다 짧은 규칙은 실패해도 그 간격으로 다시 실행한다.
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("15초")))
	complete(0, mustClaim(t, ctx, s.at(0)), "timeout")
	expectNoClaim(t, ctx, s.at(15*time.Second-time.Microsecond))
	complete(15*time.Second, mustClaim(t, ctx, s.at(15*time.Second)), "timeout")
	expectNoClaim(t, ctx, s.at(30*time.Second-time.Microsecond))
	mustClaim(t, ctx, s.at(30*time.Second))
}

// 마지막 단계에서 실패해도 앞의 변경이 남지 않고, 같은 lease로 다시 완료할 수 있다.
func TestCompleteRuleIsAtomic(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	claim := mustClaim(t, ctx, s.at(0))
	result := Result{Detections: []Detection{detection(5)}}
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "ALTER TABLE rule_runs RENAME TO hidden"))
	if err := s.at(0).CompleteRule(ctx, claim, result); err == nil || err.Error() != "complete rule: sqlstate:42P01" {
		t.Errorf("err = %v", err)
	}
	if n := count(t, ctx, s, "alerts"); n != 0 {
		t.Errorf("alerts = %d", n)
	}
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "ALTER TABLE hidden RENAME TO rule_runs"))
	if err := s.at(0).CompleteRule(ctx, claim, result); err != nil {
		t.Error(err)
	}
}

func TestLateCompletion(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	late := mustClaim(t, ctx, s.at(0))
	expectErr(t, "expired", s.at(lease).CompleteRule(ctx, late, Result{Detections: []Detection{detection(9)}}), ErrLeaseLost)
	if a, r := count(t, ctx, s, "alerts"), count(t, ctx, s, "rule_runs"); a != 0 || r != 0 {
		t.Fatalf("alerts %d, runs %d", a, r)
	}

	// 새 worker가 lease를 갖고 있으면 늦은 worker는 token이 달라 완료할 수 없다.
	current := mustClaim(t, ctx, s.at(lease))
	expectErr(t, "reclaimed", s.at(lease).CompleteRule(ctx, late, Result{Detections: []Detection{detection(9)}}), ErrLeaseLost)

	// 동시에 끝내도 새 worker의 결과만 남는다.
	var wg sync.WaitGroup
	var lateErrs [4]error
	var currentErr error
	for i := range lateErrs {
		wg.Go(func() {
			lateErrs[i] = s.at(lease).CompleteRule(ctx, late, Result{Detections: []Detection{detection(9)}})
		})
	}
	wg.Go(func() {
		currentErr = s.at(lease).CompleteRule(ctx, current, Result{Detections: []Detection{detection(5)}})
	})
	wg.Wait()
	if currentErr != nil {
		t.Fatal(currentErr)
	}
	for _, err := range lateErrs {
		expectErr(t, "late", err, ErrLeaseLost)
	}
	if got := alerts(t, ctx, s); len(got) != 1 || got[0].EventCount != 5 {
		t.Errorf("alerts = %+v", got)
	}
	if n := count(t, ctx, s, "rule_runs"); n != 1 {
		t.Errorf("runs = %d", n)
	}
}

// 규칙의 잠금을 기다리는 사이에 lease가 만료되면 완료할 수 없다. 실제 DB 시각을 쓴다.
func TestLeaseExpiresWhileWaiting(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.CreateRule(ctx, "tester", spec("r")))
	claim, ok, err := s.ClaimRule(ctx, 2*time.Second)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", rule.ID))
	done := make(chan error, 1)
	go func() { done <- s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(5)}}) }()
	waitForLock(t, ctx, s.pool)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "SELECT pg_sleep_until($1::timestamptz)", claim.StartedAt.Add(2100*time.Millisecond)))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectErr(t, "after wait", <-done, ErrLeaseLost)
	if n := count(t, ctx, s, "alerts"); n != 0 {
		t.Errorf("alerts = %d", n)
	}
}

// waitForLock은 이 테스트의 database에서 잠금을 기다리는 연결이 생길 때까지 기다린다.
func waitForLock(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRuleChangedDuringRun(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(context.Context, *Store, Rule) error
		// 바뀐 규칙을 바로 다시 실행할 수 있는지
		runnable bool
	}{
		{"수정", func(ctx context.Context, s *Store, r Rule) error {
			r.Threshold++
			_, err := s.UpdateRule(ctx, "tester", r.ID, r.RuleSpec)
			return err
		}, true},
		{"비활성화", func(ctx context.Context, s *Store, r Rule) error {
			r.Enabled = false
			_, err := s.UpdateRule(ctx, "tester", r.ID, r.RuleSpec)
			return err
		}, false},
		{"삭제", func(ctx context.Context, s *Store, r Rule) error { return s.DeleteRule(ctx, "tester", r.ID) }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, ctx := openStore(t)
			s = s.at(0)
			rule := must[Rule](t)(s.CreateRule(ctx, "tester", spec("r")))
			claim := mustClaim(t, ctx, s)
			if err := tt.change(ctx, s, rule); err != nil {
				t.Fatal(err)
			}
			expectErr(t, "complete", s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(5)}}), ErrLeaseLost)
			if a, r := count(t, ctx, s, "alerts"), count(t, ctx, s, "rule_runs"); a != 0 || r != 0 {
				t.Errorf("alerts %d, runs %d", a, r)
			}
			if tt.runnable {
				if again := mustClaim(t, ctx, s); again.Threshold != 6 {
					t.Errorf("threshold = %d", again.Threshold)
				}
			} else {
				expectNoClaim(t, ctx, s)
			}
		})
	}
}

// 삭제가 끝나기를 기다린 완료는 결과를 버린다. DB의 기본 격리 수준이 달라도 같아야 한다.
func TestRuleDeletedWhileCompleting(t *testing.T) {
	s, ctx := openStore(t)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `DO $$ BEGIN
		EXECUTE format('ALTER DATABASE %I SET default_transaction_isolation = %L', current_database(), 'repeatable read');
	END $$`))
	s.pool.Reset() // 새 연결부터 적용된다.
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	claim := mustClaim(t, ctx, s.at(0))
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "DELETE FROM rules WHERE id = $1", rule.ID))
	done := make(chan error, 1)
	go func() { done <- s.at(0).CompleteRule(ctx, claim, Result{Detections: []Detection{detection(5)}}) }()
	waitForLock(t, ctx, s.pool)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectErr(t, "complete", <-done, ErrLeaseLost)
	if n := count(t, ctx, s, "alerts"); n != 0 {
		t.Errorf("alerts = %d", n)
	}
}

// 규칙을 잠근 채 멈춘 worker가 있어도 서버가 그 연결을 끊은 뒤 다른 worker가 규칙을 가져간다.
func TestClaimAfterStalledTransaction(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	mustClaim(t, ctx, s.at(0))
	stalled := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer stalled.Rollback(ctx)
	// 제품에서는 database.OpenPostgres가 모든 연결에 10초로 설정한다.
	must[pgconn.CommandTag](t)(stalled.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '3s'"))
	must[pgconn.CommandTag](t)(stalled.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", rule.ID))

	expired := s.at(lease)
	expectNoClaim(t, ctx, expired)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		claim, ok, err := expired.ClaimRule(ctx, lease)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if claim.ID != rule.ID {
				t.Errorf("claimed %q", claim.Name)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("멈춘 연결이 규칙을 계속 잠그고 있다")
		}
	}
	if err := stalled.Commit(ctx); err == nil {
		t.Error("멈춘 트랜잭션이 commit됐다")
	}
}

// 묶어 보내는 문장의 일부만 도착하고 멈춘 연결은 idle_in_transaction_session_timeout으로 끊기지 않는다. 결과를 기록하는 트랜잭션에는 전체 제한이 있어야 한다.
func TestCompleteRuleLimitsTransaction(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `
		CREATE FUNCTION check_limit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF current_setting('transaction_timeout') <> '5s' THEN RAISE EXCEPTION 'no limit'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER check_limit BEFORE INSERT ON rule_runs FOR EACH ROW EXECUTE FUNCTION check_limit()`))
	if err := s.at(0).CompleteRule(ctx, mustClaim(t, ctx, s.at(0)), Result{}); err != nil {
		t.Error(err)
	}
	// 풀로 돌아간 연결에는 남지 않는다.
	var limit string
	if err := s.pool.QueryRow(ctx, "SHOW transaction_timeout").Scan(&limit); err != nil || limit != "0" {
		t.Errorf("transaction_timeout = %q, %v", limit, err)
	}
}

func TestDeletedRuleKeepsAlerts(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.CreateRule(ctx, "tester", spec("지운 규칙")))
	if err := s.CompleteRule(ctx, mustClaim(t, ctx, s), Result{Detections: []Detection{detection(5)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRule(ctx, "tester", rule.ID); err != nil {
		t.Fatal(err)
	}
	got := must[[]Alert](t)(s.ListAlerts(ctx, AlertFilter{RuleID: rule.ID, Limit: 10}))
	if len(got) != 1 || got[0].RuleName != "지운 규칙" {
		t.Errorf("alerts = %+v", got)
	}
	if n := count(t, ctx, s, "rule_runs"); n != 0 {
		t.Errorf("runs = %d", n)
	}
}

func TestCooldown(t *testing.T) {
	const cooldown = 600 * time.Second
	for _, status := range []string{StatusOpen, StatusInvestigating, StatusClosed} {
		t.Run(status, func(t *testing.T) {
			s, ctx := openStore(t)
			must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
			run := func(offset time.Duration, d ...Detection) {
				t.Helper()
				now := s.at(offset)
				if err := now.CompleteRule(ctx, mustClaim(t, ctx, now), Result{Detections: d}); err != nil {
					t.Fatal(err)
				}
			}
			run(0, detection(9, eventA))
			first := alerts(t, ctx, s)[0]
			if status != StatusOpen {
				first = must[Alert](t)(s.at(0).SetAlertStatus(ctx, "tester", first.ID, status))
			}

			// 구간의 마지막 순간. 건수와 근거는 더하지 않고 바꾼다. 다른 그룹은 따로 센다.
			last := cooldown - time.Microsecond
			newer := detection(5, eventB)
			newer.FirstSeen, newer.LastSeen = base.Add(time.Minute), base.Add(2*time.Minute)
			newer.Title, newer.Summary = "다른 제목", "다른 요약"
			other := newer
			other.GroupKey = "src_ip=10.0.0.9"
			run(last, newer, other)
			want := first
			if status != StatusClosed {
				want.LastSeen, want.EventCount, want.EvidenceEventIDs, want.UpdatedAt = newer.LastSeen, 5, []string{eventB}, base.Add(last)
				want.Summary = newer.Summary // 건수와 함께 바뀐다.
			}
			if n := count(t, ctx, s, "alerts"); n != 2 {
				t.Errorf("alerts = %d, want 2", n)
			}
			if got := must[Alert](t)(s.GetAlert(ctx, first.ID)); !sameAlert(got, want) {
				t.Errorf("in cooldown = %+v\nwant %+v", got, want)
			}

			// 갱신은 구간을 늘리지 않는다. 구간이 끝나는 순간 이전 상태와 관계없이 새로 만든다.
			run(cooldown+15*time.Second, detection(7))
			got := alerts(t, ctx, s)
			if len(got) != 3 || got[0].EventCount != 7 || got[0].Status != StatusOpen || got[0].ID == first.ID {
				t.Errorf("after cooldown = %+v", got)
			}
			if got := must[Alert](t)(s.GetAlert(ctx, first.ID)); !sameAlert(got, want) {
				t.Errorf("이전 Alert가 바뀌었다: %+v", got)
			}
		})
	}
}

// 평가 구간이 앞으로 움직여 오래된 이벤트만 빠진 결과는 Alert를 바꾸지 않는다. 함께 기록하는 다른 그룹은 영향을 받지 않는다.
func TestReevaluationKeepsAlert(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	run := func(offset time.Duration, d ...Detection) {
		t.Helper()
		now := s.at(offset)
		if err := now.CompleteRule(ctx, mustClaim(t, ctx, now), Result{Detections: d}); err != nil {
			t.Fatal(err)
		}
	}
	var evidence []string // 최신순
	for i := range 8 {
		evidence = append(evidence, fmt.Sprintf("00000000-0000-4000-8000-%012d", i))
	}
	group := func(key string, d Detection) Detection {
		d.GroupKey = key
		return d
	}
	run(0, detection(8, evidence...))
	want := alerts(t, ctx, s)[0]
	expect := func(step string) {
		t.Helper()
		if got := must[Alert](t)(s.GetAlert(ctx, want.ID)); !sameAlert(got, want) {
			t.Fatalf("%s = %+v\nwant %+v", step, got, want)
		}
	}
	updated := func(offset time.Duration, d Detection) {
		want.EventCount, want.EvidenceEventIDs, want.UpdatedAt = d.EventCount, d.EvidenceEventIDs, base.Add(offset)
	}

	run(235*time.Second, detection(7, evidence[:7]...))
	expect("7건")
	run(250*time.Second, detection(6, evidence[:6]...), group("b", detection(5, eventA)))
	expect("6건")
	run(265*time.Second, group("c", detection(5, eventA)), detection(5, evidence[:5]...), group("b", detection(6, eventB)))
	expect("5건")
	others := map[string]int64{}
	for _, a := range alerts(t, ctx, s) {
		if a.ID != want.ID {
			others[a.GroupKey] = a.EventCount
		}
	}
	if len(others) != 2 || others["b"] != 6 || others["c"] != 5 {
		t.Errorf("다른 그룹 = %v", others)
	}
	earlier := detection(7, evidence[1:]...)
	earlier.LastSeen = base.Add(-time.Second)
	run(280*time.Second, earlier)
	expect("더 이른 7건")

	// 건수가 같거나 늘면 last_seen이 그대로여도 바꾼다.
	same := detection(8, eventA)
	run(295*time.Second, same)
	updated(295*time.Second, same)
	expect("같은 8건")
	more := detection(9, eventB)
	run(310*time.Second, more)
	updated(310*time.Second, more)
	expect("9건")

	// 새 이벤트가 있으면 건수가 줄어도 바꾼다.
	newer := detection(5, eventA)
	newer.LastSeen = base.Add(time.Microsecond)
	run(325*time.Second, newer)
	updated(325*time.Second, newer)
	want.LastSeen = newer.LastSeen
	expect("새 이벤트가 있는 5건")

	// closed면 건수가 늘어도, 새 이벤트가 있어도 바꾸지 않는다.
	want = must[Alert](t)(s.at(330*time.Second).SetAlertStatus(ctx, "tester", want.ID, StatusClosed))
	newest := detection(10, eventB)
	newest.LastSeen = base.Add(time.Minute)
	run(340*time.Second, newest)
	expect("closed")
}

func sameAlert(a, b Alert) bool {
	for _, alert := range []*Alert{&a, &b} {
		for _, at := range []*time.Time{&alert.FirstSeen, &alert.LastSeen, &alert.CreatedAt, &alert.UpdatedAt} {
			*at = at.UTC()
		}
	}
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b)
}

// 정확히 cooldown이 지난 시각에는 새로 만든다. 규칙을 고친 뒤 더 이른 이벤트가 잡혀도 last_seen은 뒤로 가지 않는다.
func TestCooldownBoundary(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	record := func(offset time.Duration, d Detection) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			return s.at(offset).recordDetections(ctx, tx, rule, []Detection{d})
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(0, detection(5))
	earlier := detection(6)
	earlier.FirstSeen, earlier.LastSeen = base.Add(-time.Hour), base.Add(-time.Hour)
	record(600*time.Second-time.Microsecond, earlier)
	if got := alerts(t, ctx, s); len(got) != 1 || got[0].EventCount != 6 || !got[0].LastSeen.Equal(base) {
		t.Fatalf("alerts = %+v", got)
	}
	record(600*time.Second, detection(7))
	if n := count(t, ctx, s, "alerts"); n != 2 {
		t.Errorf("alerts = %d, want 2", n)
	}
}

// lease가 막지 못해 같은 규칙의 결과가 동시에 기록되더라도 고유 제약이 Alert를 하나로 유지한다.
func TestRecordDetectionsConcurrently(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	// 첫 구간과, 이전 Alert가 있는 다음 구간을 모두 확인한다.
	for round := range 2 {
		now := s.at(time.Duration(round) * time.Hour)
		tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
		defer tx.Rollback(ctx)
		if err := now.recordDetections(ctx, tx, rule, []Detection{detection(5)}); err != nil {
			t.Fatal(err)
		}
		// 나머지는 commit 전의 Alert를 보지 못한 채 같은 구간을 만들려 한다.
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
					return now.recordDetections(ctx, tx, rule, []Detection{detection(6)})
				}); err != nil {
					t.Error(err)
				}
			})
		}
		waitForLock(t, ctx, s.pool)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if got := alerts(t, ctx, s); len(got) != round+1 || got[0].EventCount != 6 {
			t.Fatalf("round %d: alerts = %+v", round, got)
		}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT rule_id, rule_name, severity, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at FROM alerts LIMIT 1`)
	if kind := database.ErrorKind(err); kind != "sqlstate:23505" {
		t.Errorf("duplicate insert: %s", kind)
	}
}

func TestSetAlertStatus(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	if err := s.at(0).CompleteRule(ctx, mustClaim(t, ctx, s.at(0)), Result{Detections: []Detection{detection(5)}}); err != nil {
		t.Fatal(err)
	}
	id := alerts(t, ctx, s)[0].ID
	allowed := map[[2]string]bool{
		{"open", "investigating"}: true, {"open", "closed"}: true, {"investigating", "closed"}: true, {"closed", "investigating"}: true,
	}
	statuses := []string{"open", "investigating", "closed"}
	for _, from := range statuses {
		for _, to := range statuses {
			must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "UPDATE alerts SET status = $1", from))
			got, err := s.at(time.Minute).SetAlertStatus(ctx, "tester", id, to)
			if allowed[[2]string{from, to}] {
				if err != nil || got.Status != to || !got.UpdatedAt.Equal(base.Add(time.Minute)) {
					t.Errorf("%s -> %s = %+v, %v", from, to, got, err)
				}
				continue
			}
			if !errors.Is(err, ErrTransition) {
				t.Errorf("%s -> %s: err = %v, want ErrTransition", from, to, err)
			}
			if got := must[Alert](t)(s.GetAlert(ctx, id)); got.Status != from {
				t.Errorf("%s -> %s: 상태가 %s로 바뀌었다", from, to, got.Status)
			}
		}
	}
	_, err := s.SetAlertStatus(ctx, "tester", id, "resolved")
	expectInvalid(t, "unknown status", err, "status")
	for _, id := range []string{unknownID, "not-a-uuid"} {
		_, err := s.SetAlertStatus(ctx, "tester", id, StatusClosed)
		expectErr(t, "set "+id, err, ErrNotFound)
		_, err = s.GetAlert(ctx, id)
		expectErr(t, "get "+id, err, ErrNotFound)
	}

	// 동시에 닫으면 한 번만 성공한다.
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "UPDATE alerts SET status = 'open'"))
	var wg sync.WaitGroup
	var errs [6]error
	for i := range errs {
		wg.Go(func() { _, errs[i] = s.SetAlertStatus(ctx, "tester", id, StatusClosed) })
	}
	wg.Wait()
	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
		} else {
			expectErr(t, "concurrent close", err, ErrTransition)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d closes succeeded", succeeded)
	}
}

func TestListAlerts(t *testing.T) {
	s, ctx := openStore(t)
	low := spec("low")
	low.Severity = 2
	rules := []Rule{must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("high"))), must[Rule](t)(s.at(0).CreateRule(ctx, "tester", low))}
	// 규칙마다 같은 시각의 Alert 11개와 그보다 늦은 1개를 만든다.
	for range rules {
		var detections []Detection
		for i := range 11 {
			d := detection(5)
			d.GroupKey = fmt.Sprint(i)
			detections = append(detections, d)
		}
		if err := s.at(0).CompleteRule(ctx, mustClaim(t, ctx, s.at(0)), Result{Detections: detections}); err != nil {
			t.Fatal(err)
		}
	}
	for range rules {
		now := s.at(time.Minute)
		if err := now.CompleteRule(ctx, mustClaim(t, ctx, now), Result{Detections: []Detection{detection(5)}}); err != nil {
			t.Fatal(err)
		}
	}
	all := alerts(t, ctx, s)
	if len(all) != 24 || !slices.IsSortedFunc(all, func(a, b Alert) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	}) {
		t.Fatalf("%d alerts, or wrong order", len(all))
	}
	must[Alert](t)(s.SetAlertStatus(ctx, "tester", all[0].ID, StatusClosed))
	must[Alert](t)(s.SetAlertStatus(ctx, "tester", all[5].ID, StatusClosed))
	all = alerts(t, ctx, s)

	for _, tt := range []struct {
		name   string
		filter AlertFilter
		match  func(Alert) bool
		want   int
	}{
		{"전체", AlertFilter{}, func(Alert) bool { return true }, 24},
		{"상태", AlertFilter{Status: StatusClosed}, func(a Alert) bool { return a.Status == StatusClosed }, 2},
		{"심각도", AlertFilter{Severity: 2}, func(a Alert) bool { return a.Severity == 2 }, 12},
		{"규칙", AlertFilter{RuleID: rules[0].ID}, func(a Alert) bool { return a.RuleID == rules[0].ID }, 12},
		{"시간의 시작은 포함", AlertFilter{From: new(base.Add(time.Minute))}, func(a Alert) bool { return a.CreatedAt.After(base) }, 2},
		{"시간의 끝은 제외", AlertFilter{To: new(base.Add(time.Minute))}, func(a Alert) bool { return a.CreatedAt.Equal(base) }, 22},
		{"모두 적용", AlertFilter{Status: StatusOpen, Severity: 4, RuleID: rules[1].ID}, func(Alert) bool { return false }, 0},
	} {
		var want, got []string
		for _, a := range all {
			if tt.match(a) {
				want = append(want, a.ID)
			}
		}
		tt.filter.Limit = 5
		for {
			page := must[[]Alert](t)(s.ListAlerts(ctx, tt.filter))
			for _, a := range page {
				got = append(got, a.ID)
			}
			if len(page) < tt.filter.Limit {
				break
			}
			last := page[len(page)-1]
			tt.filter.Before = &AlertCursor{CreatedAt: last.CreatedAt, ID: last.ID}
		}
		if len(want) != tt.want || !slices.Equal(got, want) {
			t.Errorf("%s: got %d, want %d alerts in the same order", tt.name, len(got), len(want))
		}
	}

	for field, filter := range map[string]AlertFilter{
		"status": {Status: "x", Limit: 1}, "severity": {Severity: 6, Limit: 1}, "rule_id": {RuleID: "x", Limit: 1},
		"limit": {Limit: 1001}, "cursor": {Limit: 1, Before: &AlertCursor{ID: "x"}},
	} {
		_, err := s.ListAlerts(ctx, filter)
		expectInvalid(t, "list", err, field)
	}
}

func TestCountOpenAlerts(t *testing.T) {
	s, ctx := openStore(t)
	if got, err := s.CountOpenAlerts(ctx); err != nil || len(got) != 0 {
		t.Errorf("없을 때 = %v, %v", got, err)
	}
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `INSERT INTO alerts (rule_id, rule_name, severity, status, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT gen_random_uuid(), 'r', severity, status, '', 1, 't', '', $1, $1, 1, '{}', $1, $1
		FROM (VALUES (2, 'open', 3), (5, 'open', 1), (5, 'closed', 2), (4, 'investigating', 1)) v(severity, status, n), generate_series(1, n)`, base))
	if got := must[[]SeverityCount](t)(s.CountOpenAlerts(ctx)); !slices.Equal(got, []SeverityCount{{5, 1}, {2, 3}}) {
		t.Errorf("%v", got)
	}
}

func TestErrorsHideConnection(t *testing.T) {
	// 1번 포트에는 서버가 없다.
	pool := must[*pgxpool.Pool](t)(database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/hidden_db"))
	defer pool.Close()
	s := New(pool)
	_, createErr := s.CreateRule(t.Context(), "tester", spec("입력값"))
	_, _, claimErr := s.ClaimRule(t.Context(), lease)
	completeErr := s.CompleteRule(t.Context(), Claim{}, Result{})
	_, listErr := s.ListAlerts(t.Context(), AlertFilter{Limit: 1})
	_, countErr := s.CountOpenAlerts(t.Context())
	for want, err := range map[string]error{
		"create rule": createErr, "claim rule": claimErr, "complete rule": completeErr, "list alerts": listErr, "count open alerts": countErr,
	} {
		if err == nil || err.Error() != want+": connect" && err.Error() != want+": timeout" {
			t.Errorf("%s: err = %v", want, err)
		}
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := s.ListRules(canceled)
	expectErr(t, "canceled", err, context.Canceled)
}
