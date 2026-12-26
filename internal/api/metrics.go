package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
)

const (
	// slowSearch는 명세의 필드 검색 목표(p95 2초)다. 이보다 오래 걸리면 느린 검색으로 센다. 히스토그램의 경계이기도 하다.
	slowSearch = 2 * time.Second

	// recentWindow는 health의 요약과 규칙 실행 지표가 보는 구간이다. 실패한 규칙은 최대 60초 뒤에 다시 실행하므로
	// 계속 실패하는 규칙은 실행 간격이 길어도 언제나 이 안에 있다. 바꾸면 이름에 5m이 들어간 지표도 바꾼다.
	recentWindow = 5 * time.Minute

	// ruleStatsTimeout은 지표와 health가 PostgreSQL의 규칙 상태를 기다리는 시간이다. healthTimeout 안에 끝나야 한다.
	ruleStatsTimeout = time.Second

	resultOK       = "ok"
	resultCanceled = "canceled" // 클라이언트가 응답 전에 끊었다. 응답에는 code가 없다.
	resultPanic    = "panic"
	resultOther    = "other" // 아래 목록에 없는 code. 0이 아니면 목록에서 빠뜨린 것이다.
)

// label의 값은 모두 여기에 적힌 것뿐이다. 요청의 결과는 응답의 code와 같다.
var (
	ingestResults = []string{resultOK, resultCanceled, resultPanic, resultOther, "unsupported_media_type", "invalid_idempotency_key",
		"too_many_requests", "body_too_large", "body_timeout", "incomplete_body", "invalid_event", "too_many_events", "empty_request",
		"malformed_request", "all_events_rejected", "storage_failed", "storage_rejected", "storage_timeout",
		"invalid_token", "auth_store_failed"}
	// 요청은 맞는데 저장하지 못한 결과다. 429는 다시 보내라는 응답이라 넣지 않는다.
	ingestFailures = []string{"storage_failed", "storage_rejected", "storage_timeout", "auth_store_failed", resultPanic}

	searchResults = []string{resultOK, resultCanceled, resultPanic, resultOther, "unsupported_media_type", "too_many_requests",
		"body_too_large", "body_timeout", "incomplete_body", "invalid_request", "invalid_time", "invalid_time_range", "invalid_page_size",
		"invalid_query", "invalid_cursor", "search_failed", "search_timeout", "search_memory_limit", "result_too_large", "internal_error"}

	// 규칙의 결과는 실행 이력의 error_code다. clickhouse:번호는 clickhouse_error로 합친다.
	ruleResults = []string{resultOK, resultCanceled, resultPanic, resultOther, "timeout", "pool_timeout", "connect", "memory_limit",
		"result_too_large", "clickhouse_error", "invalid_rule", "record_failed"}
)

const (
	eventsStored      = "stored"
	eventsDuplicate   = "duplicate"
	eventsRejected    = "rejected"
	eventsUnconfirmed = "unconfirmed"

	slotStore    = "store"
	slotSearch   = "search"
	slotResponse = "response"
)

// metrics는 API 프로세스 하나의 지표다. 동시에 사용해도 된다.
type metrics struct {
	ingestRequests, ingestEvents, searchRequests, slotRejections counters

	searchTime                   histogram
	ingestFailures, slowSearches *recentCounter

	rules shared[metastore.RuleStats]
	// 아래는 routes가 채우고 바꾸지 않는다.
	pools []namedPool
	slots []namedSlots
}

type namedPool struct {
	name string
	pool Pinger
}

type namedSlots struct {
	name  string
	slots chan struct{}
}

func newMetrics(logger *slog.Logger, meta MetaStore) *metrics {
	return &metrics{
		ingestRequests: newCounters(ingestResults...),
		ingestEvents:   newCounters(eventsStored, eventsDuplicate, eventsRejected, eventsUnconfirmed),
		searchRequests: newCounters(searchResults...),
		slotRejections: newCounters(slotStore, slotSearch, slotResponse),
		ingestFailures: &recentCounter{start: time.Now()},
		slowSearches:   &recentCounter{start: time.Now()},
		rules: shared[metastore.RuleStats]{logger: logger, timeout: ruleStatsTimeout, call: func(ctx context.Context) (metastore.RuleStats, error) {
			stats, err := meta.RuleStats(ctx, recentWindow)
			if err != nil {
				// metastore의 오류에는 입력값, SQL, 주소가 없다.
				logger.Warn("rule stats failed", "cause", err.Error())
			}
			return stats, err
		}},
	}
}

func (m *metrics) ruleStats(ctx context.Context) (metastore.RuleStats, error) {
	ctx, cancel := context.WithTimeout(ctx, ruleStatsTimeout)
	defer cancel()
	return m.rules.get(ctx)
}

// counters는 이름마다 늘어나기만 하는 수다. 이름은 만들 때 정해지고 바뀌지 않는다.
type counters map[string]*atomic.Uint64

func newCounters(names ...string) counters {
	c := counters{}
	for _, name := range names {
		c[name] = new(atomic.Uint64)
	}
	return c
}

