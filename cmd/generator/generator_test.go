package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/auth"
	"minisiem/internal/bulk"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/postgrestest"
	migrations "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

var end = time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)

func TestEvents(t *testing.T) {
	allowed := []netip.Prefix{
		netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("10.20.0.0/16"),
	}
	host := regexp.MustCompile(`^(app|bastion|fw|ws)-\d+$`)
	user := regexp.MustCompile(`^(user\d{4})?$`)
	kinds := map[string]int{}

	for _, g := range []generator{
		{seed: 1, count: 20_000, end: end, span: time.Hour},
		{seed: 2, count: 1000, end: end, span: event.Retention},
		{seed: 3, count: 1000, end: end, span: time.Second},
		{seed: 4, count: 5, end: end, span: time.Hour},
	} {
		start := g.end.Add(-g.span)
		failures := map[netip.Addr][]time.Time{}
		for first := 0; first < g.count; first += event.MaxBulkEvents {
			body := g.body(first, min(event.MaxBulkEvents, g.count-first))
			if len(body) > 16<<20/2 {
				t.Errorf("요청 본문이 %d바이트라 API 한도 16MiB에 가깝다", len(body))
			}
			events, rejected, err := event.ParseBulk(body, end, "")
			if err != nil || len(rejected) > 0 {
				t.Fatalf("seed %d: rejected %v, %v", g.seed, rejected[:min(len(rejected), 1)], err)
			}
			for _, ev := range events {
				kinds[ev.SourceType+" "+ev.Category+" "+ev.Action]++
				if ev.Timestamp.Before(start) || ev.Timestamp.After(g.end) {
					t.Fatalf("seed %d: %s가 시간 범위 밖이다", g.seed, ev.Timestamp)
				}
				for _, ip := range []netip.Addr{ev.SrcIP, ev.DstIP} {
					if ip.IsValid() && !slices.ContainsFunc(allowed, func(p netip.Prefix) bool { return p.Contains(ip) }) {
						t.Fatalf("허용하지 않은 IP %s", ip)
					}
				}
				if !host.MatchString(ev.Host) || !user.MatchString(ev.Username) {
					t.Fatalf("허용하지 않은 이름 %q, %q", ev.Host, ev.Username)
				}
				if ev.Category == "authentication" && ev.Action == "failure" {
					if !strings.Contains(ev.Message, "failed password") {
						t.Fatalf("message = %q", ev.Message)
					}
					failures[ev.SrcIP] = append(failures[ev.SrcIP], ev.Timestamp)
				}
			}
		}
		// 마지막 묶음은 end에 끝나야 넣자마자 탐지 규칙에 걸린다.
		burst := slices.ContainsFunc(slices.Collect(maps.Values(failures)), func(at []time.Time) bool {
			recent := 0
			for _, ts := range at {
				if ts.After(g.end.Add(-5 * time.Minute)) {
					recent++
				}
			}
			return recent >= 5
		})
		if !burst {
			t.Errorf("seed %d: end 직전 5분 안에 같은 IP의 로그인 실패 5건이 없다", g.seed)
		}
	}
	t.Log(kinds)
	for _, kind := range []string{
		"auth authentication success", "auth authentication failure", "network network allowed", "network network blocked",
		"endpoint process started", "endpoint malware blocked",
	} {
		if kinds[kind] == 0 {
			t.Errorf("%s 이벤트가 없다", kind)
		}
	}
	if len(kinds) != 6 {
		t.Errorf("kinds = %v", kinds)
	}
}

func TestEventsAreReproducible(t *testing.T) {
	g := generator{seed: 7, count: 3000, end: end, span: time.Hour}
	whole := g.body(0, g.count)
	var split []byte
	for first := 0; first < g.count; first += 700 {
		split = append(split, g.body(first, min(700, g.count-first))...)
	}
	if !bytes.Equal(whole, split) {
		t.Error("요청당 건수에 따라 이벤트가 달라진다")
	}
	g.seed++
	if bytes.Equal(whole, g.body(0, g.count)) {
		t.Error("seed가 달라도 이벤트가 같다")
	}
}

// handlerTransport는 synctest 안에서 네트워크 없이 핸들러를 부른다.
type handlerTransport func(w http.ResponseWriter, r *http.Request) error

