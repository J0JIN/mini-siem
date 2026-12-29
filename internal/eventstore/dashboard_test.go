package eventstore

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/search"
)

// 최근 건수의 양 끝, 마지막 수집 시각, 쿼리의 상한을 확인한다. 나머지는 internal/api에서 원본과 비교한다.
func TestDashboard(t *testing.T) {
	store, conn, ctx := openStore(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour) // 분의 시작이라 최근 구간의 끝이 조회 구간의 끝과 같다.
	scope := search.Scope{TenantID: "default", From: now.Add(-time.Hour), To: now}
	if d, err := store.Dashboard(ctx, scope, now); err != nil || d.Total != 0 || d.Last15m != 0 || d.LastIngestedAt != nil ||
		len(d.Histogram.Buckets) != 60 || d.Severity == nil || d.SourceType == nil || d.SrcIP == nil || d.Username == nil {
		t.Errorf("데이터가 없을 때 = %+v, %v", d, err)
	}

	insert := func(tenant string, at, ingested time.Time, n int) {
		t.Helper()
		clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, ingested_at, source_type, severity)
			SELECT generateUUIDv4(), '%s', fromUnixTimestamp64Milli(%d), fromUnixTimestamp64Milli(%d), 'x', 1 FROM numbers(%d)`,
			tenant, at.UnixMilli(), ingested.UnixMilli(), n))
	}
	check := func(step string, last time.Time) {
		t.Helper()
		d, err := store.Dashboard(ctx, scope, now)
		if err != nil || d.LastIngestedAt == nil || !d.LastIngestedAt.Equal(last) {
			t.Errorf("%s: %v, %v, want %v", step, d.LastIngestedAt, err, last)
		}
	}
	for i, offset := range []time.Duration{-15*time.Minute - time.Millisecond, -15 * time.Minute, -time.Millisecond, 0} {
		insert("default", now.Add(offset), now, 1<<i)
	}
	insert("other", now.Add(-time.Minute), now, 8)
	d, err := store.Dashboard(ctx, scope, now.Add(time.Microsecond)) // 밀리초 아래는 버린다.
	if err != nil || d.Last15m != 2+4 || d.Total != 1+2+4 || !d.Last15mFrom.Equal(now.Add(-recentSpan)) || !d.Last15mTo.Equal(now) {
		t.Errorf("최근 %d건(%v~%v), 전체 %d건, %v", d.Last15m, d.Last15mFrom, d.Last15mTo, d.Total, err)
	}
	// 화면은 이 구간으로 검색을 연다. 양 끝에 든 이벤트까지 같은 수여야 한다.
	found, err := store.Search(ctx, search.Query{}, search.Scope{TenantID: "default", From: d.Last15mFrom, To: d.Last15mTo}, search.Page{Size: 1})
	if err != nil || found.Total != d.Last15m {
		t.Errorf("같은 구간의 검색 %d건, 최근 %d건, %v", found.Total, d.Last15m, err)
	}

	// 발생 시각이 과거여도 마지막에 저장된 것을 찾고, 병합하거나 다른 tenant가 뒤에 저장해도 같다.
	insert("default", now, now.Add(time.Second), 5000)
	insert("default", now.AddDate(0, 0, -20), now.Add(2*time.Second), 3)
	last := now.Add(2 * time.Second)
	check("과거 이벤트", last)
	time.Sleep(1100 * time.Millisecond) // part의 변경 시각은 초 단위다. 먼저 저장된 part가 나중에 병합돼도 결과가 같아야 한다.
	clickhousetest.Exec(t, ctx, conn, "OPTIMIZE TABLE events PARTITION ID '"+now.Format("20060102")+"' FINAL")
	check("이전 part의 병합", last)
	tagged := storeWith(t, ctx, conn, clickhouse.Settings{"log_comment": "dashboard"})
	if _, err := tagged.Dashboard(ctx, scope, now); err != nil {
		t.Fatal(err)
	}
	clickhousetest.Exec(t, ctx, conn, "OPTIMIZE TABLE events FINAL")
	check("병합 뒤", last)
	insert("other", now, now.Add(time.Minute), 1)
	check("다른 tenant", last)

	clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS query_log")
	const logged = "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND current_database = currentDatabase() AND log_comment = 'dashboard'"
	if got := count(t, ctx, conn, logged+` AND Settings['max_execution_time'] = ? AND Settings['max_memory_usage'] = ? AND Settings['max_result_bytes'] = ?
		AND Settings['max_bytes_before_external_group_by'] = ?`, fmt.Sprint(maxSearchSeconds), fmt.Sprint(maxSearchMemory),
		fmt.Sprint(maxResultBytes), fmt.Sprint(maxGroupMemory)); got != 5 {
		t.Errorf("상한이 적용된 쿼리 = %d, want 5", got)
	}
	// 이벤트 5,000건이 넘지만 마지막 part의 3건과 part 목록만 읽어야 한다.
	if got := count(t, ctx, conn, logged+" AND position(query, 'max(ingested_at)') > 0 AND read_rows < 1000"); got != 1 {
		t.Error("마지막 수집 시각을 구하려고 이벤트를 모두 읽었다")
	}

	for _, settings := range []clickhouse.Settings{
		{"force_grouping_standard_compatibility": 0}, {"group_by_use_nulls": 1}, {"compatibility": "24.8"},
	} {
		d, err := storeWith(t, ctx, conn, settings).Dashboard(ctx, scope, now)
		if err != nil || d.Total != 7 || len(d.SourceType) != 1 || d.SourceType[0] != (FacetValue{"x", 7}) ||
			len(d.SrcIP) != 1 || d.SrcIP[0] != (FacetValue{nil, 7}) || len(d.Username) != 1 || d.Username[0] != (FacetValue{"", 7}) {
			t.Errorf("%v: %+v, %v", settings, d, err)
		}
	}

	// 쿼리 하나만 실패해도 나머지를 성공처럼 주지 않는다.
	clickhousetest.Exec(t, ctx, conn, "ALTER TABLE events DROP COLUMN username")
	if d, err := store.Dashboard(ctx, scope, now); err == nil || d.Total != 0 {
		t.Errorf("상위 목록을 읽지 못했을 때 = %+v, %v", d, err)
	}
}
