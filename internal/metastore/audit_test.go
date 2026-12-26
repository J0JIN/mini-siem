package metastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"minisiem/internal/auth"
)

// entries는 감사 로그를 적은 순서대로 "사람 한일 대상 내용"으로 읽는다.
func entries(t *testing.T, ctx context.Context, s *Store) []string {
	t.Helper()
	rows, _ := s.pool.Query(ctx, "SELECT concat_ws(' ', coalesce(actor, '-'), action, target, detail) FROM audit_log ORDER BY id")
	return must[[]string](t)(pgx.CollectRows(rows, pgx.RowTo[string]))
}

// alertOf는 규칙이 지금 만든 Alert 하나를 넣는다.
func alertOf(t *testing.T, ctx context.Context, s *Store, rule Rule) Alert {
	t.Helper()
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.at(0).recordDetections(ctx, tx, rule, []Detection{detection(1)})
	}); err != nil {
		t.Fatal(err)
	}
	return alerts(t, ctx, s)[0]
}

// 바뀐 것만, 바꾼 사람의 이름으로, 앞뒤를 알 수 있게 적는다.
func TestAudit(t *testing.T) {
	s, ctx := openStore(t)
	const secret = "secret-value"
	var want []string
	step := func(name string, err, wantErr error, recorded ...string) {
		t.Helper()
		expectErr(t, name, err, wantErr)
		want = append(want, recorded...)
		if got := entries(t, ctx, s); !slices.Equal(got, want) {
			t.Fatalf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	rule, err := s.CreateRule(ctx, "kim", spec("r"))
	const full = `{"name": "%s", "query": "action=failure", "enabled": true, "group_by": "src_ip", "severity": 4, "threshold": %d, ` +
		`"description": "d", "distinct_field": "", "window_seconds": 300, "cooldown_seconds": 600, "schedule_seconds": 15}`
	step("만들기", err, nil, "kim rule.create "+rule.ID+" "+fmt.Sprintf(full, "r", 5))
	_, err = s.UpdateRule(ctx, "lee", rule.ID, rule.RuleSpec)
	step("그대로 저장", err, nil)
	changed := rule.RuleSpec
	changed.Name, changed.Threshold = "new", 9
	_, err = s.UpdateRule(ctx, "lee", rule.ID, changed)
	step("고치기", err, nil, "lee rule.update "+rule.ID+` {"name": "r", "changes": {"name": ["r", "new"], "threshold": [5, 9]}}`)
	_, err = s.UpdateRule(ctx, "lee", rule.ID, changed)
	step("다시 보낸 고치기", err, nil)
	_, err = s.UpdateRule(ctx, "lee", unknownID, changed)
	step("없는 규칙 고치기", err, ErrNotFound)

	claim, err := s.ClaimRuleByID(ctx, "kim", rule.ID, lease)
	step("직접 실행", err, nil, "kim rule.run "+rule.ID+` {"name": "new"}`)
	_, err = s.ClaimRuleByID(ctx, "kim", rule.ID, lease)
	step("실행 중", err, ErrRuleBusy)
	_, err = s.ClaimRuleByID(ctx, "kim", unknownID, lease)
	step("없는 규칙 실행", err, ErrNotFound)
	step("결과 기록", s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(1)}}), nil)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "UPDATE rules SET next_run_at = now()"))
	step("worker의 실행", s.CompleteRule(ctx, mustClaim(t, ctx, s), Result{Detections: []Detection{detection(2)}}), nil)

	alert := alerts(t, ctx, s)[0]
	// jsonb는 열쇠를 길이와 이름순으로 두므로 바뀐 것이 rule_id의 앞이나 뒤에 온다.
	line := func(action, first, last string) string {
		return fmt.Sprintf(`%s %s {%s"rule_id": "%s", %s"group_key": "src_ip=10.0.0.8", "rule_name": "new"}`, action, alert.ID, first, rule.ID, last)
	}
	_, err = s.SetAlertStatus(ctx, "kim", alert.ID, StatusInvestigating)
	step("상태", err, nil, line("kim alert.status", `"status": ["open", "investigating"], `, ""))
	_, err = s.SetAlertStatus(ctx, "kim", alert.ID, StatusInvestigating)
	step("다시 보낸 상태", err, ErrTransition)
	_, err = s.SetAlertStatus(ctx, "kim", unknownID, StatusClosed)
	step("없는 Alert", err, ErrNotFound)
	_, err = s.SetAlertAssignee(ctx, "lee", alert.ID, "김하나")
	step("담당자", err, nil, line("lee alert.assignee", "", `"assignee": ["", "김하나"], `))
	_, err = s.SetAlertAssignee(ctx, "lee", alert.ID, "김하나")
	step("같은 담당자", err, nil)
	_, err = s.SetAlertAssignee(ctx, "lee", unknownID, "김하나")
	step("없는 Alert의 담당자", err, ErrNotFound)
	_, err = s.AddAlertNote(ctx, "kim", alert.ID, secret)
	step("메모", err, nil, line("kim alert.note", `"note_id": 1, `, ""))
	_, err = s.AddAlertNote(ctx, "kim", unknownID, secret)
	step("없는 Alert의 메모", err, ErrNotFound)

	step("지우기", s.DeleteRule(ctx, "kim", rule.ID), nil, "kim rule.delete "+rule.ID+" "+fmt.Sprintf(full, "new", 9))
	step("다시 보낸 지우기", s.DeleteRule(ctx, "kim", rule.ID), ErrNotFound)
	_, err = s.SetAlertStatus(ctx, "kim", alert.ID, StatusClosed)
	step("규칙을 지운 뒤", err, nil, line("kim alert.status", `"status": ["investigating", "closed"], `, ""))

	p := password()
	step("계정", s.CreateUser(ctx, AdminCommand, "kim", p), nil, "_admin user.create kim {}")
	step("있는 계정", s.CreateUser(ctx, AdminCommand, "kim", p), ErrExists)
	step("로그인", s.CreateSession(ctx, "kim", p, auth.Digest(secret), nil, time.Hour), nil, "kim login  {}")
	step("틀린 비밀번호", s.CreateSession(ctx, "kim", password(), auth.Digest("x"), nil, time.Hour), ErrNotFound)
	step("로그아웃", s.DeleteSession(ctx, auth.Digest(secret)), nil, "kim logout  {}")
	step("다시 보낸 로그아웃", s.DeleteSession(ctx, auth.Digest(secret)), nil)
	step("비밀번호", s.SetPassword(ctx, AdminCommand, "kim", p), nil, "_admin user.password kim {}")
	step("끄기", s.DisableUser(ctx, AdminCommand, "kim"), nil, "_admin user.disable kim {}")
	step("다시 끄기", s.DisableUser(ctx, AdminCommand, "kim"), nil)
	step("켜기", s.SetPassword(ctx, AdminCommand, "kim", p), nil, `_admin user.password kim {"enabled": [false, true]}`)
	step("없는 계정", errors.Join(s.SetPassword(ctx, AdminCommand, "x", p), s.DisableUser(ctx, AdminCommand, "x")), ErrNotFound)
	step("토큰", s.CreateIngestToken(ctx, AdminCommand, "web", auth.Digest(secret)), nil, "_admin token.create web {}")
	step("있는 토큰", s.CreateIngestToken(ctx, AdminCommand, "web", auth.Digest("x")), ErrExists)
	step("토큰 끄기", s.DisableIngestToken(ctx, AdminCommand, "web"), nil, "_admin token.disable web {}")
	step("다시 토큰 끄기", s.DisableIngestToken(ctx, AdminCommand, "web"), nil)
	step("없는 토큰", s.DisableIngestToken(ctx, AdminCommand, "x"), ErrNotFound)

	// 규칙, Alert, 계정이 DB에서 사라져도 기록은 남는다.
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM alerts"))
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM users"))
	step("모두 지움", nil, nil)
	if text := strings.Join(want, "\n"); strings.Contains(text, secret) || strings.Contains(text, fmt.Sprintf("%x", auth.Digest(secret))) {
		t.Error("비밀 값이 있다")
	}
}