func (f handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if err := f(rec, r); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

const tokenValue = "TEST-TOKEN-VALUE"

func TestMain(m *testing.M) {
	os.Setenv(bulk.TokenEnv, tokenValue)
	os.Exit(m.Run())
}

// testAuth는 tokenValue만 쓸 수 있고 언제나 로그인돼 있는 저장소다.
type testAuth struct{ api.MetaStore }

func (testAuth) SessionUser(context.Context, []byte) (string, error) { return "tester", nil }
func (testAuth) CheckIngestToken(_ context.Context, digest []byte) error {
	if !bytes.Equal(digest, auth.Digest(tokenValue)) {
		return metastore.ErrNotFound
	}
	return nil
}

func newSender(count, batch, concurrency int, transport http.RoundTripper) sender {
	return sender{
		client: &http.Client{Transport: transport}, url: "http://test/api/v1/events/bulk",
		gen: generator{seed: 1, count: count, end: end, span: time.Hour}, batch: batch, concurrency: concurrency,
	}
}

func TestRetry(t *testing.T) {
	const ok = `{"accepted":10,"rejected":0,"duplicates":0,"errors":[]}`
	type step struct {
		status     int // 0이면 연결 오류
		retryAfter string
		body       string
	}
	busy := step{429, "2", `{"code":"too_many_requests","details":{}}`}
	partial := step{503, "5", `{"code":"storage_failed","details":{"stored":4,"duplicates":0,"rejected":1,"retry":"unknown"}}`}
	for name, tc := range map[string]struct {
		steps  []step // 마지막 응답을 반복한다.
		want   stats
		failed bool
	}{
		"성공":              {[]step{{200, "", ok}}, stats{accepted: 10}, false},
		"429 뒤 성공":        {[]step{busy, busy, {200, "", ok}}, stats{accepted: 10, retries: 2, elapsed: 4 * time.Second}, false},
		"일부 저장 뒤 재시도":     {[]step{partial, {200, "", `{"accepted":9,"rejected":1,"duplicates":4}`}}, stats{accepted: 9, rejected: 1, duplicates: 4, retries: 1, elapsed: 5 * time.Second}, false},
		"연결 오류 뒤 성공":      {[]step{{}, {200, "", ok}}, stats{accepted: 10, retries: 1, elapsed: 5 * time.Second}, false},
		"본문 시간 초과":        {[]step{{408, "", `{}`}, {200, "", ok}}, stats{accepted: 10, retries: 1, elapsed: 5 * time.Second}, false},
		"429 상한":          {[]step{busy}, stats{unconfirmed: 10, retries: maxRetries, elapsed: 2 * maxRetries * time.Second}, true},
		"연결 오류 상한":        {[]step{{}}, stats{unconfirmed: 10, retries: maxRetries, elapsed: 5 * maxRetries * time.Second}, true},
		"일부만 저장되고 실패":     {[]step{partial, busy}, stats{accepted: 4, rejected: 1, unconfirmed: 5, retries: maxRetries, elapsed: (5 + 2*(maxRetries-1)) * time.Second}, true},
		"이미 저장된 것이 있는 실패": {[]step{{503, "5", `{"code":"storage_failed","details":{"stored":4,"duplicates":3,"rejected":1}}`}, busy}, stats{accepted: 7, rejected: 1, duplicates: 3, unconfirmed: 2, retries: maxRetries, elapsed: (5 + 2*(maxRetries-1)) * time.Second}, true},
		"토큰을 고칠 때까지 기다림":  {append(slices.Repeat([]step{{401, "", `{"code":"invalid_token"}`}, {403, "", ""}}, maxRetries), step{200, "", ok}), stats{accepted: 10, retries: 2 * maxRetries, elapsed: 5 * 2 * maxRetries * time.Second}, false},
		"모두 거부":           {[]step{{400, "", `{"code":"all_events_rejected","details":{"accepted":0,"rejected":10,"errors":[{"index":0}]}}`}}, stats{rejected: 10}, false},
		"400":             {[]step{{400, "", `{"code":"malformed_request","details":{}}`}}, stats{unconfirmed: 10}, true},
		"413":             {[]step{{413, "", `{"code":"body_too_large","details":{"max_bytes":1}}`}}, stats{unconfirmed: 10}, true},
		"415":             {[]step{{415, "", `{"code":"unsupported_media_type","details":{}}`}}, stats{unconfirmed: 10}, true},
		"422":             {[]step{{422, "", `{"code":"storage_rejected","details":{"stored":3,"duplicates":0,"rejected":0,"retry":"no"}}`}}, stats{accepted: 3, unconfirmed: 7}, true},
		"다른 서버의 200":      {[]step{{200, "", `<html>`}}, stats{unconfirmed: 10}, true},
		"건수가 맞지 않는 200":   {[]step{{200, "", `{"accepted":9}`}}, stats{unconfirmed: 10}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var keys, bodies []string
				s := newSender(10, 10, 1, handlerTransport(func(w http.ResponseWriter, r *http.Request) error {
					body, _ := io.ReadAll(r.Body)
					keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, string(body))
					st := tc.steps[min(len(keys), len(tc.steps))-1]
					if st.status == 0 {
						return errors.New("connection refused")
					}
					if st.retryAfter != "" {
						w.Header().Set("Retry-After", st.retryAfter)
					}
					w.WriteHeader(st.status)
					io.WriteString(w, st.body)
					return nil
				}))
				got := s.run(t.Context())
				if (got.failure != nil) != tc.failed {
					t.Errorf("failure = %v", got.failure)
				}
				got.failure, got.rejection, tc.want.sent = nil, nil, 10
				if got != tc.want {
					t.Errorf("got  %+v\nwant %+v", got, tc.want)
				}
				if len(keys) != got.retries+1 || keys[0] == "" || len(slices.Compact(keys)) != 1 || len(slices.Compact(bodies)) != 1 {
					t.Errorf("요청 %d번의 키나 본문이 다르다", len(keys))
				}
			})
		})
	}
}

