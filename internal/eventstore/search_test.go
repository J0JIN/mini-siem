package eventstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/search"
)

func recent() search.Scope {
	now := time.Now()
	return search.Scope{TenantID: event.DefaultTenant, From: now.Add(-time.Hour), To: now.Add(time.Hour)}
}

func mustParse(t *testing.T, query string) search.Query {
	t.Helper()
	q, err := search.Parse(query)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestNewHistogram(t *testing.T) {
	from := time.Date(2026, 12, 23, 9, 7, 3, 5e6, time.UTC)
	at := func(s string) time.Time {
		got, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, tt := range []struct {
		length        time.Duration
		seconds       int64
		buckets       int
		first, latest time.Time
	}{
		{time.Millisecond, 1, 1, at("2026-12-23T09:07:03Z"), at("2026-12-23T09:07:03Z")},
		{995 * time.Millisecond, 1, 1, at("2026-12-23T09:07:03Z"), at("2026-12-23T09:07:03Z")}, // 끝은 포함하지 않는다.
		{996 * time.Millisecond, 1, 2, at("2026-12-23T09:07:03Z"), at("2026-12-23T09:07:04Z")},
		{2 * time.Minute, 1, 121, at("2026-12-23T09:07:03Z"), at("2026-12-23T09:09:03Z")},
		{2*time.Minute + time.Millisecond, 5, 25, at("2026-12-23T09:07:00Z"), at("2026-12-23T09:09:00Z")},
		{time.Hour, 30, 121, at("2026-12-23T09:07:00Z"), at("2026-12-23T10:07:00Z")},
		{event.Retention, 21600, 121, at("2026-12-23T06:00:00Z"), at("2027-01-22T06:00:00Z")},
	} {
		h := newHistogram(from, from.Add(tt.length), time.Second)
		if n := len(h.Buckets); h.IntervalSeconds != tt.seconds || n != tt.buckets || n > maxHistogramBuckets ||
			!h.Buckets[0].Start.Equal(tt.first) || !h.Buckets[n-1].Start.Equal(tt.latest) {
			t.Errorf("%s: %d초 %d개 %v~%v", tt.length, h.IntervalSeconds, n, h.Buckets[0].Start, h.Buckets[n-1].Start)
		}
	}
}

// 분 단위 집계를 쓰는 그래프는 간격이 1분보다 짧아지지 않고, 분에 맞춘 30일도 상한 안에 든다.
func TestNewHistogramMinutes(t *testing.T) {
	from := time.Date(2026, 12, 23, 5, 59, 0, 0, time.UTC)
	for length, want := range map[time.Duration][2]int64{
		time.Minute: {60, 1}, 2 * time.Hour: {60, 120}, 2*time.Hour + time.Minute: {300, 25}, event.Retention + time.Minute: {21600, 121},
	} {
		if h := newHistogram(from, from.Add(length), time.Minute); h.IntervalSeconds != want[0] || int64(len(h.Buckets)) != want[1] {
			t.Errorf("%s: %d초 %d개, want %v", length, h.IntervalSeconds, len(h.Buckets), want)
		}
	}
}

// 검색 한 번이 실행하는 모든 쿼리에 서버 쪽 상한이 걸리고, 건수도 text index로 구해야 한다.
func TestSearchLimits(t *testing.T) {
	store, conn, ctx := openStore(t)
	ev := parse(t, `"attributes":{}`)
	if _, err := store.Insert(ctx, []event.Event{ev}); err != nil {
		t.Fatal(err)
	}
	// 검색 한 번이 여러 쿼리를 실행하므로 query_id를 정하면 앞 쿼리와 겹쳐 실패할 수 있다.
	tagged := storeWith(t, ctx, conn, clickhouse.Settings{"log_comment": "search"})
	if res, err := tagged.Search(ctx, mustParse(t, "m"), recent(), search.Page{Size: 1}); err != nil || len(res.Events) != 1 {
		t.Fatalf("Search = %+v, %v", res, err)
	}
	if _, err := tagged.Event(ctx, ev.ID, recent()); err != nil {
		t.Fatal(err)
	}
	clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS query_log")
	if got := count(t, ctx, conn, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish'
		AND current_database = currentDatabase() AND log_comment = 'search' AND Settings['max_execution_time'] = ? AND Settings['max_memory_usage'] = ? AND Settings['max_result_bytes'] = ?
		AND Settings['max_bytes_before_external_group_by'] = ?`, fmt.Sprint(maxSearchSeconds),
		fmt.Sprint(maxSearchMemory), fmt.Sprint(maxResultBytes), fmt.Sprint(maxGroupMemory)); got != 3 {
		t.Errorf("상한이 적용된 쿼리 = %d, want 3", got)
	}

	// 연결 설정이 달라도 대소문자를 무시하고 건수와 분포가 맞아야 한다.
	for _, settings := range []clickhouse.Settings{
		{"use_skip_indexes": 0},
		{"ignore_data_skipping_indices": "message_text"},
		{"force_grouping_standard_compatibility": 0},
		{"group_by_use_nulls": 1},
		{"compatibility": "24.8"},
		{"compatibility": "24.8", "ignore_data_skipping_indices": "message_text"},
	} {
		res, err := storeWith(t, ctx, conn, settings).
			Search(ctx, mustParse(t, "M"), recent(), search.Page{Size: 1})
		if err != nil || res.Total != 1 || len(res.Events) != 1 || len(res.Facets.SourceType) != 1 || res.Facets.SourceType[0].Value != "auth" {
			t.Errorf("%v: total %d, %d건, %v, %v", settings, res.Total, len(res.Events), res.Facets, err)
		}
	}

	where, err := search.CompileFilter(mustParse(t, "m").Filter, recent())
	if err != nil {
		t.Fatal(err)
	}
	sql, args := summaryQuery(where, newHistogram(recent().From, recent().To, time.Second))
	var plan []string
	if err := conn.QueryRow(ctx, "SELECT groupArray(explain) FROM (EXPLAIN indexes = 1 "+sql+")", args...).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "message_text") {
		t.Errorf("건수 쿼리가 text index를 쓰지 않는다:\n%s", strings.Join(plan, "\n"))
	}
}

// fakeEvents는 건수를 구하는 데 필요한 컬럼만 있는 events를 만든다.
func fakeEvents(t *testing.T, ctx context.Context, conn driver.Conn, action, from string) {
	t.Helper()
	clickhousetest.Exec(t, ctx, conn, `CREATE VIEW events AS SELECT 'default' AS tenant_id, now64(3, 'UTC') AS timestamp,
		toUInt8(1) AS severity, 'x' AS source_type, `+action+` AS action FROM `+from)
}

// 끝나지 않는 검색도 취소와 기한에 맞춰 반환하고, 서버의 쿼리도 멈춘다.
func TestSearchStops(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fakeEvents(t, ctx, conn, "'x'", "system.numbers")
	store := New(conn)
	running := func(queryID string) bool {
		return count(t, ctx, conn, "SELECT count() FROM system.processes WHERE query_id = ?", queryID) > 0
	}
	waitFor := func(what string, done func() bool) {
		t.Helper()
		for !done() {
			select {
			case <-ctx.Done():
				t.Fatalf("%s 기다리다 끝났다", what)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		queryID := fmt.Sprintf("minisiem-test-stop-%d", time.Now().UnixNano())
		short, stop := context.WithCancel(ctx)
		if want == context.DeadlineExceeded {
			short, stop = context.WithTimeout(ctx, 2*time.Second)
		}
		result := make(chan error, 1)
		go func() {
			_, err := store.Search(clickhouse.Context(short, clickhouse.WithQueryID(queryID)), search.Query{}, recent(), search.Page{Size: 1})
			result <- err
		}()
		if want == context.Canceled {
			waitFor("쿼리가 시작하기를", func() bool { return running(queryID) })
			stop()
		}
		if err := <-result; !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
		stop()
		waitFor("서버의 쿼리가 멈추기를", func() bool { return !running(queryID) })
		clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS query_log")
		// 서버의 실행 시간 상한(159)으로 끝났다면 취소가 전달되지 않은 것이다.
		if got := count(t, ctx, conn, `SELECT count() FROM system.query_log
			WHERE query_id = ? AND type = 'ExceptionWhileProcessing' AND exception_code = 159`, queryID); got != 0 {
			t.Errorf("%v: 서버가 실행 시간 상한까지 실행했다", want)
		}
	}
}

func TestSearchMemoryLimit(t *testing.T) {
	conn := clickhousetest.Open(t)
	// 상한의 세 배인 배열을 만든다.
	fakeEvents(t, t.Context(), conn, "toString(length(range(toUInt64(100000000 + number))))", "numbers(1)")
	_, err := New(conn).Search(t.Context(), search.Query{}, recent(), search.Page{Size: 1})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Errorf("err = %v", err)
	}
}

// 큰 이벤트가 많으면 오류를 주고, 페이지를 줄이면 읽을 수 있다.
func TestSearchResultTooLarge(t *testing.T) {
	store, conn, ctx := openStore(t)
	clickhousetest.Exec(t, ctx, conn, `INSERT INTO events (id, tenant_id, timestamp, message)
		SELECT generateUUIDv4(), 'default', now64(3), repeat('x', 200000) FROM numbers(200)`)
	// 연결 설정이 break여도 잘린 결과를 성공으로 돌려주지 않는다.
	breaking := storeWith(t, ctx, conn, clickhouse.Settings{
		"result_overflow_mode": "break", "timeout_overflow_mode": "break", "log_comment": "overflow"})
	for _, s := range []*Store{store, breaking} {
		if res, err := s.Search(ctx, search.Query{}, recent(), search.Page{Size: 1000}); !errors.Is(err, ErrResultTooLarge) {
			t.Errorf("%d건, err = %v", len(res.Events), err)
		}
	}
	clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS query_log")
	var queries, broken uint64
	if err := conn.QueryRow(ctx, `SELECT count(), countIf(has(mapValues(Settings), 'break')) FROM system.query_log
		WHERE type != 'QueryStart' AND current_database = currentDatabase() AND log_comment = 'overflow'`).Scan(&queries, &broken); err != nil || queries != 2 || broken != 0 {
		t.Errorf("쿼리 %d개 중 break %d개, %v", queries, broken, err)
	}
	if res, err := store.Search(ctx, search.Query{}, recent(), search.Page{Size: 100}); err != nil || len(res.Events) != 100 || res.Next == nil {
		t.Errorf("%d건, %v", len(res.Events), err)
	}
}

func TestSearchError(t *testing.T) {
	const secret = "secret 10.1.2.3"
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tt := range []struct {
		ctx  context.Context
		err  error
		want error
	}{
		{t.Context(), &clickhouse.Exception{Code: 159, Message: secret}, ErrTimeout},
		{t.Context(), fmt.Errorf("read: %w", &clickhouse.Exception{Code: 241, Message: secret}), ErrMemoryLimit},
		{t.Context(), &clickhouse.Exception{Code: 396, Message: secret}, ErrResultTooLarge},
		{expired, &clickhouse.Exception{Code: 394, Message: secret}, context.Canceled},
		{t.Context(), ErrNotFound, ErrNotFound},
	} {
		if got := searchError(tt.ctx, tt.err); got != tt.want {
			t.Errorf("searchError(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
	if got := searchError(t.Context(), &clickhouse.Exception{Code: 47, Message: secret}).Error(); got != "clickhouse:47" {
		t.Errorf("searchError = %s", got)
	}
}

func TestEvents(t *testing.T) {
	store, conn, ctx := openStore(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	insert := func(n int, tenant string, offset time.Duration, host string) {
		t.Helper()
		clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, ingested_at, host)
			SELECT '%s', '%s', fromUnixTimestamp64Milli(%d), now64(3), '%s'`, id(n), tenant, base.Add(offset).UnixMilli(), host))
	}
	insert(1, "default", 0, "from")
	insert(2, "default", time.Second-time.Millisecond, "last")
	insert(3, "default", time.Second, "to")
	insert(4, "default", -time.Millisecond, "before")
	insert(5, "other", 0, "other")
	insert(6, "default", 0, "same time")
	insert(7, "default", 0, "older") // id만 같은 다른 이벤트
	insert(7, "default", 2*time.Millisecond, "newer")
	insert(8, "default", 0, "not asked")
	scope := search.Scope{TenantID: "default", From: base, To: base.Add(time.Second)}
	got, err := store.Events(ctx, []string{id(6), id(1), id(2), id(3), id(4), id(5), id(7), id(9)}, scope)
	var hosts []string
	for _, ev := range got {
		hosts = append(hosts, ev.Host)
	}
	if err != nil || !slices.Equal(hosts, []string{"last", "newer", "same time", "from"}) {
		t.Errorf("%q, %v", hosts, err)
	}

	// tenant만 다르고 나머지는 모두 같은 이벤트가 있어도 섞이지 않는다.
	clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, ingested_at)
		SELECT toUUID('00000000-0000-4000-8000-' || leftPad(toString(50 + number), 12, '0')), arrayJoin(['another', 'default', 'other']),
			fromUnixTimestamp64Milli(%d), toDateTime64('2026-01-01 00:00:00', 3, 'UTC') FROM numbers(20)`, base.UnixMilli()))
	var shared []string
	for n := range 20 {
		shared = append(shared, id(50+n))
	}
	got, err = store.Events(ctx, shared, scope)
	if err != nil || len(got) != 20 || slices.ContainsFunc(got, func(ev event.Event) bool { return ev.TenantID != "default" }) {
		t.Errorf("%d건, %v", len(got), err)
	}

	clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, message)
		SELECT toUUID('00000000-0000-4000-8000-' || leftPad(toString(100 + number), 12, '0')), 'default', fromUnixTimestamp64Milli(%d), repeat('x', 400000) FROM numbers(100) SETTINGS max_memory_usage = 536870912`, base.UnixMilli()))
	var large []string
	for n := range 100 {
		large = append(large, id(100+n))
	}
	if got, err := store.Events(ctx, large, scope); !errors.Is(err, ErrResultTooLarge) || got != nil {
		t.Errorf("%d건, err = %v", len(got), err)
	}
	if _, err := store.Events(ctx, large, search.Scope{TenantID: "default"}); !errors.Is(err, search.ErrTimeRange) {
		t.Errorf("err = %v", err)
	}
}

