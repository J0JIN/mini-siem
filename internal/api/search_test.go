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
	"testing"
	"testing/synctest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/platform/database"
	"minisiem/internal/search"
	migrations "minisiem/migrations/clickhouse"
)

// searchFunc는 목록과 상세가 같은 결과를 내는 저장소다.
type searchFunc func(context.Context) error

func (f searchFunc) Search(ctx context.Context, _ search.Query, _ search.Scope, _ search.Page) (eventstore.SearchResult, error) {
	return eventstore.SearchResult{}, f(ctx)
}

func (f searchFunc) Event(ctx context.Context, _ string, _ search.Scope) (event.Event, error) {
	return event.Event{}, f(ctx)
}

func (f searchFunc) Events(ctx context.Context, _ []string, _ search.Scope) ([]event.Event, error) {
	return nil, f(ctx)
}

func (f searchFunc) MatchGroups(ctx context.Context, _ []search.Condition, _, _ *search.Field, _ search.Scope, _, _ int) ([]eventstore.MatchedGroup, error) {
	return nil, f(ctx)
}

func (f searchFunc) Dashboard(ctx context.Context, _ search.Scope, _ time.Time) (eventstore.Dashboard, error) {
	return eventstore.Dashboard{Total: 7}, f(ctx)
}

func newSearchAPI(events EventSearcher) http.Handler {
	return newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, events, nil)
}

const (
	testFrom = "2026-12-23T00:00:00Z"
	testTo   = "2026-12-24T00:00:00Z"
	testID   = "00000000-0000-4000-8000-000000000001"
)

type fields map[string]any

