package eventstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	migrations "minisiem/migrations/clickhouse"
)

func parse(t *testing.T, fields string) event.Event {
	t.Helper()
	now := time.Now()
	ev, err := event.Parse(fmt.Appendf(nil, `{"timestamp":%q,"source_type":"auth","source":"test","severity":1,"message":"m",%s}`,
		now.Format(time.RFC3339Nano), fields), now)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func openStore(t *testing.T) (*Store, driver.Conn, context.Context) {
	t.Helper()
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return New(conn), conn, ctx
}

func count(t *testing.T, ctx context.Context, conn driver.Conn, query string, args ...any) (n uint64) {
	t.Helper()
	if err := conn.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 두 insert 방식 모두 모든 필드를 그대로 저장하고, 의도한 방식으로 실행되어야 한다.
func TestInsert(t *testing.T) {
	store, conn, ctx := openStore(t)
	for _, tt := range []struct {
		name  string
		total int
		async uint64
	}{
		{"async", asyncBelowEvents - 1, 1},
		{"batch", asyncBelowEvents, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			full := parse(t, `"host":"h","category":"c","action":"a","src_ip":"10.0.0.1","dst_ip":"2001:db8::1","username":"u",
				"process_name":"p","event_code":"4625","tags":["b","a","한글"],
				"attributes":{"dates":["2026-02-30","2026-01-01 00:00:00"],"geo":{"country":"KR"},"n":18446744073709551615}`)
			full.Severity, full.IngestedAt = 5, full.IngestedAt.Add(time.Second) // 다른 컬럼과 바뀌면 드러나게 한다.
			empty := parse(t, `"src_ip":""`)
			events := []event.Event{full, empty}
			for len(events) < tt.total {
				events = append(events, parse(t, `"attributes":{}`))
			}
			if stored, err := store.Insert(ctx, events); stored != tt.total || err != nil {
				t.Fatalf("Insert = %d, %v", stored, err)
			}

			for _, want := range events[:2] {
				got := event.Event{AttributesOverhead: want.AttributesOverhead}
				var src, dst *netip.Addr
				var attributes, raw string
				if err := conn.QueryRow(ctx, `SELECT toString(id), tenant_id, timestamp, ingested_at, source_type, source, host,
					severity, category, action, message, src_ip, dst_ip, username, process_name, event_code, tags,
					toString(attributes), raw FROM events WHERE id = ?`, want.ID).
					Scan(&got.ID, &got.TenantID, &got.Timestamp, &got.IngestedAt, &got.SourceType, &got.Source, &got.Host,
						&got.Severity, &got.Category, &got.Action, &got.Message, &src, &dst, &got.Username, &got.ProcessName,
						&got.EventCode, &got.Tags, &attributes, &raw); err != nil {
					t.Fatal(err)
				}
				if src != nil {
					got.SrcIP = src.Unmap()
				}
				if dst != nil {
					got.DstIP = dst.Unmap()
				}
				got.Attributes, got.Raw = json.RawMessage(attributes), json.RawMessage(raw)
				if (src == nil) != !want.SrcIP.IsValid() || (dst == nil) != !want.DstIP.IsValid() {
					t.Errorf("src_ip = %v, dst_ip = %v", src, dst)
				}
				if g, w := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); g != w {
					t.Errorf("event =\n%s\nwant\n%s", g, w)
				}
			}

			clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS asynchronous_insert_log")
			if got := count(t, ctx, conn, `SELECT count() FROM system.asynchronous_insert_log
				WHERE database = currentDatabase() AND table = 'events' AND status = 'Ok' AND rows = ?`, tt.total); got != tt.async {
				t.Errorf("async inserts = %d, want %d", got, tt.async)
			}
		})
	}
}

// 뒤쪽 batch가 실패하면 앞쪽 batch의 건수와 오류를 함께 반환한다.
func TestInsertPartial(t *testing.T) {
	store, conn, ctx := openStore(t)
	events := slices.Repeat([]event.Event{parse(t, `"attributes":{}`)}, event.MaxBulkEvents+2)
	events[event.MaxBulkEvents].Attributes = []byte(`{"secret":1,"secret":2}`)
	stored, err := store.Insert(ctx, events)
	if stored != event.MaxBulkEvents || !errors.Is(err, ErrRejected) || strings.Contains(err.Error(), "secret") {
		t.Errorf("Insert = %d, %v", stored, err)
	}
	for _, query := range []string{"SELECT count() FROM events", "SELECT sum(events) FROM events_per_minute"} {
		if got := count(t, ctx, conn, query); got != event.MaxBulkEvents {
			t.Errorf("%s = %d, want %d", query, got, event.MaxBulkEvents)
		}
	}
}

