package clickhouse

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/event"
)

// 실제 서버에 임시 database를 만들어 검증한다. CLICKHOUSE_DSN이 없으면 건너뛴다.
func TestMigrate(t *testing.T) {
	dsn := os.Getenv("CLICKHOUSE_DSN")
	if dsn == "" {
		t.Skip("CLICKHOUSE_DSN is not set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	conn := openTestDB(t, dsn)

	all := []string{"0001_events.sql", "0002_events_per_minute.sql", "0003_events_per_minute_mv.sql"}
	expect := func(step string, got []string, err error, want []string) {
		t.Helper()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: applied %v, err %v; want %v", step, got, err, want)
		}
	}

	// 두 번째 파일에서 실패하면 첫 파일만 기록되고, 재실행은 나머지만 적용한다.
	first, err := files.ReadFile(all[0])
	if err != nil {
		t.Fatal(err)
	}
	applied, err := migrate(ctx, conn, fstest.MapFS{
		all[0]: {Data: first},
		all[1]: {Data: []byte("CREATE TABLE broken")},
	})
	if err == nil || !slices.Equal(applied, all[:1]) {
		t.Fatalf("broken migration: applied %v, err %v", applied, err)
	}
	applied, err = Migrate(ctx, conn)
	expect("after failure", applied, err, all[1:])

	// DDL은 성공했지만 이력을 기록하지 못한 상태에서도 복구된다.
	exec(t, ctx, conn, "TRUNCATE TABLE schema_migrations")
	applied, err = Migrate(ctx, conn)
	expect("lost history", applied, err, all)
	applied, err = Migrate(ctx, conn)
	expect("rerun", applied, err, nil)

	checkSchema(t, ctx, conn)
	checkEvents(t, ctx, conn)
}

func checkSchema(t *testing.T, ctx context.Context, conn driver.Conn) {
	days := int(event.Retention / (24 * time.Hour))
	for _, tt := range []struct{ table, partition, order, ttl string }{
		{"events", "toYYYYMMDD(timestamp)", "tenant_id, toDate(timestamp), source_type, timestamp, id",
			fmt.Sprintf("TTL timestamp + toIntervalDay(%d) ", days)},
		{"events_per_minute", "toYYYYMMDD(minute)", "tenant_id, minute, source_type, severity",
			fmt.Sprintf("TTL minute + toIntervalDay(%d) ", days)},
	} {
		var partition, order, engine string
		if err := conn.QueryRow(ctx, `SELECT partition_key, sorting_key, engine_full FROM system.tables
			WHERE database = currentDatabase() AND name = ?`, tt.table).Scan(&partition, &order, &engine); err != nil {
			t.Fatal(err)
		}
		if partition != tt.partition || order != tt.order || !strings.Contains(engine, tt.ttl) {
			t.Errorf("%s: partition %q, order %q, engine %q", tt.table, partition, order, engine)
		}
	}
}

func checkEvents(t *testing.T, ctx context.Context, conn driver.Conn) {
	now := time.Now()
	minute := now.UTC().Add(-time.Hour).Truncate(time.Minute)
	parse := func(offset time.Duration, severity int, rest string) event.Event {
		t.Helper()
		ev, err := event.Parse(fmt.Appendf(nil, `{"timestamp":%q,"source_type":"auth","source":"test","severity":%d,%s}`,
			minute.Add(offset).Format(time.RFC3339Nano), severity, rest), now)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	login := parse(1234*time.Millisecond, 3, `"message":"Login FAILED for root","src_ip":"10.0.0.1","dst_ip":"2001:db8::1",
		"username":"root","tags":["a","b"],"attributes":{"port":22,"geo":{"country":"KR"}}`)
	if err := insert(ctx, conn, login, parse(2*time.Second, 3, `"message":"로그인 성공"`)); err != nil {
		t.Fatal(err)
	}
	// 같은 키가 다른 part에 있어도 합산되어야 한다.
	if err := insert(ctx, conn,
		parse(3*time.Second, 3, `"message":"logout"`),
		parse(4*time.Second, 5, `"message":"malware"`),
		parse(time.Minute, 3, `"message":"next minute"`)); err != nil {
		t.Fatal(err)
	}

	var (
		id, message, country, raw string
		ts                        time.Time
		src, dst                  *netip.Addr
		tags                      []string
	)
	if err := conn.QueryRow(ctx, `SELECT toString(id), timestamp, message, src_ip, dst_ip, tags, attributes.geo.country::String, raw
		FROM events WHERE hasAllTokens(message, 'failed LOGIN')`).
		Scan(&id, &ts, &message, &src, &dst, &tags, &country, &raw); err != nil {
		t.Fatal(err)
	}
	if id != login.ID || !ts.Equal(login.Timestamp) || message != login.Message ||
		src == nil || src.Unmap() != login.SrcIP || dst == nil || *dst != login.DstIP ||
		!slices.Equal(tags, login.Tags) || country != "KR" || raw != string(login.Raw) {
		t.Errorf("event = %s %s %q %v %v %v %q %s", id, ts, message, src, dst, tags, country, raw)
	}

	expectCount := func(want uint64, query string, args ...any) {
		t.Helper()
		var got uint64
		if err := conn.QueryRow(ctx, query, args...).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	expectCount(1, "SELECT count() FROM events WHERE hasAllTokens(message, '로그인')")
	expectCount(4, "SELECT count() FROM events WHERE src_ip IS NULL")
	perMinute := "SELECT sum(events) FROM events_per_minute WHERE minute = ? AND source_type = 'auth' AND severity = ?"
	expectCount(3, perMinute, minute, 3)
	expectCount(1, perMinute, minute, 5)
	expectCount(1, perMinute, minute.Add(time.Minute), 3)

	var plan []string
	if err := conn.QueryRow(ctx, `SELECT groupArray(explain) FROM
		(EXPLAIN indexes = 1 SELECT id FROM events WHERE hasAllTokens(message, 'malware'))`).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "message_text") {
		t.Errorf("text index is not used:\n%s", strings.Join(plan, "\n"))
	}

	// event.Parse가 통과시키는 중복 path 하나가 batch 전체를 실패시킨다. 이 설정을 켜면 첫 값만 남는다.
	dup := parse(0, 1, `"message":"dup","attributes":{"a.b":1,"a":{"b":2}}`)
	good := parse(0, 1, `"message":"good"`)
	if err := insert(ctx, conn, good, dup); err == nil {
		t.Error("duplicate JSON path was accepted")
	}
	expectCount(5, "SELECT count() FROM events")
	expectCount(5, "SELECT sum(events) FROM events_per_minute")
	skip := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"type_json_skip_duplicated_paths": 1}))
	if err := insert(skip, conn, good, dup); err != nil {
		t.Error(err)
	}
	expectCount(7, "SELECT count() FROM events")
}

