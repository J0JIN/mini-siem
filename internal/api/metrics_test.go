package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
)

var (
	familyLine = regexp.MustCompile(`^# HELP (minisiem_[a-z0-9_]+) \S.*\n# TYPE (minisiem_[a-z0-9_]+) (counter|gauge|histogram)$`)
	sampleLine = regexp.MustCompile(`^(minisiem_[a-z0-9_]+?)(_bucket|_sum|_count)?(\{([a-z]+)="([A-Za-z0-9_.+]+)"\})? (\S+)$`)
)

// scrape는 /metrics를 읽어 텍스트 형식 0.0.4의 규칙에 맞는지 확인하고 표본을 돌려준다.
func scrape(t *testing.T, handler http.Handler) map[string]float64 {
	t.Helper()
	rec := do(handler, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	body, terminated := strings.CutSuffix(rec.Body.String(), "\n")
	if !terminated {
		t.Error("마지막 줄이 줄바꿈으로 끝나지 않는다")
	}
	samples, families := map[string]float64{}, map[string]bool{}
	var family, kind string
	bucketBound, bucketCount := -1.0, 0.0
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "#") {
			m := familyLine.FindStringSubmatch(strings.Join(lines[i:min(i+2, len(lines))], "\n"))
			if m == nil || m[1] != m[2] || families[m[1]] {
				t.Fatalf("HELP와 TYPE이 잘못됐거나 되풀이된다: %s", lines[i])
			}
			family, kind = m[1], m[3]
			families[family] = true
			if strings.HasSuffix(family, "_total") != (kind == "counter") {
				t.Errorf("%s의 종류가 %s다", family, kind)
			}
			i++
			continue
		}
		m := sampleLine.FindStringSubmatch(lines[i])
		if m == nil {
			t.Fatalf("형식에 맞지 않는 줄: %q", lines[i])
		}
		value, err := strconv.ParseFloat(m[6], 64)
		series := m[1] + m[2] + m[3]
		if _, repeated := samples[series]; err != nil || value < 0 || repeated || m[1] != family || (kind == "histogram") != (m[2] != "") {
			t.Fatalf("값이 잘못됐거나 되풀이되거나 다른 지표에 섞였다: %q", lines[i])
		}
		samples[series] = value
		if m[2] == "_bucket" {
			bound, err := strconv.ParseFloat(m[5], 64)
			if err != nil || m[4] != "le" || bound <= bucketBound || value < bucketCount {
				t.Errorf("구간이 커지지 않는다: %q", lines[i])
			}
			bucketBound, bucketCount = bound, value
		}
	}
	if inf := samples[`minisiem_search_duration_seconds_bucket{le="+Inf"}`]; inf != samples["minisiem_search_duration_seconds_count"] {
		t.Errorf("+Inf %v와 _count가 다르다", inf)
	}
	return samples
}

// increased는 call을 부르는 동안 늘어난 누적 값만 돌려준다. 이름의 minisiem_과 _total은 뺀다.
func increased(t *testing.T, handler http.Handler, call func()) map[string]float64 {
	t.Helper()
	before := scrape(t, handler)
	call()
	diff := map[string]float64{}
	for series, value := range scrape(t, handler) {
		if d := value - before[series]; d != 0 && (strings.Contains(series, "_total") || strings.Contains(series, "duration")) {
			diff[strings.Replace(strings.TrimPrefix(series, "minisiem_"), "_total", "", 1)] = d
		}
	}
	return diff
}

type errorReader struct{ error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.error }

