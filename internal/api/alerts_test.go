package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
	"minisiem/internal/search"
)

func callAlerts(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := newRequest("alerts"+path, "application/json", strings.NewReader(body))
	req.Method = method
	return do(handler, req)
}

// alertJSON은 응답을 읽고 상태 코드를 확인한다.
func alertJSON[T any](t *testing.T, handler http.Handler, method, path, body string, status int) (got T) {
	t.Helper()
	rec := callAlerts(handler, method, path, body)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != status || err != nil {
		t.Fatalf("%s %s = %d %.500s, want %d", method, path, rec.Code, rec.Body, status)
	}
	return got
}

type alertPage struct {
	Items      []alertResponse
	NextCursor *string `json:"next_cursor"`
}

func okRules() stubRules {
	return stubRules{func(context.Context, string) error { return nil }, new([]metastore.Result)}
}

func TestAlertRequests(t *testing.T) {
	handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }), okRules())
	filter := func(field string) string {
		return `"code":"invalid_filter","message":"목록 조건이 올바르지 않습니다.","details":{"errors":[{"field":"` + field
	}
	status, assignee, notes := `/`+testID+`/status`, `/`+testID+`/assignee`, `/`+testID+`/notes`
	for _, tt := range []struct {
		name, method, path, body string
		status                   int
		want                     string
	}{
		{"목록", "GET", "", "", 200, `{"items":[],"next_cursor":null}`},
		{"모든 조건", "GET", "?status=open&severity=5&rule_id=" + strings.ToUpper(testID) + "&from=" + testFrom + "&to=2026-12-24T09:00:00%2B09:00&page_size=200", "", 200, `"items":[]`},
		{"한쪽 시각만", "GET", "?to=0001-01-01T00:00:00Z", "", 200, `"items":[]`},
		{"모르는 상태", "GET", "?status=secret-value", "", 400, filter("status")},
		{"빈 상태", "GET", "?status=", "", 400, filter("status")},
		{"심각도 0", "GET", "?severity=0", "", 400, filter("severity")},
		{"심각도 6", "GET", "?severity=6", "", 400, filter("severity")},
		{"심각도 문자", "GET", "?severity=secret-value", "", 400, filter("severity")},
		{"규칙", "GET", "?rule_id=secret-value", "", 400, filter("rule_id")},
		{"시각", "GET", "?from=secret-value", "", 400, filter("from")},
		{"빈 구간", "GET", "?from=" + testFrom + "&to=" + testFrom, "", 400, filter("to")},
		{"1마이크로초 미만", "GET", "?from=2026-12-23T00:00:00.0000001Z&to=2026-12-23T00:00:00.0000009Z", "", 400, filter("to")},
		{"페이지 0", "GET", "?page_size=0", "", 400, filter("page_size")},
		{"페이지 초과", "GET", "?page_size=201", "", 400, filter("page_size")},
		{"되풀이", "GET", "?status=open&status=closed", "", 400, filter("status")},
		{"모르는 이름", "GET", "?secret-value=1", "", 400, `"errors":[{"message":"allowed parameters are`},
		{"잘못된 인코딩", "GET", "?status=open;secret-value", "", 400, `"errors":[{"message":"query string is malformed"}]`},
		{"여러 오류", "GET", "?to=x&severity=x", "", 400, filter(`severity","message":"must be between 1 and 5"},{"field":"to`)},
		{"빈 커서", "GET", "?cursor=", "", 400, `"code":"invalid_cursor"`},
		{"커서", "GET", "?cursor=secret-value", "", 400, `"code":"invalid_cursor"`},

		{"상세", "GET", "/" + strings.ToUpper(testID), "", 200, `"evidence":{"events":[],"missing_event_ids":["` + testID + `"],"error":null}`},
		{"상세의 id", "GET", "/secret-value", "", 400, `"code":"invalid_id"`},

		{"상태 변경", "PATCH", status, `{"status":"closed"}`, 200, `"id":"` + testID},
		{"모르는 상태로", "PATCH", status, `{"status":"secret-value"}`, 400, `"code":"invalid_status","message":"상태가 올바르지 않습니다.","details":{"errors":[{"field":"status"`},
		{"상태 없음", "PATCH", status, `{}`, 400, `"code":"invalid_status"`},
		{"상태의 타입", "PATCH", status, `{"status":1}`, 400, `"code":"invalid_status"`},
		{"되풀이한 상태의 타입", "PATCH", status, `{"status":"closed","status":1}`, 400, `"code":"invalid_status"`},
		{"타입 오류와 모르는 필드", "PATCH", status, `{"status":1,"status":"closed","x":2}`, 400, `"code":"invalid_status"`},
		{"타입 오류와 뒤의 내용", "PATCH", status, `{"status":1,"status":"closed"} trailing`, 400, `"code":"invalid_status"`},
		{"모르는 필드", "PATCH", status, `{"status":"closed","secret-value":1}`, 400, `"code":"invalid_request"`},
		{"배열", "PATCH", status, `[]`, 400, `"code":"invalid_request"`},
		{"빈 본문", "PATCH", status, ``, 400, `"code":"invalid_request"`},
		{"본문 초과", "PATCH", status, strings.Repeat(" ", maxJSONBody+1), 413, `"code":"body_too_large"`},
		{"변경할 id", "PATCH", "/secret-value/status", `{"status":"closed"}`, 400, `"code":"invalid_id"`},

		{"담당자", "PATCH", assignee, `{"assignee":"a"}`, 200, `"id":"` + testID},
		{"담당자 없음", "PATCH", assignee, `{}`, 400, `"code":"invalid_request"`},
		{"담당자 null", "PATCH", assignee, `{"assignee":null}`, 400, `"code":"invalid_request"`},
		{"담당자의 타입", "PATCH", assignee, `{"assignee":1}`, 400, `"code":"invalid_request"`},
		{"담당자의 모르는 필드", "PATCH", assignee, `{"assignee":"a","secret-value":1}`, 400, `"code":"invalid_request"`},
		{"담당자의 UTF-8", "PATCH", assignee, "{\"assignee\":\"\xff\"}", 400, `"code":"invalid_request"`},
		{"담당자의 본문 초과", "PATCH", assignee, strings.Repeat(" ", maxJSONBody+1), 413, `"code":"body_too_large"`},
		{"담당자의 id", "PATCH", "/secret-value/assignee", `{"assignee":"a"}`, 400, `"code":"invalid_id"`},
		{"메모", "POST", notes, `{"body":"a\nb"}`, 201, `{"body":"a\nb","created_at":`},
		{"메모의 타입", "POST", notes, `{"body":["secret-value"]}`, 400, `"code":"invalid_request"`},
		{"메모의 모르는 필드", "POST", notes, `{"body":"a","secret-value":1}`, 400, `"code":"invalid_request"`},
		{"메모의 UTF-8", "POST", notes, "{\"body\":\"\xff\"}", 400, `"code":"invalid_request"`},
		{"메모의 본문 초과", "POST", notes, strings.Repeat(" ", maxJSONBody+1), 413, `"code":"body_too_large"`},
		{"메모의 id", "POST", "/secret-value/notes", `{"body":"a"}`, 400, `"code":"invalid_id"`},
	} {
		rec := callAlerts(handler, tt.method, tt.path, tt.body)
		body := rec.Body.String()
		if rec.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, "secret-value") {
			t.Errorf("%s: %d %s, want %d %s", tt.name, rec.Code, body, tt.status, tt.want)
		}
		if rec.Code == 200 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: 캐시할 수 있다", tt.name)
		}
	}
	for path, allow := range map[string]string{"": "GET, HEAD", "/" + testID: "GET, HEAD", status: "PATCH", assignee: "PATCH", notes: "POST"} {
		if rec := callAlerts(handler, "PUT", path, ""); rec.Code != 405 || rec.Header().Get("Allow") != allow || !strings.Contains(rec.Body.String(), "method_not_allowed") {
			t.Errorf("PUT %s = %d, Allow %q", path, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, c := range alertCalls(testID)[2:] {
		req := newRequest("alerts"+c.path, "text/plain", strings.NewReader(c.body))
		req.Method = c.method
		if rec := do(handler, req); rec.Code != 415 {
			t.Errorf("%s: text/plain = %d", c.path, rec.Code)
		}
	}
}

func TestAlertCursor(t *testing.T) {
	handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, nil, okRules())
	parse := func(query string) metastore.AlertFilter {
		filter, _, problems := parseAlertFilter(query)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return filter
	}
	const query = "status=open&from=2026-12-23T00:00:00.000001Z"
	key := alertCursorKey(parse(query))
	at := time.Date(2026, 12, 23, 1, 2, 3, 456789000, time.UTC)
	good := encodeAlertCursor(metastore.Alert{CreatedAt: at, ID: testID}, key)
	if got, ok := decodeAlertCursor(good, key); !ok || got != (metastore.AlertCursor{CreatedAt: at, ID: testID}) {
		t.Errorf("decodeAlertCursor = %+v, %v", got, ok)
	}
	tampered := func(i int) string {
		data, _ := base64.RawURLEncoding.DecodeString(good)
		data[i] ^= 0x7f
		return base64.RawURLEncoding.EncodeToString(data)
	}
	for name, tt := range map[string]struct {
		query, cursor string
		status        int
	}{
		"정상":            {query, good, 200},
		"페이지 크기는 바꿔도 됨": {query + "&page_size=1", good, 200},
		"같은 시각의 다른 표기":  {"status=open&from=2026-12-23T09:00:00.0000019%2B09:00", good, 200},
		"다른 상태":         {strings.Replace(query, "open", "closed", 1), good, 400},
		"상태 없음":         {query[len("status=open&"):], good, 400},
		"1마이크로초 다른 시각":  {strings.Replace(query, "01Z", "02Z", 1), good, 400},
		"from 대신 to":    {strings.Replace(query, "from", "to", 1), good, 400},
		"심각도 추가":        {query + "&severity=1", good, 400},
		"규칙 추가":         {query + "&rule_id=" + testID, good, 400},
		"끝 추가":          {query + "&to=2026-12-24T00:00:00Z", good, 400},
		"버전":            {query, tampered(0), 400},
		"저장할 수 없는 시각":   {query, tampered(9), 400},
		"잘림":            {query, good[:len(good)-4], 400},
		"검색의 커서":        {query, encodeCursor(search.Position{Time: at, ID: testID, Skip: 1}, key), 400},
	} {
		if rec := callAlerts(handler, "GET", "?"+tt.query+"&cursor="+tt.cursor, ""); rec.Code != tt.status || tt.status == 400 && !strings.Contains(rec.Body.String(), "invalid_cursor") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// 근거의 구간은 규칙의 window 상한과 같아야 한다. 상한이 늘면 근거를 놓친다.
func TestEvidenceSpan(t *testing.T) {
	seconds := int32(evidenceSpan / time.Second)
	spec := metastore.RuleSpec{Name: "r", Query: "host=a", WindowSeconds: seconds, Threshold: 1, Severity: 1, CooldownSeconds: seconds + 1, ScheduleSeconds: 15}
	if problems := detection.Validate(spec); len(problems) != 0 {
		t.Error(problems)
	}
	spec.WindowSeconds++
	if problems := detection.Validate(spec); len(problems) != 1 || problems[0].Field != "window_seconds" {
		t.Error(problems)
	}
}

// PostgreSQL이 멈춰 있어도 정한 시간에 끝나고, 그동안 검색 자리를 차지하지 않는다.
func TestAlertStoreHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
			stubRules{func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }, nil})
		var wg sync.WaitGroup
		for range maxResponding {
			for _, call := range alertCalls(testID) {
				wg.Go(func() {
					start := time.Now()
					rec := callAlerts(handler, call.method, call.path, call.body)
					if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"alert_store_failed"`) || time.Since(start) != ruleStoreTimeout {
						t.Errorf("%s %s: %d %s (%s)", call.method, call.path, rec.Code, rec.Body, time.Since(start))
					}
				})
			}
		}
		synctest.Wait()
		start := time.Now()
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 || time.Since(start) != 0 {
			t.Errorf("검색 = %d %s (%s)", rec.Code, rec.Body, time.Since(start))
		}
		wg.Wait()
	})
}

func alertCalls(id string) []struct{ method, path, body string } {
	return []struct{ method, path, body string }{
		{"GET", "", ""}, {"GET", "/" + id, ""}, {"PATCH", "/" + id + "/status", `{"status":"closed"}`},
		{"PATCH", "/" + id + "/assignee", `{"assignee":"secret-name"}`}, {"POST", "/" + id + "/notes", `{"body":"secret-note"}`},
	}
}

// 근거 조회는 검색과 같은 상한에 들어가고, 자리가 없거나 저장소가 기한을 무시해도 Alert는 200이다.
func TestAlertEvidenceLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, searchFunc(func(context.Context) error { <-release; return nil }), okRules())
		read := func(code string) time.Duration {
			start := time.Now()
			rec := callAlerts(handler, "GET", "/"+testID, "")
			if want := `"evidence":{"events":null,"missing_event_ids":null,"error":{"code":"` + code + `"`; rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%d %s, want %s", rec.Code, rec.Body, want)
			}
			return time.Since(start)
		}
		var wg sync.WaitGroup
		for range maxSearching {
			wg.Go(func() {
				if elapsed := read("evidence_timeout"); elapsed >= responseLimit {
					t.Errorf("%s 걸렸다", elapsed)
				}
			})
		}
		synctest.Wait()
		if elapsed := read("too_many_requests"); elapsed != slotWait {
			t.Errorf("자리를 %s 기다렸다", elapsed)
		}
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 429 {
			t.Errorf("근거 조회가 자리를 다 썼을 때 검색 = %d", rec.Code)
		}
		wg.Wait()
		// 응답은 끝났지만 쿼리는 아직 돌고 있다.
		read("too_many_requests")
		close(release)
		synctest.Wait()

		// 천천히 읽는 클라이언트의 근거도 응답 자리를 차지한다.
		slow, done := make(chan struct{}), make(chan struct{})
		for range maxResponding {
			go func() {
				handler.ServeHTTP(slowWriter{httptest.NewRecorder(), slow}, httptest.NewRequest("GET", "/api/v1/alerts/"+testID, nil))
				done <- struct{}{}
			}()
			synctest.Wait()
		}
		if elapsed := read("too_many_requests"); elapsed != 0 {
			t.Errorf("응답 자리를 %s 기다렸다", elapsed)
		}
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 429 {
			t.Errorf("응답 자리가 없을 때 검색 = %d", rec.Code)
		}
		if rec := callAlerts(handler, "GET", "", ""); rec.Code != 200 {
			t.Errorf("응답 자리가 없을 때 목록 = %d", rec.Code)
		}
		close(slow)
		for range maxResponding {
			<-done
		}
		if rec := callAlerts(handler, "GET", "/"+testID, ""); !strings.Contains(rec.Body.String(), `"error":null`) {
			t.Errorf("자리가 난 뒤 %s", rec.Body)
		}
		// 자리가 없어 읽지 않은 것은 장애로 남기지 않는다.
		if got := logs.String(); strings.Count(got, "alert evidence failed") != maxSearching || strings.Contains(got, "too_many_requests") {
			t.Errorf("로그 = %s", got)
		}
	})
}

// PostgreSQL이 쓴 시간은 근거 조회의 제한 시간에서 빠져, 둘 다 느려도 쓰기 제한 안에 응답한다.
func TestAlertTimeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { <-release; return nil }),
			stubRules{func(context.Context, string) error { time.Sleep(ruleStoreTimeout - time.Millisecond); return nil }, nil})
		start := time.Now()
		rec := callAlerts(handler, "GET", "/"+testID, "")
		if elapsed := time.Since(start); rec.Code != 200 || !strings.Contains(rec.Body.String(), "evidence_timeout") || elapsed != requestTimeout+storeGrace {
			t.Errorf("%d %s (%s)", rec.Code, rec.Body, elapsed)
		}
		close(release)
	})
}

// evidenceFunc는 근거 조회의 결과를 정한다.
type evidenceFunc struct {
	searchFunc
	events func(context.Context) ([]event.Event, error)
}

func (f evidenceFunc) Events(ctx context.Context, _ []string, _ search.Scope) ([]event.Event, error) {
	return f.events(ctx)
}

func TestAlertEvidenceErrors(t *testing.T) {
	good := event.Event{ID: testID, Attributes: []byte("{}")}
	large, broken := good, good
	large.Message = strings.Repeat("\x01", 8<<20) // JSON에서 48MiB다.
	broken.Attributes = []byte(`{"a":secret-value`)
	for _, tt := range []struct {
		events []event.Event
		err    error
		code   string
		cause  string
	}{
		{nil, eventstore.ErrTimeout, "evidence_timeout", "timeout"},
		{nil, eventstore.ErrPoolTimeout, "evidence_timeout", "pool_timeout"},
		{nil, eventstore.ErrMemoryLimit, "evidence_memory_limit", "memory_limit"},
		{nil, eventstore.ErrResultTooLarge, "evidence_too_large", "result_too_large"},
		{nil, errors.New("connect"), "evidence_failed", "connect"},
		{[]event.Event{large}, nil, "evidence_too_large", "result_too_large"},
		{[]event.Event{broken}, nil, "evidence_failed", "evidence encoding failed"},
	} {
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, evidenceFunc{events: func(context.Context) ([]event.Event, error) {
			if tt.err != nil {
				return nil, fmt.Errorf("read events: %w", tt.err)
			}
			return tt.events, nil
		}}, okRules())
		for range maxResponding + 1 { // 실패해도 자리를 돌려준다.
			rec := callAlerts(handler, "GET", "/"+testID, "")
			want := `"evidence":{"events":null,"missing_event_ids":null,"error":{"code":"` + tt.code + `"`
			if body := rec.Body.String(); rec.Code != 200 || !strings.HasPrefix(body, `{"id":"`+testID) || !strings.Contains(body, want) || strings.Contains(body, "secret") {
				t.Errorf("%s: %d %.500s", tt.cause, rec.Code, body)
			}
		}
		if got := logs.String(); !strings.Contains(got, `msg="alert evidence failed" request_id=req-1`) || !strings.Contains(got, tt.cause) || strings.Contains(got, "secret") {
			t.Errorf("로그 = %s", got)
		}
	}

	// 클라이언트가 끊은 것은 장애로 남기지 않는다.
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, evidenceFunc{events: func(ctx context.Context) ([]event.Event, error) {
		cancel()
		return nil, ctx.Err()
	}}, okRules())
	if rec := do(handler, httptest.NewRequest("GET", "/api/v1/alerts/"+testID, nil).WithContext(ctx)); rec.Code != statusClientClosed || strings.Contains(logs.String(), "failed") {
		t.Errorf("%d, 로그 = %s", rec.Code, logs.String())
	}
}

// 아래부터는 실제 두 DB에서 API 전체를 확인한다.

func (env rulesEnv) detail(t *testing.T, id string) alertDetailResponse {
	t.Helper()
	return alertJSON[alertDetailResponse](t, env, "GET", "/"+id, "", 200)
}

func eventIDs(events []event.Event) []string {
	ids := []string{}
	for _, ev := range events {
		ids = append(ids, ev.ID)
	}
	return ids
}

// 완료 조건 1: 필터를 하나씩 또는 함께 걸고 어떤 크기로 나눠 읽어도 빠짐과 겹침이 없다.
func TestAlertList(t *testing.T) {
	env := openRulesAPI(t)
	base := time.Date(2026, 12, 23, 1, 2, 3, 456789000, time.UTC)
	rules := []string{"00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b"}
	// 시각은 1마이크로초씩 떨어진 4개뿐이고, 시각마다 상태, 심각도, 규칙의 모든 조합이 있다.
	if _, err := env.pool.Exec(env.ctx, `INSERT INTO alerts (rule_id, rule_name, severity, status, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT rule, 'r', severity, status, concat_ws('-', severity, status, at), 1, 't', '', $1::timestamptz, $1, 1, '{}', $1 + at * interval '1 microsecond', $1
		FROM unnest($2::uuid[]) rule, generate_series(1, 2) severity, unnest(ARRAY['open', 'investigating', 'closed']) status, generate_series(0, 3) at`,
		base, rules); err != nil {
		t.Fatal(err)
	}
	all := env.alerts(t)
	if len(all) != 48 {
		t.Fatalf("%d개", len(all))
	}
	at := func(micros int) *time.Time { return new(base.Add(time.Duration(micros) * time.Microsecond)) }
	filters := 0
	for _, status := range []string{"", "open", "closed"} {
		for _, severity := range []int{0, 2, 5} {
			for _, rule := range []string{"", rules[1]} {
				for _, bounds := range [][2]*time.Time{{}, {at(1), nil}, {nil, at(3)}, {at(1), at(2)}} {
					filters++
					query := url.Values{}
					if status != "" {
						query.Set("status", status)
					}
					if severity != 0 {
						query.Set("severity", fmt.Sprint(severity))
					}
					if rule != "" {
						query.Set("rule_id", rule)
					}
					for i, name := range []string{"from", "to"} {
						if bounds[i] != nil {
							query.Set(name, bounds[i].Format(time.RFC3339Nano))
						}
					}
					want := []string{}
					for _, a := range all {
						if (status == "" || a.Status == status) && (severity == 0 || int(a.Severity) == severity) && (rule == "" || a.RuleID == rule) &&
							(bounds[0] == nil || !a.CreatedAt.Before(*bounds[0])) && (bounds[1] == nil || a.CreatedAt.Before(*bounds[1])) {
							want = append(want, a.ID)
						}
					}
					sizes := []int{max(len(want)/2, 1), max(len(want), 1)}
					if filters == 1 {
						sizes = append(sizes, 1, 5, 47, 200)
					}
					for _, size := range sizes {
						query.Set("page_size", fmt.Sprint(size))
						query.Del("cursor")
						got, pages := []string{}, 0
						for {
							page := alertJSON[alertPage](t, env, "GET", "?"+query.Encode(), "", 200)
							pages++
							for _, a := range page.Items {
								got = append(got, a.ID)
							}
							if page.NextCursor == nil || pages > len(want) {
								break
							}
							query.Set("cursor", *page.NextCursor)
						}
						if wantPages := max((len(want)+size-1)/size, 1); !slices.Equal(got, want) || pages != wantPages {
							t.Errorf("%s: %d개 %d페이지, want %d개 %d페이지", query.Encode(), len(got), pages, len(want), wantPages)
						}
					}
				}
			}
		}
	}
	page := alertJSON[alertPage](t, env, "GET", "?page_size=1", "", 200)
	if got := page.Items[0]; !got.CreatedAt.Equal(*at(3)) || got.CreatedAt.Location() != time.UTC || got.EvidenceEventIDs == nil {
		t.Errorf("%+v", got)
	}
}

// 완료 조건 2: 근거가 저장된 id와 같고, 지워진 근거와 조회 실패를 구분한다. 다른 tenant의 이벤트는 나오지 않는다.
func TestAlertEvidence(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, nil)
	env.ingest(t, slices.Repeat([]fields{{"src_ip": "10.0.0.8", "message": "secret-value", "attributes": fields{"n": 1}}}, 7)...)
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	stored := env.alerts(t)[0]

	got := env.detail(t, stored.ID)
	if !reflect.DeepEqual(got.alertResponse, newAlertResponse(stored)) || got.RuleID != id || got.EventCount != 7 {
		t.Errorf("alert = %+v\nstored = %+v", got.alertResponse, stored)
	}
	for _, at := range []time.Time{got.FirstSeen, got.LastSeen, got.CreatedAt, got.UpdatedAt} {
		if at.Location() != time.UTC {
			t.Errorf("UTC가 아니다: %s", at)
		}
	}
	events := got.Evidence.Events
	if len(events) != 7 || !slices.Equal(eventIDs(events), stored.EvidenceEventIDs) || got.Evidence.MissingEventIDs == nil || len(got.Evidence.MissingEventIDs) != 0 || got.Evidence.Error != nil {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
	if !events[0].Timestamp.Equal(stored.LastSeen) || !events[6].Timestamp.Equal(stored.FirstSeen) || events[0].Message != "secret-value" ||
		string(events[0].Attributes) != `{"n":1}` || events[0].Raw != nil || events[0].TenantID != event.DefaultTenant {
		t.Errorf("events = %+v", events)
	}

	// 두 번 저장된 이벤트는 먼저 수집된 것 하나만 나온다.
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * REPLACE (ingested_at + INTERVAL 1 HOUR AS ingested_at, 'again' AS message) FROM events")
	if again := env.detail(t, stored.ID); !reflect.DeepEqual(again.Evidence, got.Evidence) {
		t.Errorf("두 번 저장한 뒤 = %+v", again.Evidence)
	}

	// 가장 이른 것과 가운데 것을 지운다. 하나는 다른 tenant에 같은 id로 남아 있다.
	gone := []string{stored.EvidenceEventIDs[3], stored.EvidenceEventIDs[6]}
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * REPLACE ('other' AS tenant_id) FROM events WHERE id = '"+gone[0]+"'")
	clickhousetest.Exec(t, env.ctx, env.conn, "DELETE FROM events WHERE tenant_id = 'default' AND id IN ('"+strings.Join(gone, "','")+"')")
	partial := env.detail(t, stored.ID).Evidence
	left := slices.DeleteFunc(slices.Clone(stored.EvidenceEventIDs), func(id string) bool { return slices.Contains(gone, id) })
	if !slices.Equal(eventIDs(partial.Events), left) || !slices.Equal(partial.MissingEventIDs, gone) || partial.Error != nil {
		t.Errorf("일부가 없을 때 = %v, %v, %v", eventIDs(partial.Events), partial.MissingEventIDs, partial.Error)
	}

	down, err := database.OpenClickHouse("clickhouse://127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	failed := env.with(eventstore.New(down))
	body := callAlerts(failed, "GET", "/"+stored.ID, "").Body.String()
	if got := failed.detail(t, stored.ID); !reflect.DeepEqual(got.alertResponse, newAlertResponse(stored)) || got.Evidence.Error == nil ||
		got.Evidence.Error.Code != "evidence_failed" || got.Evidence.Events != nil || got.Evidence.MissingEventIDs != nil || strings.Contains(body, "127.0.0.1") {
		t.Errorf("ClickHouse 중단 = %s", body)
	}
	// ClickHouse가 없어도 메모를 쓰고 볼 수 있고, 목록과 상태 변경도 된다.
	alertJSON[metastore.AlertNote](t, failed, "POST", "/"+stored.ID+"/notes", `{"body":"secret-note"}`, 201)
	if got := failed.detail(t, stored.ID); len(got.Notes) != 1 || got.Notes[0].Body != "secret-note" || got.Evidence.Error == nil {
		t.Errorf("ClickHouse 중단에서 메모 = %+v", got.Notes)
	}
	alertJSON[alertPage](t, failed, "GET", "", "", 200)
	alertJSON[alertResponse](t, failed, "PATCH", "/"+stored.ID+"/status", `{"status":"investigating"}`, 200)

	clickhousetest.Exec(t, env.ctx, env.conn, "TRUNCATE TABLE events")
	if got := env.detail(t, stored.ID).Evidence; got.Events == nil || len(got.Events) != 0 || !slices.Equal(got.MissingEventIDs, stored.EvidenceEventIDs) || got.Error != nil {
		t.Errorf("모두 지워졌을 때 = %+v", got)
	}
	if logs := env.logs.String(); strings.Contains(logs, "secret") || strings.Contains(logs, "127.0.0.1") || strings.Contains(logs, "SELECT") || !strings.Contains(logs, "alert evidence failed") {
		t.Errorf("로그 = %s", logs)
	}
}

// 완료 조건 4: 갱신된 Alert의 first_seen보다 이른 근거도 찾는다. 하루 전까지가 가장 넓은 구간이다.
func TestAlertEvidenceAfterRuleChange(t *testing.T) {
	env := openRulesAPI(t)
	at := func(ago time.Duration) string { return time.Now().UTC().Add(-ago).Format(time.RFC3339Nano) }
	env.ingest(t, fields{"src_ip": "10.0.0.8", "host": "late", "timestamp": at(time.Minute)},
		fields{"src_ip": "10.0.0.8", "host": "early", "timestamp": at(24*time.Hour - 2*time.Minute)},
		fields{"src_ip": "10.0.0.8", "host": "early", "timestamp": at(time.Hour)})
	rule := fields{"query": "host=late", "threshold": 1, "window_seconds": 86400, "cooldown_seconds": 86400}
	id := env.create(t, rule)
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	first := env.alerts(t)[0]
	rule["query"] = "host=early"
	call[any](t, env, "PUT", "/"+id, ruleBody(rule), 200)
	call[any](t, env, "POST", "/"+id+"/run", "", 200)

	alerts := env.alerts(t)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v", alerts)
	}
	got := env.detail(t, first.ID)
	if events := got.Evidence.Events; len(events) != 2 || !slices.Equal(eventIDs(events), alerts[0].EvidenceEventIDs) || len(got.Evidence.MissingEventIDs) != 0 ||
		events[0].Host != "early" || !events[1].Timestamp.Before(first.FirstSeen.Add(-23*time.Hour)) || !got.FirstSeen.Equal(first.FirstSeen) || !got.LastSeen.Equal(first.LastSeen) {
		t.Errorf("%+v", got)
	}
}

// 이벤트마다 상한인 256KiB에 가깝고 두 번씩 저장된 근거 100개도 한도 안에서 읽는다.
func TestAlertLargeEvidence(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, nil)
	large := fields{"src_ip": "10.0.0.8", "attributes": fields{"long": strings.Repeat("a", 250<<10)}} // message보다 메모리를 더 쓴다.
	// 한 요청에 50개(약 12.5MB)를 넣으면 race와 느린 러너에서 저장이 요청 시간 제한을 넘는다. 근거의 한도인 100개를 나눠 넣는다.
	for range 10 {
		env.ingest(t, slices.Repeat([]fields{large}, 10)...)
	}
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * FROM events SETTINGS max_memory_usage = 536870912")
	alert := env.alerts(t)[0]
	rec := callAlerts(env, "GET", "/"+alert.ID, "")
	var got alertDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Evidence.Error != nil || len(got.Evidence.Events) != 100 || !slices.Equal(eventIDs(got.Evidence.Events), alert.EvidenceEventIDs) || rec.Body.Len() < 24<<20 {
		t.Errorf("%d건, %d바이트, %+v", len(got.Evidence.Events), rec.Body.Len(), got.Evidence.Error)
	}
	t.Logf("응답 %d MiB", rec.Body.Len()>>20)
}

// 완료 조건 3
func TestAlertStatus(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"threshold": 1})
	env.ingest(t, fields{"src_ip": "10.0.0.8"})
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	alert := env.alerts(t)[0]
	path := "/" + alert.ID + "/status"
	body := func(status string) string { return `{"status":"` + status + `"}` }
	allowed := map[[2]string]bool{
		{"open", "investigating"}: true, {"open", "closed"}: true, {"investigating", "closed"}: true, {"closed", "investigating"}: true,
	}
	reset := func(status string) {
		if _, err := env.pool.Exec(env.ctx, "UPDATE alerts SET status = $1", status); err != nil {
			t.Fatal(err)
		}
	}
	for _, from := range alertStatuses {
		for _, to := range alertStatuses {
			reset(from)
			if allowed[[2]string{from, to}] {
				got := alertJSON[alertResponse](t, env, "PATCH", path, body(to), 200)
				if got.Status != to || got.ID != alert.ID || !got.UpdatedAt.After(alert.UpdatedAt) || got.UpdatedAt.Location() != time.UTC {
					t.Errorf("%s -> %s = %+v", from, to, got)
				}
				if now := env.alerts(t)[0]; !reflect.DeepEqual(newAlertResponse(now), got) {
					t.Errorf("%s -> %s: 저장된 값 = %+v", from, to, now)
				}
				continue
			}
			before := env.snapshot(t)
			if got := alertJSON[errorBody](t, env, "PATCH", path, body(to), 409); got.Code != "invalid_transition" || env.snapshot(t) != before {
				t.Errorf("%s -> %s = %+v", from, to, got)
			}
		}
	}
	for _, from := range alertStatuses[:2] {
		reset(from)
		codes := make([]int, 6)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() { codes[i] = callAlerts(env, "PATCH", path, body("closed")).Code })
		}
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{200, 409, 409, 409, 409, 409}) {
			t.Errorf("%s에서 동시 변경 = %v", from, codes)
		}
	}
	for _, c := range alertCalls(testID)[1:] {
		if got := alertJSON[errorBody](t, env, c.method, c.path, c.body, 404); got.Code != "alert_not_found" {
			t.Errorf("%s %s = %+v", c.method, c.path, got)
		}
	}
}