func searchBody(change fields) string {
	body := fields{"query": "", "from": testFrom, "to": testTo}
	for name, value := range change {
		body[name] = value
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func postSearch(handler http.Handler, body string) *httptest.ResponseRecorder {
	return do(handler, newRequest("events/search", "application/json", strings.NewReader(body)))
}

func getEvent(handler http.Handler, path string) *httptest.ResponseRecorder {
	return do(handler, httptest.NewRequest(http.MethodGet, "/api/v1/events/"+path, nil))
}

func TestSearchRequests(t *testing.T) {
	handler := newSearchAPI(searchFunc(func(context.Context) error { return nil }))
	for _, tt := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"기본", searchBody(nil), 200, `{"items":[],"total":0,`},
		{"검색식 없음", `{"from":"` + testFrom + `","to":"` + testTo + `"}`, 200, `"next_cursor":null`},
		{"최대 기간", searchBody(fields{"from": "2026-11-24T00:00:00Z"}), 200, ""},
		{"최대 페이지", searchBody(fields{"page_size": 1000}), 200, ""},
		{"시간대", searchBody(fields{"to": "2026-12-23T09:00:00.001+09:00"}), 200, ""},
		{"건수만", searchBody(fields{"query": "| stats count"}), 200, `"items":[{"count":0}]`},

		{"빈 본문", "", 400, "invalid_request"},
		{"배열", "[]", 400, "invalid_request"},
		{"모르는 필드", searchBody(fields{"tenant_id": "secret-value"}), 400, "invalid_request"},
		{"뒤에 다른 내용", searchBody(nil) + "{}", 400, "invalid_request"},
		{"잘못된 UTF-8", strings.Replace(searchBody(nil), `""`, "\"\xff\"", 1), 400, "invalid_request"},
		{"타입", searchBody(fields{"page_size": "secret-value"}), 400, "invalid_request"},
		{"본문 초과", searchBody(fields{"query": strings.Repeat("a", maxJSONBody)}), 413, "body_too_large"},
		{"기간 없음", "{}", 400, `"code":"invalid_time","message":"시각은 RFC 3339 형식이어야 합니다.","details":{"field":"from"}`},
		{"끝 없음", searchBody(fields{"to": ""}), 400, `"details":{"field":"to"}`},
		{"잘못된 시각", searchBody(fields{"to": "secret-value"}), 400, `"details":{"field":"to"}`},
		{"역전", searchBody(fields{"from": testTo, "to": testFrom}), 400, `"code":"invalid_time_range"`},
		{"빈 기간", searchBody(fields{"to": testFrom}), 400, `"code":"invalid_time_range"`},
		{"1ms 미만", searchBody(fields{"to": "2026-12-23T00:00:00.0009Z"}), 400, `"code":"invalid_time_range"`},
		{"기간 초과", searchBody(fields{"from": "2026-11-23T23:59:59.999Z"}), 400, `"details":{"max_days":30}`},
		{"페이지 0", searchBody(fields{"page_size": 0}), 400, `"code":"invalid_page_size"`},
		{"페이지 초과", searchBody(fields{"page_size": 1001}), 400, `"details":{"max":1000,"min":1}`},
		{"문법 오류", searchBody(fields{"query": "host=a (secret-value"}), 400,
			`"code":"invalid_query","message":"검색식이 올바르지 않습니다.","details":{"position":8,"reason":"this ( has no matching )"}`},
		{"모르는 필드로 검색", searchBody(fields{"query": "tenant_id=secret-value"}), 400, `"position":1,"reason":"unknown field;`},
		{"limit 초과", searchBody(fields{"query": "| limit 1001"}), 400, `"position":9`},
	} {
		rec := postSearch(handler, tt.body)
		body := rec.Body.String()
		if rec.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, "secret-value") {
			t.Errorf("%s: %d %.300s, want %d %s", tt.name, rec.Code, body, tt.status, tt.want)
		}
		if rec.Code != 200 && !strings.Contains(body, `"request_id":"req-1"`) {
			t.Errorf("%s: 공통 오류 형식이 아니다: %.300s", tt.name, body)
		}
	}
	if rec := do(handler, newRequest("events/search", "text/plain", strings.NewReader(searchBody(nil)))); rec.Code != 415 {
		t.Errorf("text/plain = %d", rec.Code)
	}
	for path, want := range map[string]string{
		"secret-value":                               "invalid_id",
		testID + "?timestamp=":                       "invalid_time",
		testID + "?timestamp=secret-value":           "invalid_time",
		testID[:35] + "%22?timestamp=2026-12-23":     "invalid_id",
		testID + "?timestamp=2026-12-23T00:00:00":    "invalid_time",
		strings.Repeat("0", 32) + "?timestamp=x&x=y": "invalid_id",
	} {
		if rec := getEvent(handler, path); rec.Code != 400 || !strings.Contains(rec.Body.String(), `"code":"`+want+`"`) ||
			strings.Contains(rec.Body.String(), "secret-value") {
			t.Errorf("%s = %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestSearchCursor(t *testing.T) {
	handler := newSearchAPI(searchFunc(func(context.Context) error { return nil }))
	from, _ := time.Parse(time.RFC3339, testFrom)
	to, _ := time.Parse(time.RFC3339, testTo)
	const query = "host=a"
	key := cursorKey(search.Scope{TenantID: event.DefaultTenant, From: from, To: to}, query)
	at := search.Position{Time: from.Add(time.Hour), ID: testID, Skip: 3}
	good := encodeCursor(at, key)
	if got, ok := decodeCursor(good, key); !ok || got != at {
		t.Errorf("decodeCursor = %+v, %v", got, ok)
	}
	tampered := func(change func([]byte)) string {
		data, _ := base64.RawURLEncoding.DecodeString(good)
		change(data)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	moved := func(at time.Time) string { return encodeCursor(search.Position{Time: at, ID: testID, Skip: 1}, key) }
	for name, tt := range map[string]struct {
		change fields
		status int
	}{
		"정상":            {fields{}, 200},
		"페이지 크기는 바꿔도 됨": {fields{"page_size": 7}, 200},
		"같은 시각의 다른 표기":  {fields{"from": "2026-12-23T09:00:00+09:00"}, 200},
		"다른 검색식":        {fields{"query": "host=b"}, 400},
		"다른 정렬":         {fields{"query": "host=a | sort timestamp asc"}, 400},
		"다른 기간":         {fields{"to": "2026-12-23T23:00:00Z"}, 400},
		"base64 아님":     {fields{"cursor": "secret value"}, 400},
		"잘림":            {fields{"cursor": good[:len(good)-4]}, 400},
		"덧붙임":           {fields{"cursor": good + "AAAA"}, 400},
		"버전":            {fields{"cursor": tampered(func(b []byte) { b[0]++ })}, 400},
		"검색 확인값":        {fields{"cursor": tampered(func(b []byte) { b[1]++ })}, 400},
		"건너뛸 수 0":       {fields{"cursor": tampered(func(b []byte) { b[len(b)-1] = 0 })}, 400},
		"기간 앞":          {fields{"cursor": moved(from.Add(-time.Millisecond))}, 400},
		"기간 끝":          {fields{"cursor": moved(to)}, 400},
	} {
		request := fields{"query": query, "cursor": good}
		for name, value := range tt.change {
			request[name] = value
		}
		rec := postSearch(handler, searchBody(request))
		if rec.Code != tt.status || tt.status == 400 && !strings.Contains(rec.Body.String(), `"code":"invalid_cursor"`) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// 이어 읽을 수 없는 검색에는 확인값이 맞는 커서도 쓸 수 없다.
	for _, query := range []string{"| limit 5", "| sort host asc", "| stats count"} {
		key := cursorKey(search.Scope{TenantID: event.DefaultTenant, From: from, To: to}, query)
		if rec := postSearch(handler, searchBody(fields{"query": query, "cursor": encodeCursor(at, key)})); rec.Code != 400 {
			t.Errorf("%s: %d %s", query, rec.Code, rec.Body)
		}
	}
}

func TestSearchStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
		code   string
		logged bool
	}{
		{eventstore.ErrTimeout, 503, "search_timeout", true},
		{eventstore.ErrPoolTimeout, 503, "search_timeout", true},
		{context.DeadlineExceeded, 503, "search_timeout", true},
		{eventstore.ErrMemoryLimit, 503, "search_memory_limit", true},
		{eventstore.ErrResultTooLarge, 422, "result_too_large", true},
		{errors.New("connect"), 503, "search_failed", true},
		{eventstore.ErrNotFound, 404, "event_not_found", false},
		{search.ErrTimeRange, 400, "invalid_time_range", false},
	} {
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil,
			searchFunc(func(context.Context) error { return fmt.Errorf("search events: %w", tt.err) }), nil)
		for _, rec := range []*httptest.ResponseRecorder{postSearch(handler, searchBody(nil)), getEvent(handler, testID)} {
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), `"code":"`+tt.code+`"`) {
				t.Errorf("%v: %d %s", tt.err, rec.Code, rec.Body)
			}
		}
		if got := strings.Contains(logs.String(), "event search failed"); got != tt.logged {
			t.Errorf("%v: 실패 로그 = %v\n%s", tt.err, got, logs.String())
		}
	}
}