func summaryOf(t *testing.T, handler http.Handler) (summary healthSummary) {
	t.Helper()
	rec := do(handler, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	var got healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return got.Summary
}

var up = pingFunc(func(context.Context) error { return nil })

// 요청 하나는 결과 하나만 늘린다. 목록에 적은 결과는 모두 실제로 나올 수 있어야 한다.
func TestIngestMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var insert func(context.Context, []event.Event) (int, error)
		var tokenErr error
		handler := withCredentials(New(slog.New(slog.DiscardHandler), up, up, insertFunc(func(ctx context.Context, events []event.Event) (int, error) {
			return insert(ctx, events)
		}), nil, stubRules{call: func(_ context.Context, name string) error {
			if name == "token" {
				return tokenErr
			}
			return nil
		}}))
		fail := func(stored int, err error) func(context.Context, []event.Event) (int, error) {
			return func(context.Context, []event.Event) (int, error) { return stored, err }
		}
		stuck := func(ctx context.Context, _ []event.Event) (int, error) { <-ctx.Done(); return 0, ctx.Err() }
		good, seen := eventJSON(""), map[string]bool{resultOther: true}
		list := func(events ...string) io.Reader { return strings.NewReader("[" + strings.Join(events, ",") + "]") }
		const single, bulk, jsonType = "events", "events/bulk", "application/json"
		for _, tt := range []struct {
			name              string
			insert            func(context.Context, []event.Event) (int, error)
			path, contentType string
			body              io.Reader
			key               string
			result            string
			events            string // 결과=건수
		}{
			{"단건", saveAll, single, jsonType, strings.NewReader(good), "k", "ok", "stored=1"},
			{"일부 거부", saveAll, bulk, jsonType, list(good, "{}", good), "k", "ok", "stored=2 rejected=1"},
			{"단건 거부", saveAll, single, jsonType, strings.NewReader("{}"), "k", "invalid_event", "rejected=1"},
			{"모두 거부", saveAll, bulk, jsonType, list("{}", "{}"), "k", "all_events_rejected", "rejected=2"},
			{"형식", saveAll, bulk, jsonType, strings.NewReader("["), "k", "malformed_request", ""},
			{"빈 요청", saveAll, bulk, jsonType, list(), "k", "empty_request", ""},
			{"건수 초과", saveAll, bulk, jsonType, list(slices.Repeat([]string{"{}"}, event.MaxBulkEvents+1)...), "k", "too_many_events", ""},
			{"크기 초과", saveAll, single, jsonType, strings.NewReader(strings.Repeat(" ", event.MaxEventBytes+1)), "k", "body_too_large", ""},
			{"본문 시간 초과", saveAll, single, jsonType, errorReader{os.ErrDeadlineExceeded}, "k", "body_timeout", ""},
			{"끊긴 본문", saveAll, single, jsonType, errorReader{io.ErrUnexpectedEOF}, "k", "incomplete_body", ""},
			{"Content-Type", saveAll, single, "secret/value", strings.NewReader(good), "k", "unsupported_media_type", ""},
			{"빈 키", saveAll, single, jsonType, strings.NewReader(good), "", "invalid_idempotency_key", ""},
			{"DB 오류", fail(1, errors.New("connect")), bulk, jsonType, list(good, good, good, "{}"), "k", "storage_failed", "stored=1 unconfirmed=2 rejected=1"},
			{"DB의 거부", fail(0, eventstore.ErrRejected), single, jsonType, strings.NewReader(good), "k", "storage_rejected", "unconfirmed=1"},
			{"시간 초과", stuck, single, jsonType, strings.NewReader(good), "k", "storage_timeout", "unconfirmed=1"},
			{"저장소의 panic", func(context.Context, []event.Event) (int, error) { panic("secret-value") }, single, jsonType, strings.NewReader(good), "k", "storage_failed", "unconfirmed=1"},
		} {
			insert = tt.insert
			want := map[string]float64{`ingest_requests{result="` + tt.result + `"}`: 1}
			for _, pair := range strings.Fields(tt.events) {
				name, n, _ := strings.Cut(pair, "=")
				want[`ingest_events{result="`+name+`"}`], _ = strconv.ParseFloat(n, 64)
			}
			got := increased(t, handler, func() { do(handler, newRequest(tt.path, tt.contentType, tt.body, tt.key)) })
			if !maps.Equal(got, want) {
				t.Errorf("%s: %v, want %v", tt.name, got, want)
			}
			seen[tt.result] = true
		}

		// 저장하는 동안 클라이언트가 끊었다.
		insert = stuck
		got := increased(t, handler, func() {
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			do(handler, newRequest(single, jsonType, strings.NewReader(good)).WithContext(ctx))
		})
		if want := map[string]float64{`ingest_requests{result="canceled"}`: 1, `ingest_events{result="unconfirmed"}`: 1}; !maps.Equal(got, want) {
			t.Errorf("취소: %v", got)
		}
		seen[resultCanceled] = true

		// 요청을 처리하는 고루틴의 panic은 세고 나서 그대로 지나간다.
		insert = saveAll
		got = increased(t, handler, func() {
			defer func() {
				if recover() != http.ErrAbortHandler {
					t.Error("panic이 사라졌다")
				}
			}()
			do(panicOnWrite{handler}, newRequest(single, jsonType, strings.NewReader("{}")))
		})
		if want := map[string]float64{`ingest_requests{result="panic"}`: 1, `ingest_events{result="rejected"}`: 1}; !maps.Equal(got, want) {
			t.Errorf("panic: %v", got)
		}
		seen[resultPanic] = true

		// 자리가 모두 찼을 때의 거부. 앞의 요청은 모두 시간 초과로 끝난다.
		insert = stuck
		got = increased(t, handler, func() {
			var wg sync.WaitGroup
			for range maxStoring {
				wg.Go(func() { do(handler, newRequest(single, jsonType, strings.NewReader(good))) })
			}
			synctest.Wait()
			if samples := scrape(t, handler); samples[`minisiem_slots_in_use{slot="store"}`] != maxStoring || samples[`minisiem_slots_max{slot="store"}`] != maxStoring {
				t.Errorf("쓰는 자리 = %v", samples)
			}
			do(handler, newRequest(single, jsonType, strings.NewReader(good)))
			wg.Wait()
		})
		if want := map[string]float64{`ingest_requests{result="too_many_requests"}`: 1, `slot_rejections{slot="store"}`: 1,
			`ingest_requests{result="storage_timeout"}`: maxStoring, `ingest_events{result="unconfirmed"}`: maxStoring}; !maps.Equal(got, want) {
			t.Errorf("자리 없음: %v", got)
		}
		seen["too_many_requests"] = true

		// 토큰 때문에 본문을 읽지 않은 요청
		for result, err := range map[string]error{"invalid_token": metastore.ErrNotFound, "auth_store_failed": errors.New("connect")} {
			tokenErr = err
			got = increased(t, handler, func() { do(handler, newRequest(bulk, jsonType, list(good), "k")) })
			if want := map[string]float64{`ingest_requests{result="` + result + `"}`: 1}; !maps.Equal(got, want) {
				t.Errorf("%s: %v", result, got)
			}
			seen[result] = true
		}
		for _, result := range ingestResults {
			if !seen[result] {
				t.Errorf("확인하지 않은 결과: %s", result)
			}
		}

		// health에는 저장하지 못한 요청만 센다: DB 오류, 거부, 시간 초과, 두 panic, 마지막의 시간 초과, 확인하지 못한 토큰
		if got := summaryOf(t, handler); got.IngestFailures != 6+maxStoring || got.WindowSeconds != 300 {
			t.Errorf("health = %+v", got)
		}
		time.Sleep(recentWindow)
		if got := summaryOf(t, handler); got.IngestFailures != 0 {
			t.Errorf("구간이 지난 뒤 = %+v", got)
		}
		if got := scrape(t, handler)[`minisiem_ingest_requests_total{result="storage_failed"}`]; got != 2 {
			t.Errorf("누적 값이 줄었다: %v", got)
		}
	})
}

func TestSearchMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var read func(context.Context) error
		handler := newHandler(slog.New(slog.DiscardHandler), up, up, nil, searchFunc(func(ctx context.Context) error { return read(ctx) }), okRules())
		after := func(d time.Duration, err error) func(context.Context) error {
			return func(context.Context) error { time.Sleep(d); return err }
		}
		stuck := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		seen := map[string]bool{resultOther: true}
		// 실행한 검색만 시간을 세고, le는 걸린 시간이 처음으로 들어가는 칸이다.
		for _, tt := range []struct {
			name    string
			read    func(context.Context) error
			body    string
			result  string
			seconds float64
			le      string
			slow    uint64
		}{
			{"빠름", after(100*time.Millisecond, nil), searchBody(nil), "ok", 0.1, "0.1", 0},
			{"기준과 같음", after(slowSearch, nil), searchBody(nil), "ok", 2, "2", 0},
			{"느림", after(slowSearch+time.Millisecond, nil), searchBody(nil), "ok", 2.001, "3", 1},
			{"시간 초과", stuck, searchBody(nil), "search_timeout", 9, "10", 1},
			{"기한을 무시함", after(20*time.Second, nil), searchBody(nil), "search_timeout", 9.5, "10", 1},
			{"DB 오류", after(time.Second, errors.New("connect")), searchBody(nil), "search_failed", 1, "1", 0},
			{"메모리", after(3*time.Second, eventstore.ErrMemoryLimit), searchBody(nil), "search_memory_limit", 3, "3", 1},
			{"큰 결과", after(time.Second, eventstore.ErrResultTooLarge), searchBody(nil), "result_too_large", 1, "1", 0},
			{"요청 형식", nil, "{", "invalid_request", 0, "", 0},
			{"시각", nil, "{}", "invalid_time", 0, "", 0},
			{"기간", nil, searchBody(fields{"to": testFrom}), "invalid_time_range", 0, "", 0},
			{"페이지", nil, searchBody(fields{"page_size": 0}), "invalid_page_size", 0, "", 0},
			{"검색식", nil, searchBody(fields{"query": "secret_value=("}), "invalid_query", 0, "", 0},
			{"커서", nil, searchBody(fields{"cursor": "secret"}), "invalid_cursor", 0, "", 0},
			{"본문 초과", nil, strings.Repeat(" ", maxJSONBody+1), "body_too_large", 0, "", 0},
		} {
			read = tt.read
			slow := summaryOf(t, handler).SlowSearches
			got := increased(t, handler, func() { postSearch(handler, tt.body) })
			want := map[string]float64{`search_requests{result="` + tt.result + `"}`: 1}
			if tt.le != "" {
				want["search_duration_seconds_count"] = 1
				limit, _ := strconv.ParseFloat(tt.le, 64)
				for _, bound := range searchBounds {
					if bound.Seconds() >= limit {
						want[`search_duration_seconds_bucket{le="`+formatFloat(bound.Seconds())+`"}`] = 1
					}
				}
				want[`search_duration_seconds_bucket{le="+Inf"}`] = 1
			}
			if sum := got["search_duration_seconds_sum"]; sum < tt.seconds-1e-6 || sum > tt.seconds+1e-6 {
				t.Errorf("%s: %v초, want %v", tt.name, sum, tt.seconds)
			}
			delete(got, "search_duration_seconds_sum")
			if !maps.Equal(got, want) {
				t.Errorf("%s: %v, want %v", tt.name, got, want)
			}
			if got := summaryOf(t, handler).SlowSearches - slow; got != tt.slow {
				t.Errorf("%s: 느린 검색 %d, want %d", tt.name, got, tt.slow)
			}
			seen[tt.result] = true
			time.Sleep(15 * time.Second) // 기한을 무시한 쿼리가 자리를 비운다. 뒤의 비교가 섞이지 않게 요약의 구간도 비운다.
			time.Sleep(recentWindow)
			synctest.Wait() // 버려둔 쿼리가 끝난 뒤에 read를 바꾼다.
		}

		count := func(result string, call func()) {
			t.Helper()
			got := increased(t, handler, call)
			if got[`search_requests{result="`+result+`"}`] != 1 {
				t.Errorf("%s: %v", result, got)
			}
			seen[result] = true
		}
		read = after(0, nil)
		for err, result := range map[error]string{os.ErrDeadlineExceeded: "body_timeout", io.ErrUnexpectedEOF: "incomplete_body"} {
			count(result, func() { do(handler, newRequest("events/search", "application/json", errorReader{err})) })
		}
		count("unsupported_media_type", func() { do(handler, newRequest("events/search", "text/plain", strings.NewReader(""))) })
		count(resultPanic, func() {
			defer func() { recover() }()
			do(panicOnWrite{handler}, newRequest("events/search", "application/json", strings.NewReader("{")))
		})
		read = stuck
		count(resultCanceled, func() {
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			do(handler, newRequest("events/search", "application/json", strings.NewReader(searchBody(nil))).WithContext(ctx))
		})
		broken := newHandler(slog.New(slog.DiscardHandler), up, up, nil, brokenStore{}, okRules())
		if got := increased(t, broken, func() { postSearch(broken, searchBody(nil)) }); got[`search_requests{result="internal_error"}`] != 1 {
			t.Errorf("인코딩 실패: %v", got)
		}
		seen["internal_error"] = true

		// 다른 기능이 자리를 다 써도 지표와 health는 바로 응답한다. 자리를 얻지 못한 검색은 시간에 넣지 않는다.
		got := increased(t, handler, func() {
			var wg sync.WaitGroup
			for range maxSearching {
				wg.Go(func() { callAlerts(handler, "GET", "/"+testID, "") })
			}
			synctest.Wait()
			start := time.Now()
			samples := scrape(t, handler)
			summaryOf(t, handler)
			if time.Since(start) != 0 || samples[`minisiem_slots_in_use{slot="search"}`] != maxSearching ||
				samples[`minisiem_slots_max{slot="search"}`] != maxSearching || samples[`minisiem_slots_in_use{slot="response"}`] != maxSearching ||
				samples[`minisiem_slots_max{slot="response"}`] != maxResponding {
				t.Errorf("%s 뒤 %v", time.Since(start), samples)
			}
			postSearch(handler, searchBody(nil))
			wg.Wait()
		})
		if want := map[string]float64{`search_requests{result="too_many_requests"}`: 1, `slot_rejections{slot="search"}`: 1}; !maps.Equal(got, want) {
			t.Errorf("자리 없음: %v", got)
		}
		seen["too_many_requests"] = true
		got = increased(t, handler, func() {
			release, done := make(chan struct{}), make(chan struct{}, maxResponding)
			read = after(0, nil)
			for range maxResponding {
				go func() {
					handler.ServeHTTP(slowWriter{httptest.NewRecorder(), release}, httptest.NewRequest(http.MethodGet, "/api/v1/events/"+testID, nil))
					done <- struct{}{}
				}()
			}
			synctest.Wait()
			postSearch(handler, searchBody(nil))
			close(release)
			for range maxResponding {
				<-done
			}
		})
		if want := map[string]float64{`search_requests{result="too_many_requests"}`: 1, `slot_rejections{slot="response"}`: 1}; !maps.Equal(got, want) {
			t.Errorf("응답 자리 없음: %v", got)
		}
		for _, result := range searchResults {
			if !seen[result] {
				t.Errorf("확인하지 않은 결과: %s", result)
			}
		}
	})
}

