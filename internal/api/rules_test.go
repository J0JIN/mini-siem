package api

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/auth"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
	"minisiem/internal/postgrestest"
	"minisiem/internal/search"
	chschema "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

// ruleBody는 같은 IP의 로그인 실패 5건을 찾는 규칙에서 change만 바꾼 요청이다. 값이 nil이면 필드를 뺀다.
func ruleBody(change fields) string {
	body := fields{
		"name": "반복 로그인 실패", "description": "d", "enabled": true, "query": "category=authentication action=failure",
		"window_seconds": 300, "threshold": 5, "group_by": "src_ip", "severity": 4, "cooldown_seconds": 600, "schedule_seconds": 15,
	}
	for name, value := range change {
		if body[name] = value; value == nil {
			delete(body, name)
		}
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func callRules(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := newRequest("rules"+path, "application/json", strings.NewReader(body))
	req.Method = method
	return do(handler, req)
}

// stubRules는 모든 호출에서 call을 부르는 규칙 저장소다.
type stubRules struct {
	call func(ctx context.Context, name string) error
	runs *[]metastore.Result
}

func (s stubRules) rule(ctx context.Context, name string) (metastore.Rule, error) {
	return metastore.Rule{ID: testID, RuleSpec: metastore.RuleSpec{Name: "r", Query: "host=a", WindowSeconds: 60, Threshold: 1}}, s.call(ctx, name)
}
func (s stubRules) ListRules(ctx context.Context) ([]metastore.Rule, error) {
	return nil, s.call(ctx, "list")
}
func (s stubRules) GetRule(ctx context.Context, _ string) (metastore.Rule, error) {
	return s.rule(ctx, "get")
}
func (s stubRules) GetRuleNow(ctx context.Context, _ string) (metastore.Rule, time.Time, error) {
	rule, err := s.rule(ctx, "get")
	return rule, time.Now(), err
}
func (s stubRules) CreateRule(ctx context.Context, _ metastore.Actor, _ metastore.RuleSpec) (metastore.Rule, error) {
	return s.rule(ctx, "create")
}
func (s stubRules) UpdateRule(ctx context.Context, _ metastore.Actor, _ string, _ metastore.RuleSpec) (metastore.Rule, error) {
	return s.rule(ctx, "update")
}
func (s stubRules) DeleteRule(ctx context.Context, _ metastore.Actor, _ string) error {
	return s.call(ctx, "delete")
}
func (s stubRules) ClaimRuleByID(ctx context.Context, _ metastore.Actor, _ string, _ time.Duration) (metastore.Claim, error) {
	rule, err := s.rule(ctx, "claim")
	return metastore.Claim{Rule: rule, StartedAt: time.Now()}, err
}
func (s stubRules) CompleteRule(ctx context.Context, _ metastore.Claim, result metastore.Result) error {
	*s.runs = append(*s.runs, result)
	return s.call(ctx, "complete")
}

func (s stubRules) alert(ctx context.Context, name string) (metastore.Alert, error) {
	return metastore.Alert{ID: testID, Status: metastore.StatusOpen, LastSeen: time.Now(), EvidenceEventIDs: []string{testID}}, s.call(ctx, name)
}
func (s stubRules) ListAlerts(ctx context.Context, _ metastore.AlertFilter) ([]metastore.Alert, error) {
	return nil, s.call(ctx, "list alerts")
}
func (s stubRules) GetAlert(ctx context.Context, _ string) (metastore.Alert, error) {
	return s.alert(ctx, "get alert")
}
func (s stubRules) SetAlertStatus(ctx context.Context, _ metastore.Actor, _, _ string) (metastore.Alert, error) {
	return s.alert(ctx, "set status")
}
func (s stubRules) SetAlertAssignee(ctx context.Context, _ metastore.Actor, _, _ string) (metastore.Alert, error) {
	return s.alert(ctx, "set assignee")
}
func (s stubRules) AddAlertNote(ctx context.Context, _ metastore.Actor, _, body string) (metastore.AlertNote, error) {
	if body == "" {
		return metastore.AlertNote{}, event.ValidationError{{Field: "body", Message: "must be 1 to 4096 bytes"}}
	}
	return metastore.AlertNote{Body: body}, s.call(ctx, "add note")
}
func (s stubRules) ListAlertNotes(ctx context.Context, _ string) ([]metastore.AlertNote, error) {
	return nil, s.call(ctx, "list notes")
}

func (s stubRules) ListSavedSearches(ctx context.Context) ([]metastore.SavedSearch, error) {
	return nil, s.call(ctx, "list searches")
}
func (s stubRules) CreateSavedSearch(ctx context.Context, spec metastore.SearchSpec) (metastore.SavedSearch, error) {
	return metastore.SavedSearch{ID: testID, SearchSpec: spec}, s.call(ctx, "create search")
}
func (s stubRules) DeleteSavedSearch(ctx context.Context, _ string) error {
	return s.call(ctx, "delete search")
}

// examplePassword는 docs/openapi.json의 로그인 예시와 같다. 반복 횟수가 작아 바로 확인된다.
var examplePassword = func() auth.Password {
	hash, _ := pbkdf2.Key(sha256.New, "example password 1", []byte("salt"), 1, sha256.Size)
	return auth.Password{Salt: []byte("salt"), Iterations: 1, Hash: hash}
}()

func (s stubRules) UserPassword(ctx context.Context, _ string) (auth.Password, error) {
	return examplePassword, s.call(ctx, "user password")
}
func (s stubRules) CreateSession(ctx context.Context, _ string, _ auth.Password, _, _ []byte, _ time.Duration) error {
	return s.call(ctx, "create session")
}
func (s stubRules) SessionUser(ctx context.Context, _ []byte) (string, error) {
	return "tester", s.call(ctx, "session")
}
func (s stubRules) DeleteSession(ctx context.Context, _ []byte) error {
	return s.call(ctx, "delete session")
}
func (s stubRules) LoginFailed(ctx context.Context, _ string) error {
	return s.call(ctx, "login failed")
}
func (s stubRules) CheckIngestToken(ctx context.Context, _ []byte) error { return s.call(ctx, "token") }

func (s stubRules) SetGroupedAlertStatus(ctx context.Context, _ metastore.Actor, _, _ string, _ int32) (metastore.Alert, error) {
	return s.alert(ctx, "set status")
}
func (s stubRules) ListAlertGroups(ctx context.Context, _ string, _ int32) ([]metastore.AlertGroup, error) {
	return nil, s.call(ctx, "list groups")
}
func (s stubRules) CountNewGroupAlerts(ctx context.Context) (int64, error) {
	return 0, s.call(ctx, "count new groups")
}

func (s stubRules) CountOpenAlerts(ctx context.Context) ([]metastore.SeverityCount, error) {
	return nil, s.call(ctx, "count alerts")
}

func (s stubRules) RuleStats(ctx context.Context, _ time.Duration) (metastore.RuleStats, error) {
	return metastore.RuleStats{Runs: map[string]int64{"": 3, "timeout": 1, "canceled": 1, "result_too_large": 1, "clickhouse:241": 1, "clickhouse:60": 1, "secret_value": 1}, Overdue: 2,
		Delay: 1500 * time.Millisecond}, s.call(ctx, "stats")
}

func TestRuleRequests(t *testing.T) {
	handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
		stubRules{func(context.Context, string) error { return nil }, new([]metastore.Result)})
	invalid := func(field string) string {
		return `"code":"invalid_rule","message":"규칙이 올바르지 않습니다.","details":{"errors":[{"field":"` + field
	}
	for _, tt := range []struct {
		name, method, path, body string
		status                   int
		want                     string
	}{
		{"목록", "GET", "", "", 200, `{"items":[]}`},
		{"생성", "POST", "", ruleBody(nil), 201, `"last_run":null`},
		{"수정", "PUT", "/" + testID, ruleBody(nil), 200, `"id":"` + testID},
		{"선택 필드", "POST", "", ruleBody(fields{"description": nil, "group_by": nil}), 201, `"id":`},
		{"삭제", "DELETE", "/" + testID, "", 204, ""},
		{"대문자 id", "GET", "/" + strings.ToUpper(testID), "", 200, `"id":`},
		{"잘못된 id", "GET", "/secret-value", "", 400, `"code":"invalid_id"`},
		{"잘못된 id로 실행", "POST", "/secret-value/run", "", 400, `"code":"invalid_id"`},
		{"JSON 아님", "POST", "", "secret-value", 400, `"code":"invalid_request"`},
		{"모르는 필드", "POST", "", ruleBody(fields{"secret-value": 1}), 400, `"code":"invalid_request"`},
		{"tenant 지정", "POST", "", ruleBody(fields{"tenant_id": "other"}), 400, `"code":"invalid_request"`},
		{"타입", "POST", "", ruleBody(fields{"threshold": "secret-value"}), 400, invalid("threshold")},
		{"정수 범위", "POST", "", ruleBody(fields{"window_seconds": 1 << 40}), 400, invalid("window_seconds")},
		{"enabled 없음", "PUT", "/" + testID, ruleBody(fields{"enabled": nil}), 400, invalid("enabled")},
		{"threshold 없음", "POST", "", ruleBody(fields{"threshold": nil}), 400, invalid("threshold")},
		{"window가 간격보다 짧음", "PUT", "/" + testID, ruleBody(fields{"window_seconds": 89}), 400, invalid("window_seconds")},
		{"검색식의 명령", "POST", "", ruleBody(fields{"query": "host=a | stats count"}), 400,
			invalid(`query","message":"commands after | are not allowed here; write only conditions","position":10}]`)},
		{"검색식 문법", "POST", "", ruleBody(fields{"query": "host=secret-value ("}), 400, `"position":19`},
		{"묶을 수 없는 필드", "POST", "", ruleBody(fields{"group_by": "message"}), 400, invalid("group_by")},
		{"셀 수 없는 필드", "POST", "", ruleBody(fields{"distinct_field": "message"}), 400, invalid("distinct_field")},
		{"묶은 필드의 값을 셈", "POST", "", ruleBody(fields{"distinct_field": "src_ip"}), 400, invalid("distinct_field")},
		{"distinct_field의 타입", "POST", "", ruleBody(fields{"distinct_field": 1}), 400, invalid("distinct_field")},
	} {
		rec := callRules(handler, tt.method, tt.path, tt.body)
		body := rec.Body.String()
		if rec.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, "secret-value") {
			t.Errorf("%s: %d %s, want %d %s", tt.name, rec.Code, body, tt.status, tt.want)
		}
	}
	for path, allow := range map[string]string{
		"": "GET, HEAD, POST", "/" + testID: "GET, HEAD, PUT, DELETE", "/" + testID + "/preview": "POST", "/" + testID + "/run": "POST",
	} {
		if rec := callRules(handler, "PATCH", path, ""); rec.Code != 405 || rec.Header().Get("Allow") != allow {
			t.Errorf("PATCH %s = %d, Allow %q", path, rec.Code, rec.Header().Get("Allow"))
		}
	}
	req := newRequest("rules", "text/plain", strings.NewReader(ruleBody(nil)))
	if rec := do(handler, req); rec.Code != 415 {
		t.Errorf("text/plain = %d", rec.Code)
	}
}