// 서버가 묶은 요청 중 하나가 실패해도 각 요청은 자기 이벤트의 저장 결과를 받아야 한다.
func TestInsertConcurrentAsync(t *testing.T) {
	store, conn, ctx := openStore(t)
	manyDays := make([]event.Event, 101) // 한 번에 쓸 수 있는 partition은 100개라 묶은 뒤에 실패한다.
	for i := range manyDays {
		manyDays[i] = parse(t, `"attributes":{}`)
		manyDays[i].Timestamp = manyDays[i].Timestamp.AddDate(0, 0, -i)
	}
	badJSON := parse(t, `"attributes":{}`)
	badJSON.Attributes = []byte(`{"secret":1,"secret":2}`)

	for _, tt := range []struct {
		name     string
		bad      []event.Event
		rejected bool
	}{
		{"값 오류", []event.Event{badJSON}, true},
		{"쓰기 오류", manyDays, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := make([][]event.Event, 8)
			for i := range requests {
				requests[i] = []event.Event{parse(t, `"attributes":{}`)}
			}
			requests[3] = tt.bad
			errs := make([]error, len(requests))
			var wg sync.WaitGroup
			for i := range requests {
				wg.Go(func() { _, errs[i] = store.Insert(ctx, requests[i]) })
			}
			wg.Wait()

			for i, err := range errs {
				if i == 3 {
					if err == nil || errors.Is(err, ErrRejected) != tt.rejected {
						t.Errorf("실패할 요청의 err = %v", err)
					}
				} else if tt.rejected && err != nil {
					t.Errorf("다른 요청의 값 오류가 번졌다: %v", err)
				}
				var want uint64
				if err == nil {
					want = 1
				}
				if got := count(t, ctx, conn, "SELECT count() FROM events WHERE id = ?", requests[i][0].ID); got != want {
					t.Errorf("요청 %d: 저장 %d건, err %v", i, got, err)
				}
			}
		})
	}
}

// 집계 쓰기만 실패해도 events에는 남을 수 있으므로 ErrRejected로 알리면 안 된다.
func TestInsertViewFailure(t *testing.T) {
	store, conn, ctx := openStore(t)
	clickhousetest.Exec(t, ctx, conn, "ALTER TABLE events_per_minute ADD CONSTRAINT fail CHECK severity > 1")
	stored, err := store.Insert(ctx, []event.Event{parse(t, `"attributes":{}`)})
	if stored != 0 || err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("Insert = %d, %v", stored, err)
	}
	t.Logf("err %v: events %d건, 집계 %d건", err, count(t, ctx, conn, "SELECT count() FROM events"),
		count(t, ctx, conn, "SELECT sum(events) FROM events_per_minute"))
}

// async insert의 flush를 기다리는 중에도 취소와 제한 시간에 맞춰 반환한다.
func TestInsertStops(t *testing.T) {
	store, conn, ctx := openStore(t)
	if err := conn.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	const wait = 30 * time.Millisecond // 서버가 묶음을 기다리는 최소 시간인 50ms보다 짧다.
	for _, want := range []error{context.DeadlineExceeded, context.Canceled} {
		short, cancel := context.WithCancel(ctx)
		if want == context.DeadlineExceeded {
			short, cancel = context.WithTimeout(ctx, wait)
		} else {
			time.AfterFunc(wait, cancel)
		}
		start := time.Now()
		stored, err := store.Insert(short, []event.Event{parse(t, `"attributes":{}`)})
		cancel()
		if elapsed := time.Since(start); stored != 0 || !errors.Is(err, want) || elapsed > time.Second {
			t.Errorf("Insert = %d, %v (%s), want %v", stored, err, elapsed, want)
		}
	}
}

// 연결은 받지만 응답하지 않는 서버에서도 끝나고, 오류에 주소가 없어야 한다.
func TestInsertUnresponsiveServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{listener.Addr().String()}, DialTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	stored, err := New(conn).Insert(t.Context(), []event.Event{parse(t, `"attributes":{}`)})
	if stored != 0 || err == nil || err.Error() != "insert events: timeout" {
		t.Errorf("Insert = %d, %v", stored, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := New(conn).Insert(ctx, []event.Event{parse(t, `"attributes":{}`)}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want DeadlineExceeded", err)
	}
}

func TestSafeError(t *testing.T) {
	const secret = "secret 10.1.2.3"
	for _, tt := range []struct {
		err  error
		want string
	}{
		{&clickhouse.Exception{Code: 117, Message: secret}, ErrRejected.Error()},
		{fmt.Errorf("send: %w", &clickhouse.Exception{Code: 252, Message: secret}), "clickhouse:252"},
		{&net.OpError{Op: "dial", Err: errors.New(secret)}, "connect"},
	} {
		got := safeError(t.Context(), tt.err)
		var exception *clickhouse.Exception
		if got.Error() != tt.want || errors.As(got, &exception) {
			t.Errorf("safeError(%v) = %v, want %s", tt.err, got, tt.want)
		}
	}
}

func TestBatchLen(t *testing.T) {
	// 1,300바이트 키 아래에 값이 200개면 3KB 이벤트가 path 약 260KB로 펼쳐진다.
	var leaves strings.Builder
	for i := range 199 {
		fmt.Fprintf(&leaves, `"%d":1,`, i)
	}
	longKey := parse(t, `"attributes":{"`+strings.Repeat("k", 1300)+`":{`+leaves.String()+`"z":1}}`)
	objects := parse(t, `"attributes":{"a":[{}`+strings.Repeat(`,{"x":1}`, 20_000)+`]}`)
	small := parse(t, `"attributes":{}`)
	for _, tt := range []struct {
		name     string
		events   []event.Event
		min, max int
	}{
		{"건수 한도 안", slices.Repeat([]event.Event{small}, event.MaxBulkEvents), event.MaxBulkEvents, event.MaxBulkEvents},
		{"건수 한도 초과", slices.Repeat([]event.Event{small}, event.MaxBulkEvents+1), event.MaxBulkEvents, event.MaxBulkEvents},
		{"긴 키", slices.Repeat([]event.Event{longKey}, 1000), 100, 130},
		{"객체 배열", []event.Event{small, objects, small}, 1, 1},
		{"한도를 혼자 넘는 이벤트", []event.Event{objects, small}, 1, 1},
	} {
		if got := batchLen(tt.events); got < tt.min || got > tt.max {
			t.Errorf("%s: %d, want %d~%d", tt.name, got, tt.min, tt.max)
		}
	}
}