// 규칙의 결과는 정해진 이름으로만 나오고, 읽지 못하면 0이 아니라 빠진다.
func TestRuleMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		var read func(ctx context.Context) error
		rules := stubRules{func(ctx context.Context, name string) error { calls.Add(1); return read(ctx) }, nil}
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), up, up, nil, nil, rules)

		read = func(context.Context) error { return nil }
		samples := scrape(t, handler)
		want := map[string]float64{"ok": 3, "timeout": 1, "canceled": 1, "result_too_large": 1, "clickhouse_error": 2, "other": 1}
		for _, result := range ruleResults {
			if got, ok := samples[`minisiem_rule_runs_last_5m{result="`+result+`"}`]; !ok || got != want[result] {
				t.Errorf("%s = %v, %v", result, got, ok)
			}
		}
		if samples["minisiem_rule_stats_up"] != 1 || samples["minisiem_rules_overdue"] != 2 || samples["minisiem_rule_max_delay_seconds"] != 1.5 {
			t.Errorf("%v", samples)
		}
		if got := summaryOf(t, handler); *got.RuleRuns != 9 || *got.RuleFailures != 5 || *got.RuleDelaySeconds != 1.5 {
			t.Errorf("health = %+v", got)
		}

		missing := func(step string) {
			t.Helper()
			samples := scrape(t, handler)
			if value, ok := samples["minisiem_rule_stats_up"]; !ok || value != 0 {
				t.Errorf("%s: 실패를 알리지 않는다", step)
			}
			for series := range samples {
				if strings.HasPrefix(series, "minisiem_rule") && series != "minisiem_rule_stats_up" {
					t.Errorf("%s: 읽지 못한 값이 있다: %s", step, series)
				}
			}
			if _, ok := samples[`minisiem_ingest_requests_total{result="ok"}`]; !ok {
				t.Errorf("%s: 나머지 지표가 없다", step)
			}
			if got := summaryOf(t, handler); got.RuleRuns != nil || got.RuleFailures != nil || got.RuleDelaySeconds != nil {
				t.Errorf("%s: health = %+v", step, got)
			}
		}
		read = func(context.Context) error { return errors.New("connect") }
		missing("오류")
		read = func(context.Context) error { panic("secret-value") }
		missing("panic")

		// PostgreSQL이 멈추면 함께 온 요청이 호출 하나를 기다리고 제한 시간에 응답한다. 기한을 무시해도 같다.
		release := make(chan struct{})
		for step, wait := range map[string]func(context.Context) error{
			"기한을 지킴":  func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			"기한을 무시함": func(context.Context) error { <-release; return nil },
		} {
			read = wait
			calls.Store(0)
			start := time.Now()
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() { scrape(t, handler) })
				wg.Go(func() { summaryOf(t, handler) })
			}
			wg.Wait()
			if elapsed := time.Since(start); elapsed != ruleStatsTimeout || calls.Load() != 1 {
				t.Errorf("%s: %s, 호출 %d번", step, elapsed, calls.Load())
			}
			if step == "기한을 무시함" {
				close(release)
			}
			synctest.Wait()
		}
		read = func(context.Context) error { return nil }
		if scrape(t, handler)["minisiem_rule_stats_up"] != 1 {
			t.Error("돌아온 뒤에도 읽지 못한다")
		}
		if got := logs.String(); !strings.Contains(got, `msg="rule stats failed" cause=connect`) || strings.Contains(got, "secret-value") {
			t.Errorf("로그 = %s", got)
		}
	})
}