func TestAlertPostgresDown(t *testing.T) {
	pool, err := database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, searchFunc(func(context.Context) error { return nil }), metastore.New(pool))
	for _, c := range alertCalls(testID) {
		rec := callAlerts(handler, c.method, c.path, c.body)
		if body := rec.Body.String(); rec.Code != 503 || !strings.Contains(body, `"code":"alert_store_failed"`) || strings.Contains(body, "secret") || strings.Contains(body, "127.0.0.1") {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, body)
		}
	}
	if got := logs.String(); strings.Contains(got, "secret") || strings.Contains(got, "127.0.0.1") || strings.Contains(got, "SELECT") || strings.Count(got, "alert request failed") != 5 {
		t.Errorf("로그 = %s", got)
	}
}

// 담당자와 메모를 실제 DB에서 쓰고 읽는다. 저장된 값 하나 때문에 상세나 목록을 읽지 못하는 일이 없어야 한다.
func TestAlertNotesAPI(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"threshold": 1})
	env.ingest(t, fields{"src_ip": "10.0.0.8"})
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	path := "/" + env.alerts(t)[0].ID
	encode := func(field, value string) string {
		data, _ := json.Marshal(fields{field: value})
		return string(data)
	}
	if rec := callAlerts(env, "GET", path, ""); !strings.Contains(rec.Body.String(), `"assignee":"",`) || !strings.Contains(rec.Body.String(), `"notes":[],`) {
		t.Errorf("처음 = %s", rec.Body)
	}

	// JSON에서 가장 길어지는 제어 문자, HTML, 짝이 없는 surrogate, 줄바꿈
	odd := []string{strings.Repeat("\x01", 200), "secret <img src=x onerror=alert(1)>", "\u202e\u2028\ufffd\ufeff", "a\r\nb\tc", "\u007f\u0085"}
	for _, name := range append(slices.Clone(odd), "  김하나\n") {
		got := alertJSON[alertResponse](t, env, "PATCH", path+"/assignee", encode("assignee", name), 200)
		page := alertJSON[alertPage](t, env, "GET", "", "", 200)
		if got.Assignee != strings.TrimSpace(name) || got.Status != "open" || !reflect.DeepEqual(page.Items, []alertResponse{got}) {
			t.Errorf("담당자 %.20q = %+v", name, got)
		}
	}
	odd[0] = strings.Repeat("\x01", 4096)
	want := []string{}
	for _, body := range append(odd, " 앞뒤 공백 \n") {
		note := alertJSON[metastore.AlertNote](t, env, "POST", path+"/notes", encode("body", body), 201)
		want = append(want, body)
		got := env.detail(t, path[1:])
		last := len(got.Notes) - 1
		if note.Body != body || last != len(want)-1 || !reflect.DeepEqual(got.Notes[last], note) || note.CreatedAt.Location() != time.UTC || time.Since(note.CreatedAt).Abs() > time.Hour {
			t.Errorf("메모 %.20q = %.100q", body, note.Body)
		}
	}
	alertJSON[metastore.AlertNote](t, env, "POST", path+"/notes", `{"body":"\ud800"}`, 201)
	want = append(want, "\ufffd")

	before := env.detail(t, path[1:])
	for _, tt := range []struct{ method, path, body, want string }{
		{"PATCH", "/assignee", encode("assignee", strings.Repeat("s", 201)), `"code":"invalid_assignee","message":"담당자가 올바르지 않습니다.","details":{"errors":[{"field":"assignee"`},
		{"PATCH", "/assignee", encode("assignee", "secret\x00"), `"code":"invalid_assignee"`},
		{"POST", "/notes", `{}`, `"code":"invalid_note","message":"메모가 올바르지 않습니다.","details":{"errors":[{"field":"body"`},
		{"POST", "/notes", encode("body", " \n"), `"code":"invalid_note"`},
		{"POST", "/notes", encode("body", strings.Repeat("s", 4097)), `"code":"invalid_note"`},
		{"POST", "/notes", encode("body", "secret\x00"), `"code":"invalid_note"`},
	} {
		if rec := callAlerts(env, tt.method, path+tt.path, tt.body); rec.Code != 400 || !strings.Contains(rec.Body.String(), tt.want) || strings.Contains(rec.Body.String(), "sss") || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s %.40s = %d %s", tt.path, tt.body, rec.Code, rec.Body)
		}
	}
	// 상태를 바꾸거나 다시 탐지해도 담당자와 메모는 그대로다.
	alertJSON[alertResponse](t, env, "PATCH", path+"/status", `{"status":"investigating"}`, 200)
	env.ingest(t, fields{"src_ip": "10.0.0.8"}, fields{"src_ip": "10.0.0.8"})
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	got := env.detail(t, path[1:])
	var bodies []string
	for _, note := range got.Notes {
		bodies = append(bodies, note.Body)
	}
	if got.Assignee != "김하나" || !reflect.DeepEqual(got.Notes, before.Notes) || !slices.Equal(bodies, want) || got.Status != "investigating" || got.EventCount != 3 {
		t.Errorf("갱신한 뒤 = %+v, 메모 %d개", got.alertResponse, len(got.Notes))
	}

	if _, err := env.pool.Exec(env.ctx, "INSERT INTO alert_notes (alert_id, body, created_at) SELECT $1, 'n', now() FROM generate_series(1, $2::int)",
		path[1:], metastore.MaxAlertNotes-len(want)); err != nil {
		t.Fatal(err)
	}
	if rec := callAlerts(env, "POST", path+"/notes", `{"body":"secret"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), `"code":"alert_note_limit"`) || !strings.Contains(rec.Body.String(), `"details":{"max":100}`) {
		t.Errorf("상한 = %d %s", rec.Code, rec.Body)
	}
	if got := env.detail(t, path[1:]); len(got.Notes) != metastore.MaxAlertNotes {
		t.Errorf("메모 %d개", len(got.Notes))
	}
	if got := alertJSON[alertResponse](t, env, "PATCH", path+"/assignee", `{"assignee":""}`, 200); got.Assignee != "" {
		t.Errorf("비운 담당자 = %q", got.Assignee)
	}
	if logs := env.logs.String(); strings.Contains(logs, "secret") || strings.Contains(logs, "김하나") || strings.Contains(logs, "공백") {
		t.Errorf("로그 = %s", logs)
	}
}