var ruleCalls = []struct{ method, path, body string }{
	{"GET", "", ""}, {"POST", "", ruleBody(nil)}, {"GET", "/" + testID, ""}, {"PUT", "/" + testID, ruleBody(nil)},
	{"DELETE", "/" + testID, ""}, {"POST", "/" + testID + "/preview", ""}, {"POST", "/" + testID + "/run", ""},
}

// PostgreSQL이 멈춰 있어도 정한 시간에 끝나고, 그동안 검색 자리를 차지하지 않는다.
func TestRuleStoreHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, insertFunc(saveAll), searchFunc(func(context.Context) error { return nil }),
			stubRules{func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }, nil})
		var wg sync.WaitGroup
		for range maxResponding {
			for _, call := range ruleCalls {
				wg.Go(func() {
					start := time.Now()
					rec := callRules(handler, call.method, call.path, call.body)
					if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"rule_store_failed"`) || time.Since(start) != ruleStoreTimeout {
						t.Errorf("%s %s: %d %s (%s)", call.method, call.path, rec.Code, rec.Body, time.Since(start))
					}
				})
			}
		}
		synctest.Wait()
		start := time.Now()
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 {
			t.Errorf("검색 = %d %s", rec.Code, rec.Body)
		}
		if rec := do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON("")))); rec.Code != 200 {
			t.Errorf("수집 = %d %s", rec.Code, rec.Body)
		}
		if time.Since(start) != 0 {
			t.Errorf("%s 기다렸다", time.Since(start))
		}
		wg.Wait()
	})
}

// 모든 단계가 제한 시간을 다 쓰고 이벤트 저장소가 기한을 무시해도 쓰기 제한 안에 응답하고 실패를 기록한다.
func TestRunTimeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var runs []metastore.Result
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { <-release; return nil }),
			stubRules{func(ctx context.Context, name string) error {
				if name == "complete" {
					<-ctx.Done()
					return ctx.Err()
				}
				time.Sleep(ruleStoreTimeout - time.Millisecond)
				return nil
			}, &runs})
		start := time.Now()
		rec := callRules(handler, "POST", "/"+testID+"/run", "")
		if elapsed := time.Since(start); rec.Code != 503 || !strings.Contains(rec.Body.String(), "rule_store_failed") || elapsed > responseLimit-500*time.Millisecond {
			t.Errorf("%d %s (%s)", rec.Code, rec.Body, elapsed)
		}
		if want := []metastore.Result{{ErrorCode: "timeout"}, {ErrorCode: "record_failed"}}; !reflect.DeepEqual(runs, want) {
			t.Errorf("기록 = %+v", runs)
		}

		// 끝나지 않은 평가 쿼리도 검색과 같은 상한에 들어간다. 자리가 없으면 규칙을 맡지 않는다.
		var wg sync.WaitGroup
		for range maxSearching - 1 {
			wg.Go(func() { callRules(handler, "POST", "/"+testID+"/preview", "") })
		}
		time.Sleep(ruleStoreTimeout)
		runs = nil
		for _, path := range []string{"/preview", "/run"} {
			if rec := callRules(handler, "POST", "/"+testID+path, ""); rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
				t.Errorf("자리가 없을 때 %s = %d %s", path, rec.Code, rec.Body)
			}
		}
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 429 {
			t.Errorf("자리가 없을 때 검색 = %d", rec.Code)
		}
		if runs != nil {
			t.Errorf("맡지 않은 규칙을 기록했다: %+v", runs)
		}
		close(release)
		wg.Wait()
	})
}

// 쿼리를 실행하지 않고 끝나도 검색 자리를 돌려준다.
func TestRuleErrorsReleaseSlots(t *testing.T) {
	for name, tt := range map[string]struct {
		at     string
		err    error
		status int
		code   string
	}{
		"실행 중":     {"claim", metastore.ErrRuleBusy, 409, "rule_running"},
		"없는 규칙":    {"claim", metastore.ErrNotFound, 404, "rule_not_found"},
		"바뀐 규칙":    {"complete", metastore.ErrLeaseLost, 409, "rule_changed"},
		"기록 실패":    {"complete", errors.New("connect"), 503, "rule_store_failed"},
		"claim 실패": {"claim", errors.New("connect"), 503, "rule_store_failed"},
	} {
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
			stubRules{func(_ context.Context, name string) error {
				if name == tt.at {
					return tt.err
				}
				return nil
			}, new([]metastore.Result)})
		for range maxResponding + 1 {
			if rec := callRules(handler, "POST", "/"+testID+"/run", ""); rec.Code != tt.status || !strings.Contains(rec.Body.String(), `"code":"`+tt.code+`"`) {
				t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
			}
		}
	}
}

// 아래부터는 실제 두 DB에서 API 전체를 확인한다.

type rulesEnv struct {
	http.Handler
	events *eventstore.Store
	rules  *metastore.Store
	conn   driver.Conn
	pool   *pgxpool.Pool
	logs   *bytes.Buffer
	ctx    context.Context
}

func openRulesAPI(t *testing.T) rulesEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	env := rulesEnv{conn: clickhousetest.Open(t), pool: postgrestest.Open(t), logs: &bytes.Buffer{}, ctx: ctx}
	if _, err := chschema.Migrate(ctx, env.conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pgschema.Migrate(ctx, env.pool); err != nil {
		t.Fatal(err)
	}
	env.events, env.rules = eventstore.New(env.conn), metastore.New(env.pool)
	return env.with(env.events)
}

// with는 규칙 평가에 events를 쓰는 API를 만든다.
func (env rulesEnv) with(events EventSearcher) rulesEnv {
	env.Handler = newHandler(slog.New(slog.NewTextHandler(env.logs, nil)), nil, nil, env.events, events, env.rules)
	return env
}

// call은 응답을 읽고 상태 코드를 확인한다.
func call[T any](t *testing.T, env rulesEnv, method, path, body string, status int) (got T) {
	t.Helper()
	rec := callRules(env, method, path, body)
	if rec.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

func (env rulesEnv) create(t *testing.T, change fields) string {
	t.Helper()
	return call[ruleResponse](t, env, "POST", "", ruleBody(change), 201).ID
}

// ingest는 1분 전부터 1초 간격으로 로그인 실패를 넣는다. 항목마다 이벤트에 더할 필드다.
func (env rulesEnv) ingest(t *testing.T, events ...fields) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	var body bytes.Buffer
	for i, change := range events {
		ev := fields{"timestamp": at.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano), "source_type": "auth", "source": "sshd",
			"severity": 3, "category": "authentication", "action": "failure", "message": "failed password"}
		maps.Copy(ev, change)
		line, _ := json.Marshal(ev)
		body.Write(append(line, '\n'))
	}
	rec := do(env, newRequest("events/bulk", "application/x-ndjson", &body))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"rejected":0`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func (env rulesEnv) alerts(t *testing.T) []metastore.Alert {
	t.Helper()
	alerts, err := env.rules.ListAlerts(env.ctx, metastore.AlertFilter{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return alerts
}

// snapshot은 PostgreSQL의 모든 행이다.
func (env rulesEnv) snapshot(t *testing.T) (all string) {
	t.Helper()
	if err := env.pool.QueryRow(env.ctx, `SELECT concat(
		(SELECT string_agg(t::text, '|' ORDER BY id) FROM rules t), (SELECT string_agg(t::text, '|' ORDER BY id) FROM alerts t),
		(SELECT string_agg(t::text, '|' ORDER BY id) FROM rule_runs t))`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

func keys(res evaluationResponse) (keys []string) {
	for _, d := range res.Detections {
		keys = append(keys, fmt.Sprintf("%s %d", d.GroupKey, d.EventCount))
	}
	return keys
}

// 완료 조건 1~3: 임계치, Preview와 실행의 일치, 억제 구간의 Alert 하나
func TestRuleScenario(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"enabled": false}) // 비활성 규칙도 실행할 수 있다.
	attacker, scattered := fields{"src_ip": "10.0.0.8"}, []fields{}
	for i := range 5 {
		scattered = append(scattered, fields{"src_ip": fmt.Sprintf("10.0.1.%d", i)})
	}
	env.ingest(t, append(scattered, attacker, attacker, attacker, attacker)...)
	// 다른 tenant의 이벤트가 더해지면 5건이 넘는다.
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * REPLACE ('other' AS tenant_id) FROM events")

	for _, path := range []string{"/preview", "/run"} {
		if got := call[evaluationResponse](t, env, "POST", "/"+id+path, "", 200); got.Detections == nil || len(got.Detections) != 0 || got.To.Sub(got.From) != 5*time.Minute {
			t.Errorf("4건일 때 %s = %+v", path, got)
		}
	}
	if got := env.alerts(t); len(got) != 0 {
		t.Fatalf("4건일 때 Alert = %+v", got)
	}

	env.ingest(t, attacker)
	before := env.snapshot(t)
	preview := call[evaluationResponse](t, env, "POST", "/"+id+"/preview", "", 200)
	if after := env.snapshot(t); after != before {
		t.Errorf("Preview가 PostgreSQL을 바꿨다\n%s\n%s", before, after)
	}
	run := call[evaluationResponse](t, env, "POST", "/"+id+"/run", "", 200)
	if !slices.Equal(keys(preview), []string{"src_ip=10.0.0.8 5"}) || !reflect.DeepEqual(preview.Detections, run.Detections) || preview.Truncated {
		t.Errorf("preview = %+v\nrun = %+v", preview, run)
	}
	alerts := env.alerts(t)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v", alerts)
	}
	a, d := alerts[0], run.Detections[0]
	if a.RuleID != id || a.GroupKey != d.GroupKey || a.EventCount != 5 || !a.FirstSeen.Equal(d.FirstSeen) || !a.LastSeen.Equal(d.LastSeen) ||
		!slices.Equal(a.EvidenceEventIDs, d.EvidenceEventIDs) || len(a.EvidenceEventIDs) != 5 || a.Severity != 4 ||
		a.Title != "반복 로그인 실패: src_ip=10.0.0.8" || a.Summary != "d" {
		t.Errorf("alert = %+v\ndetection = %+v", a, d)
	}

	// 억제 구간에서는 같은 Alert를 갱신한다. 동시에 실행하면 겹친 요청은 409이고 Alert는 하나다.
	env.ingest(t, attacker)
	fresh := env.create(t, nil)
	for _, id := range []string{id, fresh} {
		var wg sync.WaitGroup
		codes := make([]int, maxSearching)
		for i := range codes {
			wg.Go(func() { codes[i] = callRules(env, "POST", "/"+id+"/run", "").Code })
		}
		wg.Wait()
		if !slices.Contains(codes, 200) || slices.ContainsFunc(codes, func(code int) bool { return code != 200 && code != 409 }) {
			t.Errorf("동시 실행 = %v", codes)
		}
	}
	got := env.alerts(t) // 최신순
	if len(got) != 2 || got[0].RuleID != fresh || got[0].EventCount != 6 || got[1].ID != a.ID || got[1].EventCount != 6 {
		t.Errorf("alerts = %+v", got)
	}

	rule := call[ruleResponse](t, env, "GET", "/"+id, "", 200)
	if run := rule.LastRun; run == nil || !run.Success || run.ErrorCode != "" || run.StartedAt.Location() != time.UTC || run.FinishedAt.Before(run.StartedAt) {
		t.Errorf("last_run = %+v", run)
	}
}

// OR, NOT, 괄호가 있는 규칙도 조건에 맞는 이벤트만 그룹마다 센다.
func TestRuleBooleanQuery(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"query": `category=authentication (action=failure OR "Access Denied") NOT (username=scanner OR host="")`})
	hit := func(ip string, change fields) fields {
		ev := fields{"src_ip": ip, "host": "web"}
		maps.Copy(ev, change)
		return ev
	}
	denied := fields{"action": "blocked", "message": "ACCESS denied"}
	env.ingest(t,
		hit("10.0.0.8", nil), hit("10.0.0.8", nil), hit("10.0.0.8", nil), hit("10.0.0.8", denied), hit("10.0.0.8", denied),
		// 아래는 조건 하나씩 때문에 4건에 그친다.
		hit("10.0.0.9", nil), hit("10.0.0.9", nil), hit("10.0.0.9", nil), hit("10.0.0.9", denied),
		hit("10.0.0.9", fields{"username": "scanner"}), hit("10.0.0.9", fields{"host": ""}),
		hit("10.0.0.9", fields{"action": "success"}), hit("10.0.0.9", fields{"category": "network"}))
	for _, path := range []string{"/preview", "/run", "/run"} {
		if got := call[evaluationResponse](t, env, "POST", "/"+id+path, "", 200); !slices.Equal(keys(got), []string{"src_ip=10.0.0.8 5"}) {
			t.Errorf("%s = %+v", path, got)
		}
	}
	if got := env.alerts(t); len(got) != 1 || got[0].GroupKey != "src_ip=10.0.0.8" || got[0].EventCount != 5 {
		t.Errorf("alerts = %+v", got)
	}
}

// 평가 구간은 시작을 포함하고 끝을 포함하지 않는다.
// 임계치 바로 아래와 위. Preview, 실행, Alert, 검색이 같은 수를 본다.
func TestRuleDistinctCount(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"query": "category=authentication", "group_by": "username", "distinct_field": "src_ip", "threshold": 3})
	kim := func(ip string) fields { return fields{"username": "kim", "src_ip": ip} }
	events := slices.Repeat([]fields{kim("10.0.0.1"), kim("::ffff:10.0.0.1"), kim("10.0.0.2")}, 3)
	env.ingest(t, append(events, fields{"username": "kim"}, fields{"username": "lee", "src_ip": "10.0.0.3"}, fields{"src_ip": "10.0.0.4"})...)
	// 한 이벤트가 두 번 저장돼도 값의 수는 같다.
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * FROM events WHERE src_ip = toIPv6('10.0.0.3')")
	for _, path := range []string{"/preview", "/run"} {
		if got := call[evaluationResponse](t, env, "POST", "/"+id+path, "", 200); len(got.Detections) != 0 {
			t.Errorf("이벤트 10건, IP 2개일 때 %s = %+v", path, got)
		}
	}

	env.ingest(t, kim("10.0.0.3"))
	preview := call[evaluationResponse](t, env, "POST", "/"+id+"/preview", "", 200)
	run := call[evaluationResponse](t, env, "POST", "/"+id+"/run", "", 200)
	if !slices.Equal(keys(preview), []string{`username="kim" 11`}) || preview.Detections[0].DistinctCount != 3 || !reflect.DeepEqual(preview.Detections, run.Detections) {
		t.Errorf("preview = %+v\nrun = %+v", preview, run)
	}
	alerts := env.alerts(t)
	if len(alerts) != 1 || alerts[0].EventCount != 11 || len(alerts[0].EvidenceEventIDs) != 11 || alerts[0].Summary != "서로 다른 src_ip 3개 (임계치 3개). d" {
		t.Fatalf("alerts = %+v", alerts)
	}
	now := time.Now()
	scope := fields{"from": now.Add(-time.Hour).Format(time.RFC3339), "to": now.Add(time.Hour).Format(time.RFC3339)}
	for query, want := range map[string][]map[string]any{
		"category=authentication " + alerts[0].GroupKey + " | stats dc(src_ip)": {{"dc": 3.0}},
		"| stats dc(src_ip) by username | sort dc desc | limit 1":               {{"key": "kim", "dc": 3.0}},
		"host=none | stats dc(src_ip)":                                          {{"dc": 0.0}},
		"host=none | stats dc(src_ip) by username":                              {},
	} {
		scope["query"] = query
		if got := mustSearch(t, env, scope); !reflect.DeepEqual(got.Items, want) || got.NextCursor != nil || strings.Contains(query, "kim") && got.Total != 11 {
			t.Errorf("%s = %+v", query, got)
		}
	}

	// distinct_field를 비우면 이벤트 수로 돌아간다. 응답에는 서로 다른 값의 수가 없다.
	call[any](t, env, "PUT", "/"+id, ruleBody(fields{"query": "category=authentication", "group_by": "username", "threshold": 11}), 200)
	rec := callRules(env, "POST", "/"+id+"/preview", "")
	if !strings.Contains(rec.Body.String(), `"event_count":11`) || strings.Contains(rec.Body.String(), "distinct_count") {
		t.Errorf("이벤트 수 = %s", rec.Body)
	}
}

func TestRuleWindow(t *testing.T) {
	env := openRulesAPI(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	rule := metastore.Rule{RuleSpec: metastore.RuleSpec{Name: "r", Query: "action=failure", WindowSeconds: 300, Threshold: 1, GroupBy: "host"}}
	for host, offset := range map[string]time.Duration{
		"before": -5*time.Minute - time.Millisecond, "first": -5 * time.Minute, "last": -time.Millisecond, "end": 0,
	} {
		env.ingest(t, fields{"host": host, "timestamp": at.Add(offset).Format(time.RFC3339Nano)})
	}
	res, err := detection.Evaluate(env.ctx, env.events, rule, at.Add(999*time.Microsecond))
	if got := keys(newEvaluationResponse(res)); err != nil || !slices.Equal(got, []string{`host="first" 1`, `host="last" 1`}) {
		t.Errorf("%v, %v", got, err)
	}
}

// 완료 조건 4: 저장할 수 없는 값과 값 없음이 섞여도 모든 그룹의 Alert가 만들어진다.
func TestRuleGroupValues(t *testing.T) {
	env := openRulesAPI(t)
	long := strings.Repeat("가", 5000)
	var events []fields
	for _, value := range []any{"kim", "a\x00b", "a\x00c", long + "1", long + "2", `q"\`, "", 404, true, nil} {
		attributes := fields{"v": value}
		if value == nil {
			attributes = fields{}
		}
		username, _ := value.(string)
		if len(username) > 1024 {
			username = username[:1023] // 필드에서 가장 긴 값
		}
		events = append(events, slices.Repeat([]fields{{"attributes": attributes, "username": username, "severity": 5}}, 2)...)
	}
	env.ingest(t, events...)
	for groupBy, want := range map[string]struct {
		groups   int
		contains []string
	}{
		"attributes.v": {8, []string{`attributes.v="kim" 2`, `attributes.v="q\"\\" 2`, `attributes.v="404" 2`, `attributes.v="true" 2`}},
		"username":     {5, []string{`username="kim" 2`, `username="q\"\\" 2`}}, // 긴 두 값은 앞부분이 같다.
		"severity":     {1, []string{"severity=5 20"}},
		"src_ip":       {0, nil},
		"":             {1, []string{" 20"}},
	} {
		id := env.create(t, fields{"group_by": groupBy, "threshold": 2})
		got := keys(call[evaluationResponse](t, env, "POST", "/"+id+"/run", "", 200))
		alerts, err := env.rules.ListAlerts(env.ctx, metastore.AlertFilter{RuleID: id, Limit: 100})
		if err != nil || len(got) != want.groups || len(alerts) != want.groups {
			t.Errorf("%s: %d개 그룹, Alert %d개, %v: %.300q", groupBy, len(got), len(alerts), err, got)
		}
		for _, key := range want.contains {
			if !slices.Contains(got, key) {
				t.Errorf("%s: %s가 없다: %.300q", groupBy, key, got)
			}
		}
		// key를 그대로 검색하면 같은 이벤트를 찾는다. 해시로 바꾼 key는 검색식이 아니다.
		for _, a := range alerts {
			if a.GroupKey == "" || strings.Contains(a.GroupKey, "sha256:") {
				continue
			}
			now := time.Now()
			found := mustSearch(t, env, fields{"query": a.GroupKey, "from": now.Add(-time.Hour).Format(time.RFC3339), "to": now.Format(time.RFC3339)})
			if found.Total != int(a.EventCount) {
				t.Errorf("%.80q를 검색하면 %d건, Alert는 %d건", a.GroupKey, found.Total, a.EventCount)
			}
		}
	}
	if logs := env.logs.String(); strings.Contains(logs, "kim") || strings.Contains(logs, "category=") || strings.Contains(logs, "SELECT") {
		t.Errorf("로그 = %s", logs)
	}
}

// 그룹이 너무 많으면 건수가 많은 1,000개만 다루고 알린다. 근거는 최근 100개다.
func TestRuleTooManyGroups(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"group_by": "host", "threshold": 1})
	clickhousetest.Exec(t, env.ctx, env.conn, `INSERT INTO events (id, tenant_id, timestamp, category, action, host)
		SELECT generateUUIDv4(), 'default', now64(3) - INTERVAL 1 MINUTE + toIntervalMillisecond(number), 'authentication', 'failure',
			if(number < 1000, 'h' || toString(number), 'top') FROM numbers(1150)`)
	for _, path := range []string{"/preview", "/run"} {
		got := call[evaluationResponse](t, env, "POST", "/"+id+path, "", 200)
		if !got.Truncated || len(got.Detections) != 1000 || keys(got)[0] != `host="top" 150` {
			t.Fatalf("%s: %v, %d개", path, got.Truncated, len(got.Detections))
		}
		var newest []string
		if err := env.conn.QueryRow(env.ctx, `SELECT groupArray(toString(id)) FROM (SELECT id FROM events WHERE host = 'top'
			ORDER BY timestamp DESC LIMIT 100)`).Scan(&newest); err != nil || !slices.Equal(got.Detections[0].EvidenceEventIDs, newest) {
			t.Errorf("%s: 근거가 최근 100개가 아니다, %v", path, err)
		}
	}
	if n := len(env.alerts(t)); n != 1000 || !strings.Contains(env.logs.String(), "too many groups") {
		t.Errorf("Alert %d개, 로그 %s", n, env.logs)
	}
}

// 완료 조건 5
func TestRuleCRUDDatabase(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, nil)
	created := call[ruleResponse](t, env, "GET", "/"+id, "", 200)
	if created.Name != "반복 로그인 실패" || !created.Enabled || created.GroupBy != "src_ip" || created.LastRun != nil || created.CreatedAt.Location() != time.UTC {
		t.Errorf("created = %+v", created)
	}
	updated := call[ruleResponse](t, env, "PUT", "/"+id, ruleBody(fields{"enabled": false, "threshold": 9, "description": nil}), 200)
	if updated.Enabled || updated.Threshold != 9 || updated.Description != "" || !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("updated = %+v", updated)
	}
	list := call[struct{ Items []ruleResponse }](t, env, "GET", "", "", 200).Items
	if len(list) != 5 || !reflect.DeepEqual(list[4], updated) {
		t.Errorf("list = %+v", list)
	}
	call[any](t, env, "PUT", "/"+id, ruleBody(fields{"threshold": 0}), 400)
	call[any](t, env, "DELETE", "/"+id, "", 204)
	for _, c := range ruleCalls[2:] {
		path := strings.Replace(c.path, testID, id, 1)
		if got := call[errorBody](t, env, c.method, path, c.body, 404); got.Code != "rule_not_found" {
			t.Errorf("%s %s = %+v", c.method, path, got)
		}
	}
}

// hookEvents는 평가 쿼리 대신 hook을 실행한 뒤 원래 결과를 돌려준다.
type hookEvents struct {
	*eventstore.Store
	hook func(context.Context) error
}

func (h hookEvents) MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]eventstore.MatchedGroup, error) {
	if err := h.hook(ctx); err != nil {
		return nil, err
	}
	return h.Store.MatchGroups(ctx, filter, by, distinct, scope, threshold, limit)
}

// 실행하는 동안 규칙이 바뀌거나 지워지면 결과를 버리고, 이미 실행 중이면 409다.
func TestRuleChangedWhileRunning(t *testing.T) {
	env := openRulesAPI(t)
	env.ingest(t, slices.Repeat([]fields{{"src_ip": "10.0.0.8"}}, 5)...)
	for _, change := range []struct{ method, body string }{{"PUT", ruleBody(nil)}, {"DELETE", ""}} {
		id := env.create(t, nil)
		running := env.with(hookEvents{env.events, func(context.Context) error {
			if got := call[errorBody](t, env, "POST", "/"+id+"/run", "", 409); got.Code != "rule_running" {
				t.Errorf("실행 중 실행 = %+v", got)
			}
			if rec := callRules(env, change.method, "/"+id, change.body); rec.Code >= 300 {
				t.Errorf("실행 중 %s = %d %s", change.method, rec.Code, rec.Body)
			}
			return nil
		}})
		if got := call[errorBody](t, running, "POST", "/"+id+"/run", "", 409); got.Code != "rule_changed" {
			t.Errorf("%s: %+v", change.method, got)
		}
		if got := env.alerts(t); len(got) != 0 {
			t.Errorf("%s: 버려야 할 Alert = %+v", change.method, got)
		}
		if change.method == "PUT" { // 바뀐 규칙은 바로 다시 실행할 수 있다.
			call[any](t, env, "POST", "/"+id+"/run", "", 200)
			if got := env.alerts(t); len(got) != 1 {
				t.Errorf("alerts = %+v", got)
			}
			if _, err := env.pool.Exec(env.ctx, "DELETE FROM alerts"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// 완료 조건 6: 평가가 실패해도 실패로 기록되고 규칙이 멈추지 않는다.
func TestRuleRunFailures(t *testing.T) {
	env := openRulesAPI(t)
	down, err := database.OpenClickHouse("clickhouse://127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	started := make(chan struct{}, 1)
	wait := hookEvents{env.events, func(ctx context.Context) error { started <- struct{}{}; <-ctx.Done(); return ctx.Err() }}
	for _, tt := range []struct {
		name   string
		events EventSearcher
		cancel bool
		status int
		code   string // 응답
		run    string // 실행 이력
	}{
		{"DB 중단", eventstore.New(down), false, 503, "evaluation_failed", "connect"},
		{"시간 초과", wait, false, 503, "evaluation_timeout", "timeout"},
		{"요청 취소", wait, true, statusClientClosed, "", "canceled"},
	} {
		id := env.create(t, fields{"query": "host=secret-value"})
		ctx, cancel := context.WithCancel(t.Context())
		if tt.cancel {
			go func() { <-started; cancel() }()
		}
		rec := do(env.with(tt.events), newRequest("rules/"+id+"/run", "", nil).WithContext(ctx))
		cancel()
		select { // 다음 경우에 남기지 않는다.
		case <-started:
		default:
		}
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.code) || strings.Contains(rec.Body.String(), "127.0.0.1") {
			t.Errorf("%s: %d %s", tt.name, rec.Code, rec.Body)
		}
		if run := call[ruleResponse](t, env, "GET", "/"+id, "", 200).LastRun; run == nil || run.Success || run.ErrorCode != tt.run {
			t.Errorf("%s: last_run = %+v", tt.name, run)
		}
		call[any](t, env, "POST", "/"+id+"/run", "", 200) // lease가 남아 있으면 409다.
	}
	if logs := env.logs.String(); strings.Contains(logs, "secret") || strings.Contains(logs, "127.0.0.1") || !strings.Contains(logs, "rule evaluation failed") {
		t.Errorf("로그 = %s", logs)
	}
}

// 결과를 기록하는 데 제한 시간을 다 써도 실패를 기록해 lease를 푼다.
func TestRuleRecordTimeout(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, nil)
	env.ingest(t, slices.Repeat([]fields{{"src_ip": "10.0.0.8"}}, 5)...)
	tx, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(env.ctx)
	if _, err := tx.Exec(env.ctx, "LOCK TABLE alerts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	if got := call[errorBody](t, env, "POST", "/"+id+"/run", "", 503); got.Code != "rule_store_failed" {
		t.Errorf("%+v", got)
	}
	if run := call[ruleResponse](t, env, "GET", "/"+id, "", 200).LastRun; run == nil || run.ErrorCode != "record_failed" {
		t.Errorf("last_run = %+v", run)
	}
	if err := tx.Rollback(env.ctx); err != nil {
		t.Fatal(err)
	}
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	if got := env.alerts(t); len(got) != 1 {
		t.Errorf("alerts = %+v", got)
	}
}

// cancelingRules는 규칙을 맡기 직전에 요청을 취소한다.
type cancelingRules struct {
	*metastore.Store
	cancel context.CancelFunc
}

func (s cancelingRules) ClaimRuleByID(ctx context.Context, by metastore.Actor, id string, lease time.Duration) (metastore.Claim, error) {
	s.cancel()
	return s.Store.ClaimRuleByID(ctx, by, id, lease)
}

// 규칙을 맡는 중에 요청이 취소돼도 끝까지 맡아 취소로 기록한다. 중간에 멈추면 lease만 남을 수 있다.
func TestRuleCanceledWhileClaiming(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, env.events, cancelingRules{env.rules, cancel})
	if rec := do(handler, newRequest("rules/"+id+"/run", "", nil).WithContext(ctx)); rec.Code != statusClientClosed {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if run := call[ruleResponse](t, env, "GET", "/"+id, "", 200).LastRun; run == nil || run.ErrorCode != "canceled" {
		t.Errorf("last_run = %+v", run)
	}
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
}

func TestRulePostgresDown(t *testing.T) {
	pool, err := database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, insertFunc(saveAll), searchFunc(func(context.Context) error { return nil }), metastore.New(pool))
	for _, c := range ruleCalls {
		rec := callRules(handler, c.method, c.path, c.body)
		if body := rec.Body.String(); rec.Code != 503 || !strings.Contains(body, `"code":"rule_store_failed"`) || strings.Contains(body, "secret") || strings.Contains(body, "127.0.0.1") {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, body)
		}
	}
	if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 {
		t.Errorf("검색 = %d", rec.Code)
	}
	if rec := do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON("")))); rec.Code != 200 {
		t.Errorf("수집 = %d", rec.Code)
	}
	if got := logs.String(); strings.Contains(got, "secret") || strings.Contains(got, "127.0.0.1") || strings.Contains(got, "SELECT") {
		t.Errorf("로그 = %s", got)
	}
}

// 기본 규칙은 검증을 통과하고, 고치거나 지운 뒤 migration을 다시 실행해도 되살아나지 않는다.
func TestDefaultRules(t *testing.T) {
	env := openRulesAPI(t)
	rules, err := env.rules.ListRules(env.ctx)
	if err != nil || len(rules) != 4 {
		t.Fatalf("%d개, %v", len(rules), err)
	}
	for i, rule := range rules {
		if problems := detection.Validate(rule.RuleSpec); len(problems) > 0 || rule.Enabled == (i == 1) {
			t.Errorf("%s: enabled %v, %+v", rule.Name, rule.Enabled, problems)
		}
		call[evaluationResponse](t, env, "POST", "/"+rule.ID+"/preview", "", 200)
	}
	if got := []string{rules[0].GroupBy, rules[1].GroupBy, rules[2].GroupBy, rules[3].GroupBy}; !slices.Equal(got, []string{"src_ip", "username", "", "host"}) {
		t.Errorf("순서 = %v", got)
	}
	if rules[1].DistinctField != "src_ip" || rules[1].Threshold != 3 || strings.Contains(rules[1].Description, "없") || rules[1].UpdatedAt.Before(rules[1].CreatedAt) {
		t.Errorf("서로 다른 IP를 세는 규칙 = %+v", rules[1])
	}
	call[any](t, env, "DELETE", "/"+rules[0].ID, "", 204)
	call[any](t, env, "PUT", "/"+rules[2].ID, ruleBody(nil), 200)
	before := env.snapshot(t)
	if applied, err := pgschema.Migrate(env.ctx, env.pool); err != nil || applied != nil || env.snapshot(t) != before {
		t.Errorf("다시 실행하면 %v, %v", applied, err)
	}
}