func TestRecentCounter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &recentCounter{start: time.Now()}
		expect := func(want uint64) {
			t.Helper()
			if got := c.count(); got != want {
				t.Errorf("%s: %d, want %d", time.Since(c.start), got, want)
			}
		}
		expect(0)
		c.add()
		c.add()
		time.Sleep(recentWindow - time.Minute)
		c.add()
		expect(3)
		time.Sleep(time.Minute) // 첫 칸을 다시 쓴다.
		expect(1)
		c.add()
		expect(2)
		time.Sleep(recentWindow)
		expect(0)
	})
}

// 함께 온 요청에서도 하나도 빠지지 않는다. CI에서는 race 검사도 한다.
func TestMetricsConcurrently(t *testing.T) {
	handler := newHandler(slog.New(slog.DiscardHandler), up, up, insertFunc(saveAll), searchFunc(func(context.Context) error { return nil }), okRules())
	const workers, rounds = 3, 50 // 자리보다 적게 보내 거부가 없게 한다.
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				do(handler, newRequest("events/bulk", "application/json", strings.NewReader("["+eventJSON("")+",{}]")))
				do(handler, newRequest("events", "application/json", strings.NewReader("{}")))
			}
		})
		wg.Go(func() {
			for range rounds {
				postSearch(handler, searchBody(nil))
			}
		})
		wg.Go(func() {
			for range rounds {
				scrape(t, handler)
				summaryOf(t, handler)
			}
		})
	}
	wg.Wait()
	samples := scrape(t, handler)
	for series, want := range map[string]float64{
		`minisiem_ingest_requests_total{result="ok"}`:            workers * rounds,
		`minisiem_ingest_requests_total{result="invalid_event"}`: workers * rounds,
		`minisiem_ingest_events_total{result="stored"}`:          workers * rounds,
		`minisiem_ingest_events_total{result="rejected"}`:        2 * workers * rounds,
		`minisiem_search_requests_total{result="ok"}`:            workers * rounds,
		`minisiem_search_duration_seconds_count`:                 workers * rounds,
	} {
		if samples[series] != want {
			t.Errorf("%s = %v, want %v", series, samples[series], want)
		}
	}
}