// 검색이 몰리면 429를 주고, 기한을 무시하는 저장소에서도 제한 시간 안에 응답하며, 그동안 수집과 health는 계속된다.
func TestSearchLimitsConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := pingFunc(func(context.Context) error { return nil })
		release := make(chan struct{})
		handler := newHandler(slog.New(slog.DiscardHandler), up, up, insertFunc(saveAll),
			searchFunc(func(context.Context) error { <-release; return nil }), nil)
		done := make(chan struct{})
		for range maxSearching {
			go func() {
				start := time.Now()
				rec := postSearch(handler, searchBody(nil))
				if elapsed := time.Since(start); rec.Code != 503 || !strings.Contains(rec.Body.String(), "search_timeout") || elapsed >= responseLimit {
					t.Errorf("%d %s (%s)", rec.Code, rec.Body, elapsed)
				}
				done <- struct{}{}
			}()
		}
		synctest.Wait()
		busy := func(when string) {
			start := time.Now()
			for _, rec := range []*httptest.ResponseRecorder{postSearch(handler, searchBody(nil)), getEvent(handler, testID)} {
				if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
					t.Errorf("%s: %d %s", when, rec.Code, rec.Body)
				}
			}
			if elapsed := time.Since(start); elapsed != 2*slotWait {
				t.Errorf("%s: %s 기다렸다", when, elapsed)
			}
		}
		busy("검색 중")
		if rec := do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON("")))); rec.Code != 200 {
			t.Errorf("수집 = %d %s", rec.Code, rec.Body)
		}
		if rec := do(handler, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)); rec.Code != 200 {
			t.Errorf("health = %d %s", rec.Code, rec.Body)
		}
		for range maxSearching {
			<-done
		}
		busy("응답한 뒤에도 쿼리가 끝나지 않았을 때")
		close(release)
		synctest.Wait()
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 {
			t.Errorf("자리가 난 뒤 %d", rec.Code)
		}
	})
}

// slowWriter는 release가 닫힐 때까지 본문을 받지 않는 클라이언트다.
type slowWriter struct {
	*httptest.ResponseRecorder
	release chan struct{}
}