// 적지 못하면 바꾸지도 않는다. 이름이 비어 있을 때도 같다.
func TestChangeNeedsAudit(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.CreateRule(ctx, "kim", spec("r")))
	alert, p := alertOf(t, ctx, s, rule), password()
	expectErr(t, "준비", errors.Join(s.CreateUser(ctx, AdminCommand, "kim", p), s.CreateIngestToken(ctx, AdminCommand, "web", auth.Digest("t")),
		s.CreateSession(ctx, "kim", p, auth.Digest("s"), nil, time.Hour)), nil)
	other := rule.RuleSpec
	other.Threshold++
	byUser := map[string]func(Actor) error{
		"규칙 만들기": func(by Actor) error { _, err := s.CreateRule(ctx, by, spec("x")); return err },
		"규칙 고치기": func(by Actor) error { _, err := s.UpdateRule(ctx, by, rule.ID, other); return err },
		"규칙 지우기": func(by Actor) error { return s.DeleteRule(ctx, by, rule.ID) },
		"규칙 실행":  func(by Actor) error { _, err := s.ClaimRuleByID(ctx, by, rule.ID, lease); return err },
		"상태":     func(by Actor) error { _, err := s.SetAlertStatus(ctx, by, alert.ID, StatusClosed); return err },
		"담당자":    func(by Actor) error { _, err := s.SetAlertAssignee(ctx, by, alert.ID, "a"); return err },
		"메모":     func(by Actor) error { _, err := s.AddAlertNote(ctx, by, alert.ID, "a"); return err },
		"계정 만들기": func(by Actor) error { return s.CreateUser(ctx, by, "lee", p) },
		"비밀번호":   func(by Actor) error { return s.SetPassword(ctx, by, "kim", password()) },
		"계정 끄기":  func(by Actor) error { return s.DisableUser(ctx, by, "kim") },
		"토큰 만들기": func(by Actor) error { return s.CreateIngestToken(ctx, by, "db", auth.Digest("x")) },
		"토큰 끄기":  func(by Actor) error { return s.DisableIngestToken(ctx, by, "web") },
	}
	dump := func() (text string) {
		t.Helper()
		for _, table := range []string{"rules", "rule_runs", "alerts", "alert_notes", "users", "sessions", "ingest_tokens", "audit_log"} {
			var rows string
			if err := s.pool.QueryRow(ctx, "SELECT coalesce(string_agg(x::text, E'\\n' ORDER BY x::text), '') FROM "+table+" x").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			text += table + "\n" + rows + "\n"
		}
		return text
	}
	before := dump()
	for name, call := range byUser {
		if err := call(""); err == nil || !strings.Contains(err.Error(), "sqlstate:23514") {
			t.Errorf("이름 없는 %s: %v", name, err)
		}
	}
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "ALTER TABLE audit_log ADD CONSTRAINT broken CHECK (false) NOT VALID"))
	for name, call := range byUser {
		if err := call("kim"); err == nil || !strings.Contains(err.Error(), "sqlstate:23514") {
			t.Errorf("적지 못한 %s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"로그인":    s.CreateSession(ctx, "kim", p, auth.Digest("s2"), auth.Digest("s"), time.Hour),
		"로그아웃":   s.DeleteSession(ctx, auth.Digest("s")),
		"틀린 로그인": s.LoginFailed(ctx, "kim"),
	} {
		if err == nil {
			t.Errorf("적지 못한 %s: 성공했다", name)
		}
	}
	if after := dump(); after != before {
		t.Errorf("바뀌었다\n%s\n%s", before, after)
	}
}

// 계정마다, 그리고 없는 아이디를 합쳐 한 시간에 maxAuditedFailures건까지 적고 마지막 것에 표시한다.
func TestLoginFailed(t *testing.T) {
	s, ctx := openStore(t)
	p := password()
	expectErr(t, "계정", errors.Join(s.CreateUser(ctx, AdminCommand, "kim", p), s.CreateUser(ctx, AdminCommand, "lee", p), s.CreateUser(ctx, AdminCommand, "off", p),
		s.DisableUser(ctx, AdminCommand, "off")), nil)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM audit_log"))
	fail := func(at time.Duration, names ...string) {
		t.Helper()
		for _, name := range names {
			expectErr(t, "실패", s.at(at).LoginFailed(ctx, name), nil)
		}
	}
	expect := func(step string, want map[string]int) {
		t.Helper()
		got := map[string]int{}
		for _, line := range entries(t, ctx, s) {
			got[line]++
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", step, got, want)
		}
	}
	const kim, lee, off, nobody, full = "kim login.failed  ", "lee login.failed  ", "off login.failed  ", "- login.failed  ", `{"limit_reached": true}`
	for i := range maxAuditedFailures * 2 { // 아이디 칸에는 무엇이든 올 수 있다.
		fail(time.Duration(i)*time.Second, []string{"nobody", "Secret Value!", "\x00", "\xff", "_admin", "", strings.Repeat("x", 1<<20)}[i%7])
	}
	expect("없는 아이디", map[string]int{nobody + "{}": maxAuditedFailures - 1, nobody + full: 1})
	fail(time.Minute, "kim", "off")
	expect("없는 아이디로 채워도 있는 계정은 적는다", map[string]int{nobody + "{}": maxAuditedFailures - 1, nobody + full: 1, kim + "{}": 1, off + "{}": 1})
	for range maxAuditedFailures * 2 {
		fail(2*time.Minute, "kim")
	}
	fail(2*time.Minute, "lee")
	want := map[string]int{nobody + "{}": maxAuditedFailures - 1, nobody + full: 1, kim + "{}": maxAuditedFailures - 1, kim + full: 1, off + "{}": 1, lee + "{}": 1}
	expect("계정의 상한", want)
	fail(time.Hour+time.Minute-time.Microsecond, "kim")
	expect("한 시간이 지나기 전", want)
	fail(time.Hour+time.Minute, "kim", "kim") // 첫 실패만 한 시간이 지났다.
	want[kim+full]++
	expect("한 시간이 지난 뒤", want)
}

// 가장 긴 규칙도 적을 수 있다. 상한이 작으면 규칙을 고치지 못한다.
func TestAuditSize(t *testing.T) {
	s, ctx := openStore(t)
	long := func(char string) RuleSpec {
		r := spec("")
		r.Name, r.Description, r.Query = strings.Repeat(char, 200), strings.Repeat(char, 4096), strings.Repeat(char, 4096)
		r.GroupBy, r.DistinctField = strings.Repeat(char, 200), strings.Repeat(char, 200)
		r.WindowSeconds, r.Threshold, r.CooldownSeconds, r.ScheduleSeconds = 1<<31-1, 1<<31-1, 1<<31-1, 1<<31-1
		return r
	}
	first, second := long("\x01"), long("\x02")
	second.Enabled, second.Severity, second.WindowSeconds, second.Threshold, second.CooldownSeconds, second.ScheduleSeconds = false, 5, 1<<31-2, 1<<31-2, 1<<31-2, 1<<31-2
	rule := must[Rule](t)(s.CreateRule(ctx, "kim", first))
	must[Rule](t)(s.UpdateRule(ctx, "kim", rule.ID, second))
	expectErr(t, "지우기", s.DeleteRule(ctx, "kim", rule.ID), nil)
	got, _, err := s.ListAudit(ctx, AuditFilter{Limit: 3})
	if err != nil || len(got) != 3 {
		t.Fatal(len(got), err)
	}
	var detail struct{ Changes map[string][2]any }
	if err := json.Unmarshal([]byte(got[1].Detail), &detail); err != nil || len(detail.Changes) != 11 || detail.Changes["query"] != [2]any{first.Query, second.Query} {
		t.Errorf("바뀐 필드 %d개, %v", len(detail.Changes), err)
	}
	t.Logf("가장 긴 기록 %d바이트", len(got[1].Detail))
}

func TestListAudit(t *testing.T) {
	s, ctx := openStore(t)
	for i := range 6 { // 0초, 1초, 2초에 kim과 lee
		at := s.at(time.Duration(i/2) * time.Second)
		expectErr(t, "기록", at.CreateUser(ctx, []Actor{"kim", "lee"}[i%2], fmt.Sprint(i), password()), nil)
	}
	at := func(seconds int) *time.Time { v := base.Add(time.Duration(seconds) * time.Second); return &v }
	for _, tt := range []struct {
		filter AuditFilter
		want   string
		more   bool
	}{
		{AuditFilter{Limit: 6}, "543210", false}, {AuditFilter{Limit: 5}, "54321", true}, {AuditFilter{Actor: "kim", Limit: 9}, "420", false},
		{AuditFilter{From: at(1), Limit: 9}, "5432", false}, {AuditFilter{To: at(1), Limit: 9}, "10", false},
		{AuditFilter{Actor: "lee", From: at(1), To: at(2), Limit: 9}, "3", false}, {AuditFilter{Actor: "x", Limit: 9}, "", false},
	} {
		got, more, err := s.ListAudit(ctx, tt.filter)
		targets := ""
		for _, e := range got {
			targets += e.Target
		}
		if err != nil || targets != tt.want || more != tt.more {
			t.Errorf("%+v: %q, %v, %v; want %q, %v", tt.filter, targets, more, err, tt.want, tt.more)
		}
	}
	for _, limit := range []int{0, MaxAuditEntries + 1} {
		_, _, err := s.ListAudit(ctx, AuditFilter{Limit: limit})
		expectInvalid(t, "건수", err, "limit")
	}
}

// 사람들의 변경과 worker의 실행이 같은 행에서 겹쳐도 교착이나 직렬화 실패가 없고, 기록의 앞뒤가 바꾼 순서대로 이어진다.
func TestAuditTogether(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.CreateRule(ctx, "kim", spec("r")))
	alert, p := alertOf(t, ctx, s, rule), password()
	expectErr(t, "계정", s.CreateUser(ctx, AdminCommand, "kim", p), nil)
	const rounds = 25
	people := map[string]func(worker, i int) error{
		"rule.update": func(w, i int) error {
			r := rule.RuleSpec
			r.Threshold = int32(10 + 1000*w + i)
			_, err := s.UpdateRule(ctx, "kim", rule.ID, r)
			return err
		},
		"alert.assignee": func(w, i int) error {
			_, err := s.SetAlertAssignee(ctx, "kim", alert.ID, fmt.Sprint(w, "-", i))
			return err
		},
		"alert.status": func(w, i int) error {
			_, err := s.SetAlertStatus(ctx, "kim", alert.ID, []string{StatusInvestigating, StatusClosed}[i%2])
			return err
		},
		"rule.run": func(int, int) error {
			claim, err := s.ClaimRuleByID(ctx, "kim", rule.ID, lease)
			if err != nil {
				return err
			}
			if err := s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(3)}}); !errors.Is(err, ErrLeaseLost) {
				return err
			}
			return nil
		},
		"login": func(w, i int) error {
			digest := auth.Digest(fmt.Sprint(w, "-", i))
			if err := s.CreateSession(ctx, "kim", p, digest, nil, time.Hour); err != nil {
				return err
			}
			return s.DeleteSession(ctx, digest)
		},
	}
	var mu sync.Mutex
	done := map[string]int{}
	var wg, worker sync.WaitGroup
	for action, call := range people {
		for w := range 2 {
			wg.Go(func() {
				for i := range rounds {
					err := call(w, i)
					switch {
					case err == nil:
						mu.Lock()
						done[action]++
						mu.Unlock()
					case !errors.Is(err, ErrTransition) && !errors.Is(err, ErrRuleBusy):
						t.Errorf("%s: %v", action, err)
						return
					}
				}
			})
		}
	}
	stop, runs := make(chan struct{}), 0
	worker.Go(func() {
		for {
			select {
			case <-stop:
				if runs > 0 { // 규칙을 고치는 동안에는 한 번도 끝내지 못할 수 있다.
					return
				}
			default:
			}
			if _, err := s.pool.Exec(ctx, "UPDATE rules SET next_run_at = now() - interval '1 second'"); err != nil {
				t.Error(err)
				return
			}
			claim, ok, err := s.ClaimRule(ctx, lease)
			if err == nil && ok {
				err = s.CompleteRule(ctx, claim, Result{Detections: []Detection{detection(int64(runs + 5))}})
				if err == nil {
					runs++
				}
			}
			if err != nil && !errors.Is(err, ErrLeaseLost) {
				t.Errorf("worker: %v", err)
				return
			}
		}
	})
	wg.Wait()
	close(stop)
	worker.Wait()

	rows, _ := s.pool.Query(ctx, `SELECT action, coalesce(detail->'changes'->'threshold', detail->'status', detail->'assignee', '[]')::text FROM audit_log
		WHERE action NOT IN ('rule.create', 'user.create', 'logout') ORDER BY id`)
	type entry struct{ Action, Values string }
	last, recorded := map[string]any{"rule.update": 5.0, "alert.status": "open", "alert.assignee": ""}, map[string]int{}
	for _, e := range must[[]entry](t)(pgx.CollectRows(rows, pgx.RowToStructByPos[entry])) {
		recorded[e.Action]++
		var values []any
		if err := json.Unmarshal([]byte(e.Values), &values); err != nil {
			t.Fatal(err)
		}
		if len(values) == 2 {
			if values[0] != last[e.Action] {
				t.Errorf("%s: 앞의 값 %v, 앞 기록의 뒤 값 %v", e.Action, values[0], last[e.Action])
			}
			last[e.Action] = values[1]
		}
	}
	now, state := must[Rule](t)(s.GetRule(ctx, rule.ID)), must[Alert](t)(s.GetAlert(ctx, alert.ID))
	if last["rule.update"] != float64(now.Threshold) || last["alert.status"] != state.Status || last["alert.assignee"] != state.Assignee {
		t.Errorf("마지막 기록 %v, 지금 %d %s %q", last, now.Threshold, state.Status, state.Assignee)
	}
	if t.Logf("사람의 변경 %v, worker의 실행 %d번", done, runs); !reflect.DeepEqual(recorded, done) || runs == 0 {
		t.Errorf("기록 %v, 바꾼 수 %v", recorded, done)
	}
}

// DB의 기본 격리 수준이 달라도 겹친 변경이 직렬화 실패로 끝나지 않는다.
func TestChangeIsolation(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.CreateRule(ctx, "kim", spec("r")))
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `DO $$ BEGIN
		EXECUTE format('ALTER DATABASE %I SET default_transaction_isolation = %L', current_database(), 'serializable');
	END $$`))
	s.pool.Reset()
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "UPDATE rules SET threshold = 6"))
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			r := rule.RuleSpec
			r.Threshold = int32(7 + i)
			if _, err := s.UpdateRule(ctx, "kim", rule.ID, r); err != nil {
				t.Error(err)
			}
		})
	}
	waitForLocks(t, s, 3)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if got := entries(t, ctx, s); len(got) != 4 || !strings.Contains(got[1], `"threshold": [6, `) {
		t.Errorf("기록 = %v", got)
	}
}