// 아래부터는 실제 두 DB에서 확인한다.

func TestMetricsDatabase(t *testing.T) {
	env := openRulesAPI(t)
	if _, err := env.pool.Exec(env.ctx, "DELETE FROM rules"); err != nil {
		t.Fatal(err)
	}
	handler := newHandler(slog.New(slog.NewTextHandler(env.logs, nil)), env.conn, env.pool, env.events, env.events, env.rules)
	env.Handler = handler
	limits := scrape(t, handler)
	if limits[`minisiem_db_pool_connections_max{db="clickhouse"}`] != float64(env.conn.Stats().MaxOpenConns) ||
		limits[`minisiem_db_pool_connections_max{db="postgres"}`] != float64(env.pool.Config().MaxConns) {
		t.Errorf("풀의 한도 = %v", limits)
	}

	got := increased(t, handler, func() {
		body := "[" + eventJSON(`,"src_ip":"203.0.113.9","username":"secret-value"`) + "," + eventJSON("") + ",{}]"
		for range 2 {
			do(handler, newRequest("events/bulk", "application/json", strings.NewReader(body), "same"))
		}
		postSearch(handler, searchBody(fields{"query": `username="secret-value"`, "from": time.Now().Add(-time.Hour), "to": time.Now().Add(time.Hour)}))
	})
	for series, want := range map[string]float64{`ingest_requests{result="ok"}`: 2, `ingest_events{result="stored"}`: 2,
		`ingest_events{result="duplicate"}`: 2, `ingest_events{result="rejected"}`: 2, `ingest_events{result="unconfirmed"}`: 0,
		`search_requests{result="ok"}`: 1, "search_duration_seconds_count": 1} {
		if got[series] != want {
			t.Errorf("%s = %v, want %v", series, got[series], want)
		}
	}

	// 성공 하나, 실패 하나
	id := env.create(t, fields{"name": "secret-value"})
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	broken := newHandler(slog.New(slog.NewTextHandler(env.logs, nil)), env.conn, env.pool, env.events,
		searchFunc(func(context.Context) error { return eventstore.ErrMemoryLimit }), env.rules)
	if rec := callRules(broken, "POST", "/"+id+"/run", ""); rec.Code != 503 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	samples := scrape(t, handler)
	if samples["minisiem_rule_stats_up"] != 1 || samples[`minisiem_rule_runs_last_5m{result="ok"}`] != 1 || samples[`minisiem_rule_runs_last_5m{result="memory_limit"}`] != 1 {
		t.Errorf("규칙 = %v", samples)
	}
	if got := summaryOf(t, handler); *got.RuleRuns != 2 || *got.RuleFailures != 1 {
		t.Errorf("health = %+v", got)
	}

	// 연결을 하나 쥐고 있으면 사용량이 늘어난다.
	tx, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(env.ctx)
	if got := scrape(t, handler)[`minisiem_db_pool_connections_in_use{db="postgres"}`]; got < 1 {
		t.Errorf("PostgreSQL 풀의 사용량 = %v", got)
	}
	// 이력이 잠겨 읽지 못해도 나머지는 준다. health의 상태는 접속 여부로만 정한다.
	if _, err := tx.Exec(env.ctx, "LOCK TABLE rule_runs IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	if samples := scrape(t, handler); samples["minisiem_rule_stats_up"] != 0 || samples[`minisiem_ingest_requests_total{result="ok"}`] != 2 {
		t.Errorf("잠긴 동안 = %v", samples)
	}
	if got := summaryOf(t, handler); got.RuleRuns != nil {
		t.Errorf("잠긴 동안 health = %+v", got)
	}
	if err := tx.Rollback(env.ctx); err != nil {
		t.Fatal(err)
	}
	// 잠긴 동안 시작한 읽기가 잠깐 남아 있을 수 있고, 바로 수집하면 거기에 합류해 0을 받는다. 다음 수집에서는 돌아와야 한다.
	for deadline := time.Now().Add(5 * time.Second); scrape(t, handler)["minisiem_rule_stats_up"] != 1; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Error("풀린 뒤에도 읽지 못한다")
			break
		}
	}
	var out string
	for _, path := range []string{"/metrics", "/api/v1/health"} {
		out += do(handler, httptest.NewRequest(http.MethodGet, path, nil)).Body.String()
	}
	for _, secret := range []string{"secret-value", "203.0.113.9", id, "127.0.0.1", "SELECT"} {
		if strings.Contains(out, secret) || secret != id && strings.Contains(env.logs.String(), secret) {
			t.Errorf("노출됨: %s", secret)
		}
	}
}

