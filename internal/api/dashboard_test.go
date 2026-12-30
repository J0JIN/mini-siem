package api

import (
	"bytes"
	"context"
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
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
)

func getDashboard(handler http.Handler, query string) *httptest.ResponseRecorder {
	return do(handler, httptest.NewRequest("GET", "/api/v1/dashboard/summary?"+query, nil))
}

const dashboardQuery = "from=" + testFrom + "&to=" + testTo

func TestDashboardRequests(t *testing.T) {
	handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }), okRules())
	used := func(from, to string) string { return `{"from":"` + from + `","to":"` + to + `","events":{"total":7,` }
	for _, tt := range []struct {
		name, query string
		status      int
		want        string
	}{
		{"분에 맞음", dashboardQuery, 200, used(testFrom, testTo)},
		{"바깥쪽 분으로", "from=2026-12-23T00:00:59.999Z&to=2026-12-23T00:01:00.001Z", 200, used(testFrom, "2026-12-23T00:02:00Z")},
		{"시간대", "from=2026-12-23T09:00:00%2B09:00&to=2026-12-23T09:00:01%2B09:00", 200, used(testFrom, "2026-12-23T00:01:00Z")},
		{"최대 기간", "from=2026-11-24T00:00:30Z&to=2026-12-24T00:00:30Z", 200, used("2026-11-24T00:00:00Z", "2026-12-24T00:01:00Z")},
		{"Alert 없음", dashboardQuery, 200, `"alerts":{"open":0,"severity":[],"recent":[],"investigating_new_groups":0,"error":null}}`},
		{"기간 초과", "from=2026-11-23T23:59:59.999Z&to=" + testTo, 400, `"code":"invalid_time_range"`},
		{"빈 기간", "from=" + testFrom + "&to=" + testFrom, 400, `"code":"invalid_time_range"`},
		{"역전", "from=" + testTo + "&to=" + testFrom, 400, `"details":{"max_days":30}`},
		{"저장할 수 없는 시각", "from=0001-01-01T00:00:00Z&to=0001-01-02T00:00:00Z", 400, `"code":"invalid_time_range"`},
		{"올린 끝이 범위 밖", "from=2299-12-31T23:59:58Z&to=2299-12-31T23:59:59Z", 400, `"code":"invalid_time_range"`},
		{"조건 없음", "", 400, `"code":"invalid_time","message":"시각은 RFC 3339 형식이어야 합니다.","details":{"field":"from"}`},
		{"끝 없음", "from=" + testFrom, 400, `"details":{"field":"to"}`},
		{"잘못된 시각", "from=" + testFrom + "&to=secret-value", 400, `"details":{"field":"to"}`},
		{"모르는 이름", dashboardQuery + "&tenant_id=secret-value", 400, `"code":"invalid_request"`},
		{"되풀이", dashboardQuery + "&to=secret-value", 400, `"code":"invalid_request"`},
		{"잘못된 인코딩", dashboardQuery + ";secret-value", 400, `"code":"invalid_request"`},
	} {
		rec := getDashboard(handler, tt.query)
		if body := rec.Body.String(); rec.Code != tt.status || !strings.Contains(body, tt.want) || strings.Contains(body, "secret-value") {
			t.Errorf("%s: %d %s, want %d %s", tt.name, rec.Code, body, tt.status, tt.want)
		}
		if rec.Code == 200 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: 캐시할 수 있다", tt.name)
		}
	}
	if rec := do(handler, httptest.NewRequest("POST", "/api/v1/dashboard/summary", nil)); rec.Code != 405 || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST = %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

// PostgreSQL이 멈춰 있어도 정한 시간에 끝나고, 그동안 검색 자리를 차지하지 않는다.
func TestDashboardAlertStoreHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
			stubRules{func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }, nil})
		var wg sync.WaitGroup
		for range maxResponding {
			wg.Go(func() {
				start := time.Now()
				rec := getDashboard(handler, dashboardQuery)
				if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, `"total":7`) ||
					!strings.Contains(body, `"alerts":{"error":{"code":"alert_store_failed"`) || time.Since(start) != ruleStoreTimeout {
					t.Errorf("%d %s (%s)", rec.Code, body, time.Since(start))
				}
			})
		}
		synctest.Wait()
		start := time.Now()
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 || time.Since(start) != 0 {
			t.Errorf("검색 = %d (%s)", rec.Code, time.Since(start))
		}
		wg.Wait()
	})
}