func (w slowWriter) Write(data []byte) (int, error) {
	<-w.release
	return w.ResponseRecorder.Write(data)
}

// 응답을 천천히 읽는 클라이언트는 DB 자리를 막지 않고, 메모리에 쌓이는 응답의 수도 제한된다.
func TestSearchLimitsResponses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newSearchAPI(searchFunc(func(context.Context) error { return nil }))
		release, done := make(chan struct{}), make(chan int, maxResponding)
		read := func(i int) *http.Request {
			if i%2 == 0 {
				return httptest.NewRequest(http.MethodGet, "/api/v1/events/"+testID, nil)
			}
			return newRequest("events/search", "application/json", strings.NewReader(searchBody(nil)))
		}
		for i := range maxResponding {
			// 천천히 읽는 요청이 하나 모자랄 때까지는 다른 검색을 바로 처리한다.
			if rec := do(handler, read(1)); rec.Code != 200 {
				t.Errorf("응답 %d개가 밀렸을 때 %d", i, rec.Code)
			}
			go func() {
				rec := slowWriter{httptest.NewRecorder(), release}
				handler.ServeHTTP(rec, read(i))
				done <- rec.Code
			}()
			synctest.Wait()
		}
		start := time.Now()
		for i := range 2 {
			if rec := do(handler, read(i)); rec.Code != 429 || rec.Header().Get("Retry-After") == "" || time.Since(start) != 0 {
				t.Errorf("자리가 없을 때 %d (%s)", rec.Code, time.Since(start))
			}
		}
		close(release)
		for range maxResponding {
			if code := <-done; code != 200 {
				t.Errorf("천천히 읽은 요청 = %d", code)
			}
		}
		if rec := do(handler, read(1)); rec.Code != 200 {
			t.Errorf("자리가 난 뒤 %d", rec.Code)
		}
	})
}

// itemsStore는 정해진 결과를 돌려준다.
type itemsStore struct {
	searchFunc
	result eventstore.SearchResult
}

func (s itemsStore) Search(context.Context, search.Query, search.Scope, search.Page) (eventstore.SearchResult, error) {
	return s.result, nil
}

// 저장된 크기는 작아도 JSON에서 크게 늘어나는 결과는 거부한다.
func TestSearchEncodedSize(t *testing.T) {
	for _, tt := range []struct {
		char   string
		status int
	}{{"<", 200}, {"\x01", 422}} {
		text := strings.Repeat(tt.char, 8<<20) // 제어 문자면 JSON에서 48MiB다.
		for query, result := range map[string]eventstore.SearchResult{
			"":                      {Events: []event.Event{{Message: text, Attributes: []byte("{}")}}},
			"| stats count by host": {Groups: []eventstore.Group{{Key: text}}},
		} {
			rec := postSearch(newSearchAPI(itemsStore{result: result}), searchBody(fields{"query": query}))
			if rec.Code != tt.status || rec.Code != 200 && !strings.Contains(rec.Body.String(), "result_too_large") {
				t.Errorf("%q %q: %d %.200s", query, tt.char, rec.Code, rec.Body)
			}
		}
	}
}

// brokenStore는 올바르지 않은 JSON이 저장된 이벤트를 돌려준다.
type brokenStore struct{ searchFunc }

func (brokenStore) Search(context.Context, search.Query, search.Scope, search.Page) (eventstore.SearchResult, error) {
	return eventstore.SearchResult{Events: []event.Event{{Attributes: []byte(`{"a":secret-value`)}}}, nil
}

func (brokenStore) Event(context.Context, string, search.Scope) (event.Event, error) {
	return event.Event{Raw: []byte(`secret-value`)}, nil
}

