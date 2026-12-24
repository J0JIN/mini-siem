package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
)

// 실제 스키마의 TTL이 30일이 지난 이벤트와 분 집계를 partition째 지우고 나머지는 남겨야 한다.
func TestRetention(t *testing.T) {
	const day = 24 * time.Hour
	// 테스트하는 동안 UTC 자정이 지나면 만료되는 날이 바뀐다. 분 집계는 마지막 1분이 시작할 때 이미 만료되므로
	// 자정까지 2분이 남지 않았으면 지난 뒤에 시작한다.
	if left := time.Until(time.Now().Truncate(day).Add(day)); left < 2*time.Minute {
		time.Sleep(left)
	}
	now := time.Now().UTC()
	boundary := now.Add(-event.Retention).Truncate(day) // 30일 전이 든 날

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := clickhousetest.Open(t)
	if _, err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	tables := []string{"events", "events_per_minute"}
	// 저장하자마자 백그라운드에서 지워지면 저장됐는지 확인할 수 없다. 지우는 것만 잠시 멈춘다.
	for _, table := range tables {
		clickhousetest.Exec(t, ctx, conn, "SYSTEM STOP TTL MERGES "+table)
	}

	var events []event.Event
	for _, at := range []time.Time{
		boundary.Add(-10 * day),
		boundary.Add(-time.Minute), // 바로 전날의 마지막 1분
		boundary,                   // 30일이 지났지만 아래 이벤트와 같은 part에 있다.
		boundary.Add(day - time.Second),
		boundary.Add(day),
		now,
	} {
		// 수집 API는 30일이 지난 이벤트를 거부하므로 그 시각에 받은 것처럼 만들어 직접 넣는다.
		ev, err := event.Parse(fmt.Appendf(nil, `{"timestamp":%q,"source_type":"auth","source":"test","severity":1,"message":"m"}`,
			at.Format(time.RFC3339)), at)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if _, err := eventstore.New(conn).Insert(ctx, events); err != nil {
		t.Fatal(err)
	}

	partitions := func(times ...time.Time) (names []string) {
		for _, at := range times {
			names = append(names, at.Format("20060102"))
		}
		return names
	}
	expect := func(step, table, rows string, wantRows uint64, want []string) {
		t.Helper()
		var got uint64
		if err := conn.QueryRow(ctx, "SELECT "+rows+" FROM "+table).Scan(&got); err != nil {
			t.Fatal(err)
		}
		var names []string
		if err := conn.QueryRow(ctx, `SELECT arraySort(groupUniqArray(partition)) FROM system.parts
			WHERE active AND rows > 0 AND database = currentDatabase() AND table = ?`, table).Scan(&names); err != nil {
			t.Fatal(err)
		}
		if got != wantRows || !slices.Equal(names, want) {
			t.Errorf("%s %s: 이벤트 %d건, partition %v; want %d건, %v", step, table, got, names, wantRows, want)
		}
	}
	kept := partitions(boundary, boundary.Add(day), now)
	all := append(partitions(boundary.Add(-10*day), boundary.Add(-day)), kept...)
	for _, table := range tables {
		rows := map[string]string{"events": "count()", "events_per_minute": "sum(events)"}[table]
		expect("정리 전", table, rows, 6, all)
		clickhousetest.Exec(t, ctx, conn, "SYSTEM START TTL MERGES "+table)
		// 백그라운드 정리는 언제 돌지 정해져 있지 않다(merge_with_ttl_timeout 기본 4시간). 같은 TTL을 바로 적용하고 기다린다.
		clickhousetest.Exec(t, ctx, conn, "ALTER TABLE "+table+" MATERIALIZE TTL SETTINGS mutations_sync = 1")
		// ttl_only_drop_parts라 만료되지 않은 이벤트와 같은 part에 있으면 지우지 않는다. 그 part가 다른 part와 병합되면 지워진다.
		expect("정리 뒤", table, rows, 4, kept)
	}
}