func TestMetricsDatabasesDown(t *testing.T) {
	conn, err := database.OpenClickHouse("clickhouse://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	pool, err := database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	store := eventstore.New(conn)
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), conn, pool, store, store, metastore.New(pool))
	got := increased(t, handler, func() {
		do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON(""))))
		postSearch(handler, searchBody(nil))
	})
	if got[`ingest_requests{result="storage_failed"}`] != 1 || got[`ingest_events{result="unconfirmed"}`] != 1 || got[`search_requests{result="search_failed"}`] != 1 {
		t.Errorf("%v", got)
	}
	// 저장소가 실행 전에 거부한 기간은 검색 시간에 넣지 않는다.
	got = increased(t, handler, func() {
		postSearch(handler, searchBody(fields{"from": "1800-01-01T00:00:00Z", "to": "1800-01-02T00:00:00Z"}))
	})
	if want := map[string]float64{`search_requests{result="invalid_time_range"}`: 1}; !maps.Equal(got, want) {
		t.Errorf("저장할 수 없는 기간: %v", got)
	}
	samples := scrape(t, handler)
	if value, ok := samples["minisiem_rule_stats_up"]; !ok || value != 0 || samples[`minisiem_db_pool_connections_max{db="postgres"}`] == 0 {
		t.Errorf("%v", samples)
	}
	rec := do(handler, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if body := rec.Body.String(); rec.Code != 503 || !strings.Contains(body, `"ingest_failures":1,"slow_searches":0,"rule_runs":null`) {
		t.Errorf("%d %s", rec.Code, body)
	}
	if out := rec.Body.String() + logs.String(); !strings.Contains(out, "rule stats failed") || strings.Contains(out, "secret") || strings.Contains(out, "127.0.0.1") {
		t.Errorf("노출됨: %s", out)
	}
}