// 두 저장소가 모두 느리고 이벤트 저장소가 기한을 무시해도 쓰기 제한 안에 응답한다. 요청 하나는 자리 하나를 쓴다.
func TestDashboardLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, searchFunc(func(context.Context) error { <-release; return nil }),
			stubRules{func(_ context.Context, name string) error {
				if name == "count alerts" {
					time.Sleep(ruleStoreTimeout - time.Millisecond)
				}
				return nil
			}, nil})
		read := func(code string) time.Duration {
			start := time.Now()
			rec := getDashboard(handler, dashboardQuery)
			if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, `"events":{"error":{"code":"`+code+`"`) || !strings.Contains(body, `"alerts":{"open":0`) {
				t.Errorf("%d %s, want %s", rec.Code, body, code)
			}
			return time.Since(start)
		}
		var wg sync.WaitGroup
		for range maxSearching {
			wg.Go(func() {
				if elapsed := read("search_timeout"); elapsed != requestTimeout+storeGrace {
					t.Errorf("%s 걸렸다", elapsed)
				}
			})
			synctest.Wait()
		}
		time.Sleep(ruleStoreTimeout)
		if elapsed := read("too_many_requests"); elapsed != ruleStoreTimeout-time.Millisecond+slotWait {
			t.Errorf("자리를 %s 기다렸다", elapsed)
		}
		if rec := postSearch(handler, searchBody(nil)); rec.Code != 429 {
			t.Errorf("검색 = %d", rec.Code)
		}
		wg.Wait()
		close(release)
		synctest.Wait()

		// 응답 자리가 없어도 Alert는 준다.
		slow, done := make(chan struct{}), make(chan struct{})
		for range maxResponding {
			go func() {
				handler.ServeHTTP(slowWriter{httptest.NewRecorder(), slow}, httptest.NewRequest("GET", "/api/v1/dashboard/summary?"+dashboardQuery, nil))
				done <- struct{}{}
			}()
			time.Sleep(ruleStoreTimeout)
		}
		if elapsed := read("too_many_requests"); elapsed != ruleStoreTimeout-time.Millisecond {
			t.Errorf("응답 자리를 %s 기다렸다", elapsed)
		}
		close(slow)
		for range maxResponding {
			<-done
		}
		if rec := getDashboard(handler, dashboardQuery); !strings.Contains(rec.Body.String(), `"total":7`) {
			t.Errorf("자리가 난 뒤 %s", rec.Body)
		}
		// 자리가 없어 읽지 않은 것은 장애로 남기지 않는다.
		if got := logs.String(); strings.Count(got, "dashboard events failed") != maxSearching || strings.Contains(got, "too_many_requests") {
			t.Errorf("로그 = %s", got)
		}
	})
}

func TestDashboardErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code string
	}{
		{eventstore.ErrTimeout, "search_timeout"},
		{eventstore.ErrPoolTimeout, "search_timeout"},
		{eventstore.ErrMemoryLimit, "search_memory_limit"},
		{errors.New("connect"), "search_failed"},
	} {
		var logs bytes.Buffer
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil,
			searchFunc(func(context.Context) error { return fmt.Errorf("read dashboard: %w", tt.err) }), okRules())
		for range maxResponding + 1 { // 실패해도 자리를 돌려준다.
			if rec := getDashboard(handler, dashboardQuery); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"events":{"error":{"code":"`+tt.code+`"`) {
				t.Errorf("%v: %d %s", tt.err, rec.Code, rec.Body)
			}
		}
		if got := logs.String(); !strings.Contains(got, `msg="dashboard events failed" request_id=`) || !strings.Contains(got, tt.err.Error()) {
			t.Errorf("로그 = %s", got)
		}
	}

	// Alert의 두 쿼리 중 하나만 실패해도 일부를 성공처럼 주지 않는다.
	for _, name := range []string{"count alerts", "list alerts"} {
		handler := newHandler(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
			stubRules{func(_ context.Context, called string) error {
				if called == name {
					return errors.New("connect")
				}
				return nil
			}, nil})
		if body := getDashboard(handler, dashboardQuery).Body.String(); !strings.Contains(body, `"alerts":{"error":{"code":"alert_store_failed"`) {
			t.Errorf("%s: %s", name, body)
		}
	}

	// 클라이언트가 끊은 것은 어느 쪽을 읽는 중이었든 장애로 남기지 않는다.
	for _, during := range []string{"events", "alerts"} {
		var logs bytes.Buffer
		ctx, cancel := context.WithCancel(t.Context())
		read := func(name string) func(context.Context) error {
			return func(ctx context.Context) error {
				if name == during {
					cancel()
				}
				return ctx.Err()
			}
		}
		handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, searchFunc(read("events")),
			stubRules{func(ctx context.Context, _ string) error { return read("alerts")(ctx) }, nil})
		req := httptest.NewRequest("GET", "/api/v1/dashboard/summary?"+dashboardQuery, nil).WithContext(ctx)
		if rec := do(handler, req); rec.Code != statusClientClosed || strings.Contains(logs.String(), "failed") {
			t.Errorf("%s: %d, 로그 = %s", during, rec.Code, logs.String())
		}
		cancel()
	}
}

// 아래부터는 실제 두 DB에서 API 전체를 확인한다.

type dashboardReply struct {
	From, To time.Time
	Events   struct {
		Total      *int
		Histogram  eventstore.Histogram
		Severity   []eventstore.FacetValue
		SourceType []eventstore.FacetValue `json:"source_type"`
		SrcIP      []eventstore.FacetValue `json:"src_ip"`
		Username   []eventstore.FacetValue
		Last15m    int        `json:"last_15m"`
		RecentFrom time.Time  `json:"last_15m_from"`
		RecentTo   time.Time  `json:"last_15m_to"`
		LastIngest *time.Time `json:"last_ingested_at"`
		Error      *partError
	}
	Alerts struct {
		Open     *int
		Severity []eventstore.FacetValue
		Recent   []alertResponse
		Error    *partError
	}
}

func mustDashboard(t *testing.T, handler http.Handler, from, to time.Time) (got dashboardReply) {
	t.Helper()
	query := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
	rec := getDashboard(handler, query.Encode())
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != 200 || err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return got
}

// 완료 조건 1, 2: 전체, 시계열, 분포가 원본과 같고 상위 목록이 검색의 결과와 같다.
func TestDashboardMatchesEvents(t *testing.T) {
	env := openRulesAPI(t)
	// 병합을 멈춰 같은 분의 집계가 여러 행으로 남게 한다.
	clickhousetest.Exec(t, env.ctx, env.conn, "SYSTEM STOP MERGES events_per_minute")
	base := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	var body bytes.Buffer
	add := func(at time.Time, change fields) {
		ev := fields{"timestamp": at.Format(time.RFC3339Nano), "source_type": "auth", "source": "s", "severity": 3, "message": "secret-value"}
		for name, value := range change {
			ev[name] = value
		}
		line, _ := json.Marshal(ev)
		body.Write(append(line, '\n'))
	}
	for _, minute := range []int{-1, 0, 1, 59, 60, 61} { // 조회할 구간의 양 끝과 그 주변의 분 경계
		at := base.Add(time.Duration(minute) * time.Minute)
		add(at, nil)
		add(at.Add(time.Minute-time.Millisecond), fields{"severity": 1, "source_type": "network"})
	}
	for i := range 78 { // 값 12개의 건수가 1부터 12까지로 모두 다르다. 나머지는 값이 없다.
		n := 0
		for sum := 0; sum <= i; sum += n {
			n++
		}
		add(base.Add(time.Duration(i)*time.Second*40), fields{"src_ip": fmt.Sprintf("10.0.0.%d", n), "username": fmt.Sprintf("user%d", n),
			"source_type": fmt.Sprintf("type%d", n), "severity": 1 + i%5})
	}
	add(base.Add(30*time.Minute), fields{"src_ip": "2001:db8::1"})
	add(base.AddDate(0, 0, -20), fields{"username": "old"})
	send := func(key string) {
		t.Helper()
		if rec := do(env, newRequest("events/bulk", "application/x-ndjson", bytes.NewReader(body.Bytes()), key)); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"rejected":0`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	send("first")
	send("first")  // 재시도라 저장되지 않는다.
	send("second") // 다른 요청이라 한 번 더 저장된다.
	clickhousetest.Exec(t, env.ctx, env.conn, "INSERT INTO events SELECT * REPLACE ('other' AS tenant_id, 5 AS severity) FROM events")
	var split bool
	var stored []int64
	if err := env.conn.QueryRow(env.ctx, `SELECT (SELECT count() > uniqExact(tenant_id, minute, source_type, severity) FROM events_per_minute),
		groupArray(toUnixTimestamp64Milli(timestamp)) FROM events WHERE tenant_id = 'default'`).Scan(&split, &stored); err != nil || !split {
		t.Fatalf("같은 키의 행이 하나뿐이라 합계를 확인하지 못한다: %v", err)
	}
	raw := func(from, to int64) (n uint64) {
		for _, at := range stored {
			if at >= from && at < to {
				n++
			}
		}
		return n
	}
	for _, tt := range []struct{ from, to, usedFrom, usedTo time.Time }{
		{base, base.Add(time.Hour), base, base.Add(time.Hour)},
		{base.Add(time.Minute - time.Millisecond), base.Add(time.Hour + time.Millisecond), base, base.Add(time.Hour + time.Minute)},
		{base.Add(time.Hour), base.Add(time.Hour + time.Millisecond), base.Add(time.Hour), base.Add(time.Hour + time.Minute)},
		{base.Add(-3 * time.Minute), base.Add(100 * time.Minute), base.Add(-3 * time.Minute), base.Add(100 * time.Minute)},
		{base.Add(2 * time.Hour), base.Add(140 * time.Minute), base.Add(2 * time.Hour), base.Add(140 * time.Minute)}, // 빈 구간
		{base.AddDate(0, 0, -29), base.AddDate(0, 0, 1), base.AddDate(0, 0, -29), base.AddDate(0, 0, 1)},
	} {
		name := tt.from.Sub(base).String() + "~" + tt.to.Sub(base).String()
		got := mustDashboard(t, env, tt.from, tt.to)
		ev := got.Events
		if ev.Error != nil || ev.Total == nil || !got.From.Equal(tt.usedFrom) || !got.To.Equal(tt.usedTo) {
			t.Fatalf("%s: %+v", name, got)
		}
		if want := raw(tt.usedFrom.UnixMilli(), tt.usedTo.UnixMilli()); uint64(*ev.Total) != want {
			t.Errorf("%s: 전체 %d, 원본 %d", name, *ev.Total, want)
		}
		if n := len(ev.Histogram.Buckets); n == 0 || n > 121 || ev.Histogram.IntervalSeconds < 60 {
			t.Errorf("%s: %d초 간격 %d개", name, ev.Histogram.IntervalSeconds, n)
		}
		var sum uint64
		for i, b := range ev.Histogram.Buckets {
			end := b.Start.Add(time.Duration(ev.Histogram.IntervalSeconds) * time.Second)
			from, to := max(b.Start.UnixMilli(), tt.usedFrom.UnixMilli()), min(end.UnixMilli(), tt.usedTo.UnixMilli())
			if want := raw(from, to); b.Count != want {
				t.Errorf("%s: 구간 %d = %d, 원본 %d", name, i, b.Count, want)
			}
			sum += b.Count
		}
		var severity uint64
		for _, v := range ev.Severity {
			severity += v.Count
		}
		if sum != uint64(*ev.Total) || severity != sum {
			t.Errorf("%s: 전체 %d, 시계열 %d, 심각도 %d", name, *ev.Total, sum, severity)
		}

		same := fields{"from": tt.usedFrom.Format(time.RFC3339Nano), "to": tt.usedTo.Format(time.RFC3339Nano)}
		found := mustSearch(t, env, same)
		if found.Total != *ev.Total || !reflect.DeepEqual(found.Facets["severity"], ev.Severity) || !reflect.DeepEqual(found.Facets["source_type"], ev.SourceType) {
			t.Errorf("%s: %+v, 검색 %+v", name, ev, found.Facets)
		}
		for field, values := range map[string][]eventstore.FacetValue{"src_ip": ev.SrcIP, "username": ev.Username} {
			same["query"] = "| stats count by " + field + " | limit 10"
			want := []eventstore.FacetValue{}
			for _, item := range mustSearch(t, env, same).Items {
				want = append(want, eventstore.FacetValue{Value: item["key"], Count: uint64(item["count"].(float64))})
			}
			if !reflect.DeepEqual(values, want) {
				t.Errorf("%s: %s = %v, 검색 %v", name, field, values, want)
			}
			// 검색과 같은 코드를 쓰므로 원본을 직접 센 값과도 비교한다.
			var direct []string
			if err := env.conn.QueryRow(env.ctx, `SELECT groupArray(concat(value, '=', toString(n))) FROM (
				SELECT replaceOne(ifNull(toString(`+field+`), '<nil>'), '::ffff:', '') AS value, count() AS n FROM events
				WHERE tenant_id = 'default' AND timestamp >= fromUnixTimestamp64Milli(?) AND timestamp < fromUnixTimestamp64Milli(?)
				GROUP BY `+field+` ORDER BY n DESC, `+field+` LIMIT 10)`, tt.usedFrom.UnixMilli(), tt.usedTo.UnixMilli()).Scan(&direct); err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, v := range values {
				got = append(got, fmt.Sprintf("%v=%d", v.Value, v.Count))
			}
			if !slices.Equal(got, direct) {
				t.Errorf("%s: %s = %v, 원본 %v", name, field, got, direct)
			}
		}
	}

	all := mustDashboard(t, env, base, base.Add(time.Hour)).Events
	if len(all.SrcIP) != 10 || len(all.SourceType) != 10 || !slices.ContainsFunc(all.SrcIP, func(v eventstore.FacetValue) bool { return v.Value == nil }) ||
		!slices.ContainsFunc(all.Username, func(v eventstore.FacetValue) bool { return v.Value == "" }) {
		t.Errorf("상위 목록 = %+v", all)
	}
	var last time.Time
	if err := env.conn.QueryRow(env.ctx, "SELECT max(ingested_at) FROM events WHERE tenant_id = 'default'").Scan(&last); err != nil || all.LastIngest == nil || !all.LastIngest.Equal(last) {
		t.Errorf("마지막 수집 %v, 원본 %v, %v", all.LastIngest, last, err)
	}
	// 최근 건수는 조회한 구간과 관계없다.
	env.ingest(t, fields{}, fields{})
	recent := mustDashboard(t, env, base, base.Add(time.Minute)).Events
	if recent.Last15m != 2 || recent.RecentTo.Sub(recent.RecentFrom) != 15*time.Minute || time.Since(recent.RecentTo) > time.Minute {
		t.Errorf("최근 15분 = %d, %v~%v", recent.Last15m, recent.RecentFrom, recent.RecentTo)
	}
	// 응답의 구간을 그대로 검색에 넣으면 같은 수다.
	if found := mustSearch(t, env, fields{"from": recent.RecentFrom.Format(time.RFC3339Nano), "to": recent.RecentTo.Format(time.RFC3339Nano)}); found.Total != recent.Last15m {
		t.Errorf("검색 %d건, 최근 15분 %d건", found.Total, recent.Last15m)
	}
}

// 완료 조건 3: 데이터가 없는 것과 한쪽 DB가 멈춘 것이 다르다.
func TestDashboardAlertsAndFailures(t *testing.T) {
	env := openRulesAPI(t)
	now := time.Now().UTC()
	from := now.Add(-time.Hour)
	empty := mustDashboard(t, env, from, now)
	if ev := empty.Events; ev.Error != nil || ev.Total == nil || *ev.Total != 0 || ev.LastIngest != nil || len(ev.Histogram.Buckets) < 60 ||
		ev.Severity == nil || ev.SourceType == nil || ev.SrcIP == nil || ev.Username == nil {
		t.Errorf("이벤트가 없을 때 = %+v", ev)
	}
	if a := empty.Alerts; a.Error != nil || a.Open == nil || *a.Open != 0 || a.Severity == nil || a.Recent == nil {
		t.Errorf("Alert가 없을 때 = %+v", a)
	}

	env.ingest(t, fields{"username": "secret-value"})
	// 조회 구간보다 오래된 Alert도 센다. 심각도 1~3이 open이고 가장 최근 것은 closed다.
	if _, err := env.pool.Exec(env.ctx, `INSERT INTO alerts (rule_id, rule_name, severity, status, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT gen_random_uuid(), 'r', 1 + n % 3, CASE WHEN n < 12 THEN 'open' WHEN n = 12 THEN 'investigating' ELSE 'closed' END, '', 1, 't', '',
			$1, $1, 1, '{}', $1::timestamptz + n * interval '1 second', $1 FROM generate_series(0, 13) n`, now.AddDate(0, 0, -40)); err != nil {
		t.Fatal(err)
	}
	want := []alertResponse{}
	for _, a := range env.alerts(t)[:recentAlerts] {
		want = append(want, newAlertResponse(a))
	}
	severity := []eventstore.FacetValue{{Value: 3.0, Count: 4}, {Value: 2.0, Count: 4}, {Value: 1.0, Count: 4}}
	good := mustDashboard(t, env, from, now)
	if a := good.Alerts; a.Error != nil || *a.Open != 12 || !reflect.DeepEqual(a.Severity, severity) || !reflect.DeepEqual(a.Recent, want) || a.Recent[0].Status != "closed" {
		t.Errorf("Alert = %+v", a)
	}

	downEvents, err := database.OpenClickHouse("clickhouse://127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer downEvents.Close()
	downAlerts, err := database.OpenPostgres(env.ctx, "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer downAlerts.Close()
	noEvents, noAlerts := env.with(eventstore.New(downEvents)), env
	noAlerts.rules = metastore.New(downAlerts)
	noAlerts = noAlerts.with(env.events)

	got := mustDashboard(t, noEvents, from, now)
	if got.Events.Total != nil || got.Events.Error == nil || got.Events.Error.Code != "search_failed" || !reflect.DeepEqual(got.Alerts, good.Alerts) {
		t.Errorf("ClickHouse 중단 = %+v", got)
	}
	got = mustDashboard(t, noAlerts, from, now)
	if got.Alerts.Open != nil || got.Alerts.Error == nil || got.Alerts.Error.Code != "alert_store_failed" || got.Events.Error != nil || *got.Events.Total != 1 {
		t.Errorf("PostgreSQL 중단 = %+v", got)
	}
	for _, handler := range []http.Handler{noEvents, noAlerts} {
		body := getDashboard(handler, url.Values{"from": {from.Format(time.RFC3339)}, "to": {from.Add(time.Minute).Format(time.RFC3339)}}.Encode()).Body.String()
		if strings.Contains(body, "secret") || strings.Contains(body, "127.0.0.1") || strings.Contains(body, "SELECT") {
			t.Errorf("노출 = %s", body)
		}
	}
	if logs := env.logs.String(); strings.Contains(logs, "secret") || strings.Contains(logs, "127.0.0.1") || strings.Contains(logs, "SELECT") ||
		!strings.Contains(logs, "dashboard events failed") || !strings.Contains(logs, "dashboard alerts failed") {
		t.Errorf("로그 = %s", logs)
	}
}
