// Package eventstore는 이벤트를 ClickHouse에 저장하고 검색한다.
package eventstore

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/event"
	"minisiem/internal/platform/database"
)

const (
	// 이보다 작은 batch는 서버가 다른 요청과 묶어 쓰는 async insert로 보낸다. 직접 쓰면 요청마다 part가 생긴다.
	// 초당 5,000건을 이 크기로 나누면 5번이라 ClickHouse가 권하는 insert 빈도 안에 든다.
	// 대신 묶음을 기다리느라 요청 하나의 응답은 0.1초쯤 늦어진다.
	asyncBelowEvents = 1000

	// batch 하나의 storageBytes 합이다. ClickHouse가 insert에 쓰는 메모리는 보통 이 값의 십여 배 안쪽이지만,
	// 여러 타입이 섞인 배열에서는 34배, 키가 서로 다른 작은 이벤트에서는 그 이상도 측정됐다.
	maxBatchBytes = 32 << 20

	// ClickHouse가 insert 쿼리 하나에 쓸 수 있는 메모리다. 이벤트 하나로도 수백 MiB를 쓸 수 있어
	// batch를 나누는 것만으로는 막지 못한다. 약 4.8GiB인 개발 서버의 한도에서 동시 저장 4개를 기준으로 정했다.
	maxInsertMemory = 1 << 30
)

// ErrRejected는 ClickHouse가 이벤트의 값을 저장할 수 없다는 뜻이다. 같은 이벤트로 재시도해도 실패한다.
// 큰 batch는 전송 중에 서버가 연결을 끊어, 값이 원인이어도 ErrRejected가 아니라 연결 오류로 나올 수 있다.
var ErrRejected = errors.New("event store rejected the events")

// 저장소가 제때 응답하지 않았거나 연결 풀의 자리를 얻지 못했다. 나중에 다시 시도할 수 있다.
var (
	ErrTimeout     = errors.New("timeout")
	ErrPoolTimeout = errors.New("pool_timeout")
)

// Store는 ClickHouse의 events 테이블에 이벤트를 저장한다.
type Store struct {
	conn driver.Conn
}

func New(conn driver.Conn) *Store {
	return &Store{conn: conn}
}

// Insert는 event.Parse를 통과한 이벤트를 순서대로 batch로 나눠 저장하고, 서버가 저장을 확인한 건수를 반환한다.
//
// 오류가 있으면 events[:stored]만 저장이 확인된 것이다. 오류가 ErrRejected면 나머지는 저장되지 않았다.
// 그 밖의 오류에서는 나머지 중 일부나 전부가 저장됐을 수 있어, 재시도하면 중복될 수 있다.
// clickhouse:241은 메모리 상한 초과다. 이벤트 하나가 커서 재시도해도 실패하는 경우와 서버 전체의 메모리가
// 잠시 부족한 경우를 구분할 수 없다.
// ctx가 끝나면 ctx.Err()를 감싼 오류를 반환한다. 다만 새 연결을 맺는 중에는 드라이버가 ctx를 무시해 늦어진다.
// 접속과 handshake에 연결 옵션의 DialTimeout이 따로 걸리므로 최악에는 그 두 배까지 걸린다. 오류에는 입력값이나 서버 주소를 담지 않는다.
func (s *Store) Insert(ctx context.Context, events []event.Event) (stored int, err error) {
	for stored < len(events) {
		n := batchLen(events[stored:])
		if err := s.insertBatch(ctx, events[stored:stored+n]); err != nil {
			return stored, fmt.Errorf("insert events: %w", safeError(ctx, err))
		}
		stored += n
	}
	return stored, nil
}

// eventKey는 중복을 판단하는 기준이다. id만으로 찾으면 보관 중인 이벤트를 모두 읽어야 해서 정렬 키의 값을 함께 쓴다.
type eventKey struct {
	id, sourceType string
	timestamp      int64 // Unix 밀리초
}