func (c counters) add(name string, n int) { c[name].Add(uint64(n)) }

// addResult는 목록에 없는 결과를 other로 센다.
func (c counters) addResult(result string) {
	if c[result] == nil {
		result = resultOther
	}
	c.add(result, 1)
}

// searchBounds는 search_duration_seconds의 경계다. 제한 시간에 걸린 검색은 9~9.5초라 마지막 칸에 들어간다.
var searchBounds = [...]time.Duration{100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second,
	slowSearch, 3 * time.Second, 5 * time.Second, 7500 * time.Millisecond, 10 * time.Second}

type histogram struct {
	counts [len(searchBounds) + 1]atomic.Uint64 // 마지막은 경계를 모두 넘은 수다.
	sum    atomic.Int64                         // 나노초
}

func (h *histogram) observe(d time.Duration) {
	i, _ := slices.BinarySearch(searchBounds[:], d) // 경계와 같은 값은 그 칸에 들어간다.
	h.counts[i].Add(1)
	h.sum.Add(int64(d))
}

// observeSearch는 자리를 기다린 시간부터 저장소가 응답할 때까지의 시간을 센다. 본문을 주고받는 시간은 클라이언트에 달려 있어 뺀다.
func (m *metrics) observeSearch(d time.Duration) {
	m.searchTime.observe(d)
	if d > slowSearch {
		m.slowSearches.add()
	}
}

// recentCounter는 recentWindow 안의 수를 1분 단위로 센다. 지금의 분을 포함하므로 실제 구간은 4~5분이다.
type recentCounter struct {
	start time.Time // 시스템 시각을 바꿔도 단조 시계로 센다.

	mu      sync.Mutex
	minutes [recentWindow / time.Minute]struct {
		at int64
		n  uint64
	}
}

func (c *recentCounter) add() {
	now := int64(time.Since(c.start) / time.Minute)
	c.mu.Lock()
	defer c.mu.Unlock()
	slot := &c.minutes[now%int64(len(c.minutes))]
	if slot.at != now {
		slot.at, slot.n = now, 0
	}
	slot.n++
}

func (c *recentCounter) count() (n uint64) {
	now := int64(time.Since(c.start) / time.Minute)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, slot := range c.minutes {
		if now-slot.at < int64(len(c.minutes)) {
			n += slot.n
		}
	}
	return n
}

// resultWriter는 writeError의 code를 기억한다. 응답은 바꾸지 않는다.
type resultWriter struct {
	http.ResponseWriter
	result string
}