// accept는 모든 이벤트를 저장했다고 응답한다.
func accept(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	fmt.Fprintf(w, `{"accepted":%d,"rejected":0,"duplicates":0}`, bytes.Count(body, []byte("\n")))
}

func TestRunSplitsAndLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		keys := map[string]bool{}
		running, most := 0, 0
		s := newSender(1050, 100, 3, handlerTransport(func(w http.ResponseWriter, r *http.Request) error {
			mu.Lock()
			keys[r.Header.Get("Idempotency-Key")] = true
			running++
			most = max(most, running)
			mu.Unlock()
			time.Sleep(time.Second)
			accept(w, r)
			mu.Lock()
			running--
			mu.Unlock()
			return nil
		}))
		// 11개 요청을 3개씩 보내면 4초다.
		if got, want := s.run(t.Context()), (stats{sent: 1050, accepted: 1050, elapsed: 4 * time.Second}); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if len(keys) != 11 || most != 3 {
			t.Errorf("키 %d개, 동시 요청 %d개", len(keys), most)
		}
		s.rate = 50 // 마지막 요청은 1050번째 이벤트까지 담아 21초 뒤에 나간다.
		if got := s.run(t.Context()); got.elapsed != 22*time.Second || got.accepted != 1050 {
			t.Errorf("got %+v", got)
		}
		if len(keys) != 22 {
			t.Errorf("두 번 실행한 키가 %d개다. 실행마다 새 키를 써야 한다", len(keys))
		}
	})
}

func TestReport(t *testing.T) {
	for _, tc := range []struct {
		stats stats
		want  bool
	}{
		{stats{sent: 10, accepted: 10, duplicates: 3}, true},
		{stats{sent: 6, accepted: 6}, false}, // 4건을 보내지 않았다.
		{stats{sent: 10, accepted: 9, rejected: 1}, false},
		{stats{sent: 10, accepted: 9, unconfirmed: 1}, false},
	} {
		if got := tc.stats.complete(10); got != tc.want {
			t.Errorf("%+v: complete = %v", tc.stats, got)
		}
	}
	var out strings.Builder
	report(&out, stats{sent: 6, accepted: 6, elapsed: time.Second}, 10)
	if !strings.Contains(out.String(), "보내지 않음       4\n") {
		t.Error(out.String())
	}
}

func TestRunStops(t *testing.T) {
	// 중단하면 이미 보낸 요청의 결과는 세고 새 요청은 보내지 않는다.
	t.Run("중단", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
			defer cancel()
			got := newSender(1000, 100, 2, handlerTransport(func(w http.ResponseWriter, r *http.Request) error {
				time.Sleep(time.Second)
				accept(w, r)
				return r.Context().Err()
			})).run(ctx)
			if want := (stats{sent: 400, accepted: 400, elapsed: 2 * time.Second}); got != want {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	})
	t.Run("재시도를 기다리는 중 중단", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got := newSender(1000, 100, 1, handlerTransport(func(w http.ResponseWriter, r *http.Request) error {
				return errors.New("connection refused")
			})).run(ctx)
			if got.sent != 100 || got.unconfirmed != 100 || got.elapsed != time.Second || !errors.Is(got.failure, errInterrupted) {
				t.Errorf("got %+v", got)
			}
		})
	})
	t.Run("고쳐야 하는 오류", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			got := newSender(1000, 100, 1, handlerTransport(func(w http.ResponseWriter, r *http.Request) error {
				w.WriteHeader(http.StatusNotFound)
				return nil
			})).run(t.Context())
			if got.sent != 100 || got.unconfirmed != got.sent || got.failure == nil {
				t.Errorf("got %+v", got)
			}
		})
	})
}

func TestParseFlags(t *testing.T) {
	s, err := parseFlags(nil, io.Discard, end)
	if err != nil || s.url != "http://127.0.0.1:8080/api/v1/events/bulk" || s.gen != (generator{1, 1000, end, time.Hour}) || s.concurrency != 4 {
		t.Errorf("기본값 %+v, %v", s, err)
	}
	for _, arg := range []string{
		"-url=127.0.0.1:8080", "-url=ftp://x", "-count=0", "-batch=0", "-batch=10001", "-concurrency=0", "-concurrency=9",
		"-rate=-1", "-range=0", "-range=721h", "-end=2026-02-02T00:00:00Z", "-end=yesterday", "extra",
	} {
		if _, err := parseFlags([]string{arg}, io.Discard, end); err == nil {
			t.Errorf("%s: 오류가 없다", arg)
		}
	}
}