func TestSearchEncodingFailure(t *testing.T) {
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, brokenStore{}, nil)
	for _, rec := range []*httptest.ResponseRecorder{postSearch(handler, searchBody(nil)), getEvent(handler, testID)} {
		if rec.Code != 500 || !strings.HasPrefix(rec.Body.String(), `{"code":"internal_error"`) {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	if got := logs.String(); strings.Count(got, "search response encoding failed") != 2 || strings.Contains(got, "secret") || strings.Contains(got, "invalid character") {
		t.Errorf("로그 = %s", got)
	}
}

// 검색과 저장, health가 동시에 쓰는 연결이 풀보다 적어야 서로 기다리지 않는다.
func TestConnectionBudget(t *testing.T) {
	conn, err := database.OpenClickHouse("clickhouse://127.0.0.1:1/minisiem")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if total := conn.Stats().MaxOpenConns; maxSearching+maxStoring+1 > total {
		t.Errorf("검색 %d + 저장 %d + health 1 > 풀 %d", maxSearching, maxStoring, total)
	}
}

func TestSearchClientDisconnect(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(newSearchAPI(searchFunc(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		if errors.Is(ctx.Err(), context.Canceled) {
			close(stopped)
		}
		return ctx.Err()
	})))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/events/search", strings.NewReader(searchBody(nil)))
	req.Header.Set("Content-Type", "application/json")
	go http.DefaultClient.Do(req)
	<-started
	cancel()
	<-stopped
}