func (w *resultWriter) WriteHeader(status int) {
	if status == statusClientClosed {
		w.result = resultCanceled
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *resultWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// countResults는 요청마다 결과 하나를 record에 넘긴다.
func countResults(record func(result string), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rw := &resultWriter{w, resultOK}
		result := resultPanic // next가 돌아오지 않았을 때의 값이다. panic은 그대로 지나간다.
		defer func() { record(result) }()
		next(rw, r)
		result = rw.result
	}
}

func (m *metrics) countIngest(next http.HandlerFunc) http.HandlerFunc {
	return countResults(func(result string) {
		m.ingestRequests.addResult(result)
		if slices.Contains(ingestFailures, result) {
			m.ingestFailures.add()
		}
	}, next)
}

// healthSummary는 최근 recentWindow의 요약이다. 규칙의 값은 PostgreSQL에서 읽지 못하면 0이 아니라 null이다.
type healthSummary struct {
	WindowSeconds    int      `json:"window_seconds"`
	IngestFailures   uint64   `json:"ingest_failures"`
	SlowSearches     uint64   `json:"slow_searches"`
	RuleRuns         *int64   `json:"rule_runs"`
	RuleFailures     *int64   `json:"rule_failures"` // canceled는 배포나 사용자가 끊은 것이라 세지 않는다.
	RuleDelaySeconds *float64 `json:"rule_delay_seconds"`
}

func (m *metrics) summary(ctx context.Context) healthSummary {
	res := healthSummary{WindowSeconds: int(recentWindow / time.Second), IngestFailures: m.ingestFailures.count(), SlowSearches: m.slowSearches.count()}
	if stats, err := m.ruleStats(ctx); err == nil {
		var runs int64
		for _, n := range stats.Runs {
			runs += n
		}
		failures, delay := runs-stats.Runs[""]-stats.Runs[resultCanceled], stats.Delay.Seconds()
		res.RuleRuns, res.RuleFailures, res.RuleDelaySeconds = &runs, &failures, &delay
	}
	return res
}

func ruleResult(errorCode string) string {
	switch {
	case errorCode == "":
		return resultOK
	case strings.HasPrefix(errorCode, "clickhouse:"):
		return "clickhouse_error"
	case slices.Contains(ruleResults, errorCode):
		return errorCode
	}
	return resultOther
}

// handler는 Prometheus 텍스트 형식으로 응답한다. ClickHouse에는 접근하지 않고 검색 자리도 쓰지 않는다.
func (m *metrics) handler(w http.ResponseWriter, r *http.Request) {
	stats, err := m.ruleStats(r.Context())
	var out exposition
	out.counters("minisiem_ingest_requests_total", "수집 요청 수. result는 응답의 code이고 성공은 ok다.", "result", m.ingestRequests)
	out.counters("minisiem_ingest_events_total", "저장을 시도했거나 검증에서 거부한 이벤트 수. unconfirmed는 저장이 확인되지 않은 것으로, 실제로는 저장됐을 수 있다.",
		"result", m.ingestEvents)
	out.counters("minisiem_search_requests_total", "이벤트 검색 요청 수. result는 응답의 code이고 성공은 ok다.", "result", m.searchRequests)

	const duration = "minisiem_search_duration_seconds"
	out.family(duration, "histogram", "이벤트 검색이 자리를 기다리고 ClickHouse에서 실행된 시간. 실행하지 않고 거부한 요청은 없다.")
	total := uint64(0)
	for i := range m.searchTime.counts {
		total += m.searchTime.counts[i].Load()
		le := "+Inf"
		if i < len(searchBounds) {
			le = formatFloat(searchBounds[i].Seconds())
		}
		out.sample(duration+"_bucket", "le", le, float64(total))
	}
	out.sample(duration+"_sum", "", "", time.Duration(m.searchTime.sum.Load()).Seconds())
	out.sample(duration+"_count", "", "", float64(total))

	out.family("minisiem_slots_in_use", "gauge", "쓰고 있는 자리. store는 저장, search는 ClickHouse에서 실행하는 검색과 규칙 평가와 근거 조회와 대시보드, response는 그 응답이다.")
	for _, s := range m.slots {
		out.sample("minisiem_slots_in_use", "slot", s.name, float64(len(s.slots)))
	}
	out.family("minisiem_slots_max", "gauge", "자리의 한도.")
	for _, s := range m.slots {
		out.sample("minisiem_slots_max", "slot", s.name, float64(cap(s.slots)))
	}
	out.counters("minisiem_slot_rejections_total", "자리가 없어 처리하지 않은 횟수. 수집 본문을 읽는 자리의 거부는 여기에 없고 minisiem_ingest_requests_total의 too_many_requests에만 있다.", "slot", m.slotRejections)

	const inUse, limit = "minisiem_db_pool_connections_in_use", "minisiem_db_pool_connections_max"
	out.family(inUse, "gauge", "이 API 프로세스의 DB 연결 풀에서 쓰고 있는 연결. 접속 중인 것을 포함한다.")
	for _, p := range m.pools {
		if n, _, ok := database.PoolUsage(p.pool); ok {
			out.sample(inUse, "db", p.name, float64(n))
		}
	}
	out.family(limit, "gauge", "이 API 프로세스의 DB 연결 풀의 한도.")
	for _, p := range m.pools {
		if _, n, ok := database.PoolUsage(p.pool); ok {
			out.sample(limit, "db", p.name, float64(n))
		}
	}

	up := 0.0
	if err == nil {
		up = 1
	}
	out.gauge("minisiem_rule_stats_up", "PostgreSQL에서 규칙의 상태를 읽었으면 1, 못 읽었으면 0. 0이면 minisiem_rule로 시작하는 다른 지표가 없다.", up)
	if err == nil {
		runs := map[string]int64{}
		for code, n := range stats.Runs {
			runs[ruleResult(code)] += n
		}
		const name = "minisiem_rule_runs_last_5m"
		out.family(name, "gauge", "최근 5분에 끝난 규칙 실행 수. 모든 worker와 수동 실행을 합친 값이며 구간이 지나면 줄어든다. result는 원인이고 성공은 ok다.")
		for _, result := range slices.Sorted(slices.Values(ruleResults)) {
			out.sample(name, "result", result, float64(runs[result]))
		}
		out.gauge("minisiem_rules_overdue", "예정 시각이 지났는데 실행이 끝나지 않은 활성 규칙 수. 실행 중인 규칙을 포함한다.", float64(stats.Overdue))
		out.gauge("minisiem_rule_max_delay_seconds", "예정 시각이 가장 오래 지난 활성 규칙의 지연. 밀린 규칙이 없으면 0이다.", stats.Delay.Seconds())
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out.Bytes())
}

// exposition은 Prometheus 텍스트 형식 0.0.4를 쓴다. 이름, 설명, label은 모두 코드의 상수라 이스케이프할 문자가 없다.
type exposition struct{ bytes.Buffer }

func (e *exposition) family(name, kind, help string) {
	fmt.Fprintf(e, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

func (e *exposition) sample(name, label, value string, v float64) {
	if label != "" {
		name += "{" + label + `="` + value + `"}`
	}
	fmt.Fprintf(e, "%s %s\n", name, formatFloat(v))
}

func (e *exposition) gauge(name, help string, v float64) {
	e.family(name, "gauge", help)
	e.sample(name, "", "", v)
}

func (e *exposition) counters(name, help, label string, c counters) {
	e.family(name, "counter", help)
	for _, value := range slices.Sorted(maps.Keys(c)) {
		e.sample(name, label, value, float64(c[value].Load()))
	}
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