// WithoutDuplicates는 events에서 이미 저장됐거나 앞에 같은 이벤트가 있는 것을 뺀다. StableID인 이벤트만 확인한다.
// id가 같아도 source_type이나 timestamp가 다르면 다른 이벤트로 본다.
// 확인과 저장은 원자적이지 않아, 같은 이벤트를 동시에 보내면 둘 다 저장될 수 있다. 오류는 Insert와 같은 방식으로 바꾼다.
func (s *Store) WithoutDuplicates(ctx context.Context, events []event.Event) ([]event.Event, error) {
	candidates, err := ext.NewTable("candidates", ext.Column("id", "UUID"), ext.Column("tenant_id", "String"),
		ext.Column("source_type", "String"), ext.Column("timestamp", "DateTime64(3, 'UTC')"))
	if err != nil {
		return nil, err
	}
	seen := map[eventKey]bool{}
	for _, ev := range events {
		if !ev.StableID {
			continue
		}
		if err := candidates.Append(ev.ID, ev.TenantID, ev.SourceType, ev.Timestamp); err != nil {
			return nil, ErrRejected
		}
		seen[eventKey{ev.ID, ev.SourceType, ev.Timestamp.UnixMilli()}] = false
	}
	if len(seen) == 0 {
		return events, nil
	}

	// 정렬 키와 같은 순서의 tuple이어야 해당하는 granule만 읽는다.
	rows, err := s.conn.Query(clickhouse.Context(ctx, clickhouse.WithExternalTable(candidates)), `
		SELECT DISTINCT toString(id), source_type, toUnixTimestamp64Milli(timestamp) FROM events
		WHERE (tenant_id, toDate(timestamp), source_type, timestamp, id) IN
			(SELECT tenant_id, toDate(timestamp), source_type, timestamp, id FROM candidates)`)
	if err != nil {
		return nil, fmt.Errorf("find duplicates: %w", safeError(ctx, err))
	}
	defer rows.Close()
	for rows.Next() {
		var key eventKey
		if err := rows.Scan(&key.id, &key.sourceType, &key.timestamp); err != nil {
			return nil, fmt.Errorf("find duplicates: %w", safeError(ctx, err))
		}
		seen[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find duplicates: %w", safeError(ctx, err))
	}

	fresh := make([]event.Event, 0, len(events))
	for _, ev := range events {
		if ev.StableID {
			key := eventKey{ev.ID, ev.SourceType, ev.Timestamp.UnixMilli()}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		fresh = append(fresh, ev)
	}
	return fresh, nil
}

// batchLen은 앞에서부터 batch 하나에 담을 이벤트 수를 센다. 한도를 혼자 넘는 이벤트는 따로 보낸다.
func batchLen(events []event.Event) int {
	size := 0
	for i, ev := range events {
		size += storageBytes(ev)
		if i == event.MaxBulkEvents || i > 0 && size > maxBatchBytes {
			return i
		}
	}
	return len(events)
}

// storageBytes는 이벤트가 insert에서 차지하는 크기의 추정치다. raw에는 다른 모든 필드의 내용이 들어 있다.
func storageBytes(ev event.Event) int {
	return 2*len(ev.Raw) + ev.AttributesOverhead
}

func (s *Store) insertBatch(ctx context.Context, events []event.Event) error {
	async := 0
	if len(events) < asyncBelowEvents {
		async = 1
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		// 날짜 추론을 켜면 attributes의 문자열이 다른 값으로 저장되거나 batch가 실패한다.
		"input_format_try_infer_dates":     0,
		"input_format_try_infer_datetimes": 0,
		// ClickHouse 26.2부터 async insert가 기본이라 끌 때도 명시한다.
		"async_insert":          async,
		"wait_for_async_insert": 1,
		"max_memory_usage":      maxInsertMemory,
	}))
	batch, err := s.conn.PrepareBatch(ctx, `INSERT INTO events (id, tenant_id, timestamp, ingested_at, source_type, source, host,
		severity, category, action, message, src_ip, dst_ip, username, process_name, event_code, tags, attributes, raw)`)
	if err != nil {
		return err
	}
	defer batch.Close()
	for _, ev := range events {
		if err := batch.Append(ev.ID, ev.TenantID, ev.Timestamp, ev.IngestedAt, ev.SourceType, ev.Source, ev.Host,
			ev.Severity, ev.Category, ev.Action, ev.Message, nullableIP(ev.SrcIP), nullableIP(ev.DstIP), ev.Username,
			ev.ProcessName, ev.EventCode, ev.Tags, ev.Attributes, string(ev.Raw)); err != nil {
			return ErrRejected // 드라이버가 컬럼 타입으로 바꾸지 못했다.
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

// safeError는 err를 입력값과 주소가 없는 오류로 바꾼다. 원문에는 둘 다 들어갈 수 있어 감싸지 않는다.
func safeError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	// 드라이버가 같은 기한을 소켓에도 걸어 두어 ctx보다 먼저 끝날 수 있다.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, ErrRejected) {
		return ErrRejected
	}
	var exception *clickhouse.Exception
	// INCORRECT_DATA. JSON 컬럼이 값을 거부할 때의 코드이며, 읽는 단계에서 실패하므로 저장된 행이 없다.
	if errors.As(err, &exception) && exception.Code == 117 {
		return ErrRejected
	}
	switch kind := database.ErrorKind(err); kind {
	case ErrTimeout.Error():
		return ErrTimeout
	case ErrPoolTimeout.Error():
		return ErrPoolTimeout
	default:
		return errors.New(kind)
	}
}