func TestSearchDatabaseDown(t *testing.T) {
	conn, err := database.OpenClickHouse("clickhouse://127.0.0.1:1/minisiem")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, eventstore.New(conn), nil)
	for _, rec := range []*httptest.ResponseRecorder{
		postSearch(handler, searchBody(fields{"query": `host="secret-value"`})), getEvent(handler, testID)} {
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"search_failed"`) || strings.Contains(rec.Body.String(), "127.0.0.1") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	if got := logs.String(); !strings.Contains(got, "connect") || strings.Contains(got, "127.0.0.1") ||
		strings.Contains(got, "secret-value") || strings.Contains(got, "SELECT") {
		t.Errorf("로그 = %s", got)
	}
}

// panic 값은 로그에 남지 않고 위치만 남아야 한다.
func TestPanicLog(t *testing.T) {
	var logs, serverLogs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	rec := postSearch(newHandler(logger, nil, nil, nil, searchFunc(func(context.Context) error { panic("secret-value") }), nil), searchBody(nil))
	if rec.Code != 503 || strings.Contains(rec.Body.String(), "secret-value") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	// 요청을 처리하는 고루틴의 panic은 응답을 쓰는 곳에서 낸다.
	srv := httptest.NewUnstartedServer(panicOnWrite{newHandler(logger, nil, nil, nil, nil, nil)})
	srv.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(&serverLogs, nil), slog.LevelError)
	srv.Start()
	if resp, err := http.Get(srv.URL + "/api/v1/unknown"); err == nil {
		resp.Body.Close()
		t.Errorf("응답 = %s", resp.Status)
	}
	srv.Close()
	if got := logs.String() + serverLogs.String(); strings.Contains(got, "secret-value") ||
		!strings.Contains(got, "event store panicked") || !strings.Contains(got, "http handler panicked") || !strings.Contains(got, "search_test.go") {
		t.Errorf("로그 = %s", got)
	}
}

// panicOnWrite는 핸들러가 응답을 쓸 때 panic을 낸다.
type panicOnWrite struct{ http.Handler }

func (h panicOnWrite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Handler.ServeHTTP(panicWriter{w}, r)
}

type panicWriter struct{ http.ResponseWriter }

func (panicWriter) WriteHeader(int) { panic("secret-value") }

// 아래부터는 실제 ClickHouse에서 API 전체를 확인한다.

func openSearchAPI(t *testing.T) (http.Handler, driver.Conn, context.Context) {
	t.Helper()
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	return newHandler(slog.New(slog.DiscardHandler), nil, nil, store, store, nil), conn, ctx
}

type searchReply struct {
	Items      []map[string]any
	Total      int
	NextCursor *string `json:"next_cursor"`
	Histogram  eventstore.Histogram
	Facets     map[string][]eventstore.FacetValue
}

func mustSearch(t *testing.T, handler http.Handler, request fields) searchReply {
	t.Helper()
	rec := postSearch(handler, searchBody(request))
	var got searchReply
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != 200 || err != nil {
		t.Fatalf("%v: %d %s", request, rec.Code, rec.Body)
	}
	sum := 0
	for _, b := range got.Histogram.Buckets {
		sum += int(b.Count)
	}
	if sum != got.Total {
		t.Errorf("%v: 히스토그램의 합 %d, total %d", request, sum, got.Total)
	}
	var all map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &all)
	for _, name := range []string{"items", "total", "took_ms", "next_cursor", "histogram", "facets"} {
		if _, ok := all[name]; !ok || len(all) != 6 {
			t.Errorf("응답 필드가 다르다: %.300s", rec.Body)
		}
	}
	return got
}

func hosts(items []map[string]any) (names []string) {
	for _, item := range items {
		host, _ := item["host"].(string)
		names = append(names, host)
	}
	return names
}

// 수집 API로 넣은 이벤트를 명세의 예제로 찾는다.
func TestSearchDatabase(t *testing.T) {
	handler, conn, ctx := openSearchAPI(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	at := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }
	ingest := func(id int, offset time.Duration, rest string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":"00000000-0000-4000-8000-%012d","timestamp":%q,%s}`, id, at(offset), rest)
		if rec := do(handler, newRequest("events", "application/json", strings.NewReader(body))); rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	const auth = `"source_type":"auth","source":"sshd","category":"authentication",`
	ingest(1, 0, auth+`"host":"a","severity":3,"action":"failure","message":"Failed password for root","src_ip":"10.0.0.8",
		"tags":["vip"],"attributes":{"n":18446744073709551615,"f":0.1,"a.b":{"한글 \"키\"":"<x>"},"http":{"status":404}}`)
	ingest(2, time.Second, auth+`"host":"b","severity":4,"action":"failure","message":"password failed","src_ip":"10.0.0.8"`)
	ingest(3, time.Minute, auth+`"host":"c","severity":1,"action":"success","message":"accepted password","src_ip":"2001:db8::1"`)
	ingest(4, time.Hour-time.Millisecond, `"source_type":"network","source":"fw","host":"d","severity":5,"message":"blocked"`)
	ingest(5, time.Hour, auth+`"host":"end","severity":5,"message":"failed password"`)           // to와 같은 시각
	ingest(6, -time.Millisecond, auth+`"host":"early","severity":5,"message":"failed password"`) // from 직전
	// 다른 tenant의 같은 이벤트와, 다른 tenant에만 있는 이벤트
	clickhousetest.Exec(t, ctx, conn, "INSERT INTO events SELECT * REPLACE ('other' AS tenant_id, 'other' AS action) FROM events")
	clickhousetest.Exec(t, ctx, conn, `INSERT INTO events SELECT * REPLACE ('00000000-0000-4000-8000-000000000099' AS id) FROM events WHERE tenant_id = 'other' LIMIT 1`)

	find := func(query string) searchReply {
		t.Helper()
		return mustSearch(t, handler, fields{"query": query, "from": at(0), "to": at(time.Hour)})
	}
	for _, tt := range []struct {
		query string
		total int
		hosts []string
	}{
		{"", 4, []string{"d", "c", "b", "a"}},
		{`source_type=auth severity>=3 "failed password"`, 1, []string{"a"}},
		{"src_ip=10.0.0.8 action=failure", 2, []string{"b", "a"}},
		{"severity>=4 | sort timestamp desc | limit 50", 2, []string{"d", "b"}},
		{"severity>=3 | sort timestamp asc | limit 2", 3, []string{"a", "b"}},
		{"| sort severity desc", 4, []string{"d", "b", "a", "c"}},
		{"FAILED", 2, []string{"b", "a"}},
		{"attributes.http.status=404 tags=vip", 1, []string{"a"}},
		{"action=other", 0, nil},
		{"host=none", 0, nil},
	} {
		got := find(tt.query)
		if got.Total != tt.total || !slices.Equal(hosts(got.Items), tt.hosts) || got.NextCursor != nil {
			t.Errorf("%q: total %d, %v, want %d %v", tt.query, got.Total, hosts(got.Items), tt.total, tt.hosts)
		}
		if len(got.Histogram.Buckets) != 120 || got.Histogram.IntervalSeconds != 30 {
			t.Errorf("%q: 구간 %d개", tt.query, len(got.Histogram.Buckets))
		}
	}

	all := find("")
	counts := map[string]uint64{}
	for _, b := range all.Histogram.Buckets {
		if b.Count > 0 {
			counts[b.Start.Format(time.RFC3339Nano)] = b.Count
		}
	}
	if want := (map[string]uint64{at(0): 2, at(time.Minute): 1, at(time.Hour - 30*time.Second): 1}); !reflect.DeepEqual(counts, want) {
		t.Errorf("히스토그램 = %v, want %v", counts, want)
	}
	if want := (map[string][]eventstore.FacetValue{
		"severity":    {{Value: 1.0, Count: 1}, {Value: 3.0, Count: 1}, {Value: 4.0, Count: 1}, {Value: 5.0, Count: 1}},
		"source_type": {{Value: "auth", Count: 3}, {Value: "network", Count: 1}},
		"action":      {{Value: "failure", Count: 2}, {Value: "", Count: 1}, {Value: "success", Count: 1}},
	}); !reflect.DeepEqual(all.Facets, want) {
		t.Errorf("facets = %v, want %v", all.Facets, want)
	}
	for _, values := range find("host=none").Facets {
		if values == nil || len(values) != 0 {
			t.Errorf("결과가 없을 때 facet = %#v", values)
		}
	}

	for query, want := range map[string][]map[string]any{
		"category=authentication | stats count by src_ip":          {{"key": "10.0.0.8", "count": 2.0}, {"key": "2001:db8::1", "count": 1.0}},
		`host=d | stats count by src_ip`:                           {{"key": nil, "count": 1.0}},
		"| stats count by severity | sort severity desc | limit 2": {{"key": 5.0, "count": 1.0}, {"key": 4.0, "count": 1.0}},
		"host=a | stats count by attributes.http.status":           {{"key": "404", "count": 1.0}},
		"| stats count":                   {{"count": 4.0}},
		"host=none | stats count":         {{"count": 0.0}},
		"host=none | stats count by host": {},
	} {
		if got := find(query); !reflect.DeepEqual(got.Items, want) || got.NextCursor != nil {
			t.Errorf("%q = %v, want %v", query, got.Items, want)
		}
	}

	// 2^53을 넘는 수와 특수한 키도 그대로 응답한다. raw는 상세에만 있다.
	list := postSearch(handler, searchBody(fields{"query": "host=a", "from": at(0), "to": at(time.Hour)})).Body.String()
	first := "00000000-0000-4000-8000-000000000001"
	detail := getEvent(handler, first).Body.String()
	for _, body := range []string{list, detail} {
		if !strings.Contains(body, `"n":18446744073709551615`) || !strings.Contains(body, `"src_ip":"10.0.0.8"`) ||
			!strings.Contains(body, `"timestamp":"`+at(0)+`"`) || !strings.Contains(body, `"한글 \"키\"":"<x>"`) {
			t.Errorf("응답 = %s", body)
		}
	}
	if strings.Contains(list, `"raw"`) || !strings.Contains(detail, `"raw":{"id":"`+first) {
		t.Errorf("목록 = %s\n상세 = %s", list, detail)
	}

	for path, want := range map[string]int{
		first + "?timestamp=" + url.QueryEscape(at(0)): 200,
		strings.ToUpper(first) + "?timestamp=" + url.QueryEscape(base.In(time.FixedZone("KST", 9*3600)).Format(time.RFC3339)): 200,
		first + "?timestamp=" + url.QueryEscape(at(time.Millisecond)):                                                         404,
		first + "?timestamp=0001-01-01T00:00:00Z":                                                                             400,
		"00000000-0000-4000-8000-000000000099":                                                                                404, // 다른 tenant에만 있다.
		"00000000-0000-4000-8000-000000000098":                                                                                404,
	} {
		if rec := getEvent(handler, path); rec.Code != want || strings.Contains(rec.Body.String(), `"other"`) {
			t.Errorf("%s = %d %s, want %d", path, rec.Code, rec.Body, want)
		}
	}
}