func insert(ctx context.Context, conn driver.Conn, events ...event.Event) error {
	batch, err := conn.PrepareBatch(ctx, "INSERT INTO events")
	if err != nil {
		return err
	}
	defer batch.Close()
	for _, ev := range events {
		if err := batch.Append(ev.ID, ev.TenantID, ev.Timestamp, ev.IngestedAt, ev.SourceType, ev.Source, ev.Host,
			ev.Severity, ev.Category, ev.Action, ev.Message, nullableIP(ev.SrcIP), nullableIP(ev.DstIP), ev.Username,
			ev.ProcessName, ev.EventCode, ev.Tags, ev.Attributes, string(ev.Raw)); err != nil {
			return err
		}
	}
	return batch.Send()
}

func nullableIP(ip netip.Addr) *netip.Addr {
	if !ip.IsValid() {
		return nil
	}
	return &ip
}

// openTestDB는 테스트가 끝나면 삭제되는 database에 연결한다.
func openTestDB(t *testing.T, dsn string) driver.Conn {
	t.Helper()
	open := func(database string) driver.Conn {
		opts, err := clickhouse.ParseDSN(dsn)
		if err != nil {
			t.Fatal("invalid CLICKHOUSE_DSN")
		}
		opts.DialTimeout = 5 * time.Second
		opts.ReadTimeout = 30 * time.Second
		if database != "" {
			opts.Auth.Database = database
		}
		conn, err := clickhouse.Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}

	admin := open("")
	name := fmt.Sprintf("minisiem_test_%d", time.Now().UnixNano())
	exec(t, t.Context(), admin, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		// t.Context()는 Cleanup 전에 취소된다.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		exec(t, ctx, admin, "DROP DATABASE "+name)
	})
	return open(name)
}

func exec(t *testing.T, ctx context.Context, conn driver.Conn, query string) {
	t.Helper()
	if err := conn.Exec(ctx, query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}