// OR와 NOT이 있어도 전체 건수, 히스토그램, 분포, 목록의 모든 페이지, 집계, 규칙의 평가가 같은 이벤트를 센다.
// 다른 tenant와 조회 기간 밖의 이벤트는 어느 쪽에도 들어가지 않는다.
func TestBooleanSearchAgrees(t *testing.T) {
	store, conn, ctx := openStore(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	// host는 a, b, c가 20건씩, IP는 짝수 번째에만 있고, message의 Failed는 4건마다 하나다. 시각은 5건씩 같다.
	clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, source_type, severity, host, src_ip, message)
		SELECT toUUID('00000000-0000-4000-8000-' || leftPad(toString(number), 12, '0')), scope.1, fromUnixTimestamp64Milli(%d + intDiv(number, 5) * 1000 + scope.2),
			'auth', 3, ['a', 'b', 'c'][number %% 3 + 1], if(number %% 2 = 0, toIPv6('10.0.0.8'), NULL), if(number %% 4 = 0, 'Login Failed', 'ok')
		FROM numbers(60) ARRAY JOIN [('default', 0), ('other', 0), ('default', -60000), ('default', 60000)] AS scope`, base.UnixMilli()))
	scope := search.Scope{TenantID: "default", From: base, To: base.Add(time.Minute)}
	for query, want := range map[string]int{
		"host=a OR host=b":                      40,
		"NOT src_ip=10.0.0.8":                   30,
		"host=a OR failed":                      30,
		"NOT (host=a OR FAILED)":                30,
		"failed (host=a OR host=b)":             10,
		"host=a src_ip=10.0.0.8 OR NOT host!=b": 30,
	} {
		for _, order := range []string{"desc", "asc"} {
			q := mustParse(t, query+" | sort timestamp "+order)
			seen := map[string]bool{}
			page := search.Page{Size: 7}
			for {
				res, err := store.Search(ctx, q, scope, page)
				if err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				buckets := 0
				for _, b := range res.Histogram.Buckets {
					buckets += int(b.Count)
				}
				if res.Total != uint64(want) || buckets != want || len(res.Facets.SourceType) != 1 || res.Facets.SourceType[0].Count != uint64(want) {
					t.Errorf("%s: 전체 %d, 히스토그램 %d, 분포 %+v, want %d", query, res.Total, buckets, res.Facets.SourceType, want)
				}
				for _, ev := range res.Events {
					if seen[ev.ID] || ev.TenantID != "default" || ev.Timestamp.Before(scope.From) || !ev.Timestamp.Before(scope.To) {
						t.Errorf("%s: 겹치거나 범위를 벗어난 이벤트 %+v", query, ev)
					}
					seen[ev.ID] = true
				}
				if res.Next == nil {
					break
				}
				page.After = res.Next
			}
			if len(seen) != want {
				t.Errorf("%s %s: 목록 %d건, want %d", query, order, len(seen), want)
			}
		}
		groups, err := store.Search(ctx, mustParse(t, query+" | stats count by host"), scope, search.Page{Size: 10})
		sum := 0
		for _, g := range groups.Groups {
			sum += int(g.Count)
		}
		if err != nil || sum != want {
			t.Errorf("%s: 집계 %d, %v, want %d", query, sum, err, want)
		}
		sum = 0
		for _, g := range match(t, ctx, store, query, "host", scope, 1, 10) {
			sum += int(g.EventCount)
		}
		if whole := match(t, ctx, store, query, "", scope, 1, 10); sum != want || len(whole) != 1 || whole[0].EventCount != uint64(want) {
			t.Errorf("%s: 그룹 %d, 전체 %+v, want %d", query, sum, whole, want)
		}
	}
	// 그룹 값이 있어야 한다는 조건도 식 전체에 붙는다.
	if got := match(t, ctx, store, "host=a OR host=b", "src_ip", scope, 1, 10); len(got) != 1 || got[0].EventCount != 20 {
		t.Errorf("src_ip로 묶음 = %+v", got)
	}
}