// 검색 문법 문서의 예시는 빠른 시작처럼 기본값으로 만든 이벤트에서 모두 결과가 나와야 한다.
func TestSearchSyntaxExamples(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	server := httptest.NewServer(api.New(slog.New(slog.DiscardHandler), nil, nil, store, store, testAuth{}))
	defer server.Close()
	s, err := parseFlags([]string{"-url", server.URL}, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := s.run(ctx); !got.complete(s.gen.count) {
		t.Fatalf("%+v", got)
	}

	doc, err := os.ReadFile("../../docs/SEARCH_SYNTAX.md")
	if err != nil {
		t.Fatal(err)
	}
	examples := map[string]int{}
	for _, block := range regexp.MustCompile("(?s)```(search|search-error)\r?\n(.*?)```").FindAllStringSubmatch(string(doc), -1) {
		for query := range strings.Lines(block[2]) {
			query = strings.TrimSpace(query)
			examples[block[1]]++
			body, _ := json.Marshal(map[string]any{"query": query, "from": s.gen.end.Add(-2 * time.Hour), "to": s.gen.end.Add(time.Second)})
			req, err := http.NewRequest(http.MethodPost, server.URL+"/api/v1/events/search", bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "minisiem_session", Value: "session"})
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Total int
				Items []any
				Code  string
			}
			err = json.NewDecoder(resp.Body).Decode(&got)
			resp.Body.Close()
			if block[1] == "search" && (err != nil || resp.StatusCode != 200 || got.Total == 0 || len(got.Items) == 0) {
				t.Errorf("%s = %d %s, %d건, %v", query, resp.StatusCode, got.Code, got.Total, err)
			}
			if block[1] == "search-error" && (resp.StatusCode != 400 || got.Code != "invalid_query") {
				t.Errorf("%s = %d %s, want 400 invalid_query", query, resp.StatusCode, got.Code)
			}
		}
	}
	if t.Log(examples); examples["search"] == 0 || examples["search-error"] == 0 {
		t.Error("문서에서 예시를 찾지 못했다")
	}
}

// 보고한 건수가 실제로 저장된 원본, 분 집계와 같아야 한다.
func TestGeneratorDatabase(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, eventstore.New(conn), nil, testAuth{})
	// 첫 요청은 저장한 뒤 응답을 잃어버린다. 재시도가 중복으로 저장하면 안 된다.
	var lose sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lost := false
		lose.Do(func() {
			lost = true
			handler.ServeHTTP(httptest.NewRecorder(), r)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		if !lost {
			handler.ServeHTTP(w, r)
		}
	}))
	defer server.Close()

	s, err := parseFlags([]string{"-url", server.URL, "-count", "5500", "-batch", "1000"}, io.Discard, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := s.run(ctx)
	t.Logf("%+v", got)
	if got.sent != 5500 || got.accepted != 5500 || got.rejected != 0 || got.unconfirmed != 0 || got.retries < 1 || got.duplicates != 1000 {
		t.Errorf("got %+v", got)
	}
	for query, want := range map[string]uint64{
		"SELECT count() FROM events":                5500,
		"SELECT uniqExact(id) FROM events":          5500,
		"SELECT sum(events) FROM events_per_minute": 5500,
		"SELECT uniqExact(source_type) FROM events": 3,
		"SELECT toUInt64(count() > 0) FROM events WHERE category = 'authentication' AND action = 'failure' AND message LIKE '%failed password%'": 1,
	} {
		var n uint64
		if err := conn.QueryRow(ctx, query).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d, %v, want %d", query, n, err, want)
		}
	}

	// 마지막 묶음은 첫 번째 기본 규칙에 걸린다.
	pool := postgrestest.Open(t)
	if _, err := pgschema.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rules, err := metastore.New(pool).ListRules(ctx)
	if err != nil || len(rules) == 0 {
		t.Fatal(len(rules), err)
	}
	res, err := detection.Evaluate(ctx, eventstore.New(conn), rules[0], s.gen.end.Add(time.Millisecond))
	attacker := s.gen.event(s.gen.count - 1).SrcIP
	if err != nil || !slices.ContainsFunc(res.Detections, func(d metastore.Detection) bool {
		return d.GroupKey == "src_ip="+attacker && d.EventCount >= burstLen
	}) {
		t.Errorf("%s: %d개 그룹, %v", rules[0].Name, len(res.Detections), err)
	}
}