// 같은 시각의 이벤트와 여러 번 저장된 이벤트가 페이지 경계에 걸려도 한 번에 읽은 것과 같아야 한다.
func TestSearchCursorTraversal(t *testing.T) {
	handler, conn, ctx := openSearchAPI(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	// 적은 행으로도 여러 part와 granule을 읽도록 granule을 줄이고 병합을 막는다.
	clickhousetest.Exec(t, ctx, conn, "RENAME TABLE events TO original")
	clickhousetest.Exec(t, ctx, conn, `CREATE TABLE events AS original ENGINE = MergeTree PARTITION BY toYYYYMMDD(timestamp)
		ORDER BY (tenant_id, toDate(timestamp), source_type, timestamp, id) SETTINGS index_granularity = 2`)
	clickhousetest.Exec(t, ctx, conn, "SYSTEM STOP MERGES events")
	// 시각은 4개뿐이고 id의 순서는 섞여 있다. 5건 중 하나는 수집 시각만 다르게 4번, 여러 part에 나눠 저장돼 있다.
	for part := range 3 {
		clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, ingested_at, source_type, host)
			SELECT reinterpretAsUUID(MD5(toString(number))), 'default', fromUnixTimestamp64Milli(%d + number %% 4),
				toDateTime64('2026-01-01 00:00:00', 3, 'UTC') + copy, ['auth', 'network'][number %% 2 + 1], toString(number)
			FROM numbers(15) ARRAY JOIN range(if(number %% 5 = 0, 4, 1)) AS copy WHERE (number + copy) %% 3 = %d`, base.UnixMilli(), part))
	}
	const total = 15 + 3*3
	var parts, granules uint64
	if err := conn.QueryRow(ctx, `SELECT count(), sum(marks) FROM system.parts
		WHERE database = currentDatabase() AND table = 'events' AND active`).Scan(&parts, &granules); err != nil || parts != 3 || granules < 4*parts {
		t.Fatalf("part %d개, granule %d개, %v", parts, granules, err)
	}
	for _, order := range []string{"", "| sort timestamp asc"} {
		request := func(size int) fields {
			return fields{"query": order, "from": base.Format(time.RFC3339), "to": base.Add(time.Second).Format(time.RFC3339), "page_size": size}
		}
		whole := mustSearch(t, handler, request(1000))
		if len(whole.Items) != total || whole.Total != total || whole.NextCursor != nil {
			t.Fatalf("%q: 한 번에 %d건, total %d", order, len(whole.Items), whole.Total)
		}
		for i := 1; i < total; i++ {
			before, _ := time.Parse(time.RFC3339, whole.Items[i-1]["timestamp"].(string))
			after, _ := time.Parse(time.RFC3339, whole.Items[i]["timestamp"].(string))
			if order == "| sort timestamp asc" {
				before, after = after, before
			}
			if before.Before(after) {
				t.Fatalf("%q: 순서가 틀리다", order)
			}
		}
		for _, size := range []int{1, 3, total / 2, total - 1, total} {
			req, pages := request(size), 0
			var items []map[string]any
			for {
				page := mustSearch(t, handler, req)
				pages++
				items = append(items, page.Items...)
				if page.Total != total {
					t.Errorf("%q: %d번째 페이지의 total = %d", order, pages, page.Total)
				}
				if page.NextCursor == nil || pages > total {
					break
				}
				req["cursor"] = *page.NextCursor
			}
			if want := (total + size - 1) / size; pages != want || !reflect.DeepEqual(items, whole.Items) {
				t.Errorf("%q, %d건씩: %d페이지(want %d), %d건", order, size, pages, want, len(items))
			}
		}
	}
}

// 두 번 저장된 이벤트는 먼저 수집된 것 하나만 돌려준다.
func TestSearchDetailDuplicate(t *testing.T) {
	handler, conn, ctx := openSearchAPI(t)
	at := time.Now().Add(-time.Hour).UnixMilli()
	for _, seconds := range []int{2, 0, 1} {
		clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, ingested_at, raw)
			SELECT '%s', 'default', fromUnixTimestamp64Milli(%d), toDateTime64('2026-01-01 00:00:0%d', 3, 'UTC'), '{}'`, testID, at, seconds))
	}
	rec := getEvent(handler, testID)
	var got event.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != 200 || err != nil || got.IngestedAt.Second() != 0 || string(got.Raw) != "{}" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestSearchFacetLimit(t *testing.T) {
	handler, conn, ctx := openSearchAPI(t)
	clickhousetest.Exec(t, ctx, conn, `INSERT INTO events (id, tenant_id, timestamp, action)
		SELECT generateUUIDv4(), 'default', now64(3) - INTERVAL 1 MINUTE, 'a' || toString(20 + intDiv(number, 2)) FROM numbers(25)`)
	now := time.Now()
	got := mustSearch(t, handler, fields{"from": now.Add(-time.Hour).Format(time.RFC3339), "to": now.Format(time.RFC3339), "page_size": 1})
	actions := got.Facets["action"]
	if len(actions) != 10 || actions[0] != (eventstore.FacetValue{Value: "a20", Count: 2}) || actions[9].Value != "a29" || got.Total != 25 {
		t.Errorf("total %d, action = %v", got.Total, actions)
	}
}
