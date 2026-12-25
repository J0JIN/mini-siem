package eventstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/event"
	"minisiem/internal/search"
)

const (
	// 호출자가 기한을 넘겨 취소하면 쿼리도 멈추지만, 취소가 서버에 닿지 못할 때를 위해 서버에도 상한을 둔다.
	maxSearchSeconds = 9
	// 약 4.8GiB인 개발 서버에서 동시 저장 4개가 1GiB씩 쓰고 남는 메모리에 동시 검색 3개가 들어가는 크기다.
	maxSearchMemory = 256 << 20
	// 값이 제각각인 필드로 묶으면 이만큼 쓴 뒤 디스크를 쓴다. 여러 스레드가 나눠 써서 실제로는 이보다 늦게 넘어간다.
	maxGroupMemory = 96 << 20
	// message와 attributes는 이벤트마다 최대 256KiB라 건수만 제한하면 응답 하나가 수백 MiB가 된다.
	maxResultBytes = 32 << 20

	maxHistogramBuckets = 121 // 간격 120개를 시계의 눈금에 맞추면 하나가 늘 수 있다.
	maxFacetValues      = 10
)

var (
	ErrNotFound       = errors.New("event not found")
	ErrMemoryLimit    = errors.New("memory_limit")
	ErrResultTooLarge = errors.New("result_too_large")
)

// SearchResult에서 Total은 조건에 맞는 전체 이벤트 수이며 히스토그램의 합과 항상 같다.
// 목록과 건수는 따로 읽으므로, 그사이 저장된 이벤트가 한쪽에만 있을 수 있다.
type SearchResult struct {
	Events    []event.Event // 집계가 아닐 때. Raw는 비어 있다.
	Groups    []Group       // stats에 by가 있을 때
	Distinct  uint64        // by가 없는 stats dc()일 때
	Next      *search.Position
	Total     uint64
	Histogram Histogram
	Facets    Facets
}

// Group의 Key는 string, uint8(severity), netip.Addr 중 하나이며, IP가 없는 그룹은 nil이다.
// Count는 이벤트 수이고, stats dc()면 서로 다른 값의 수다.
type Group struct {
	Key   any    `json:"key"`
	Count uint64 `json:"count"`
}

// Histogram의 구간은 UTC 시계의 눈금에 맞춘다. 첫 구간은 조회 시작보다 앞서 시작할 수 있지만 조회 범위의 이벤트만 센다.
type Histogram struct {
	IntervalSeconds int64    `json:"interval_seconds"`
	Buckets         []Bucket `json:"buckets"`
}

type Bucket struct {
	Start time.Time `json:"start"`
	Count uint64    `json:"count"`
}

type Facets struct {
	Severity   []FacetValue `json:"severity"`
	SourceType []FacetValue `json:"source_type"`
	Action     []FacetValue `json:"action"`
}

type FacetValue struct {
	Value any    `json:"value"`
	Count uint64 `json:"count"`
}

// Search는 Parse를 통과한 검색식을 실행한다. 기간은 30일 이하여야 한다. 오류는 Insert와 같은 방식으로 바꾼다.
func (s *Store) Search(ctx context.Context, q search.Query, scope search.Scope, page search.Page) (SearchResult, error) {
	res, err := s.summarize(ctx, q, scope)
	if err == nil && res.Total > 0 && (q.Stats == nil || *q.Stats != search.Stats{}) {
		err = s.readItems(ctx, &res, q, scope, page)
	}
	if err != nil {
		return SearchResult{}, fmt.Errorf("search events: %w", searchError(ctx, err))
	}
	return res, nil
}

// summaryQuery는 전체 건수, 히스토그램, 분포를 한 번의 스캔으로 구하는 SQL을 만든다.
// grouping()은 묶는 데 쓰지 않은 컬럼의 비트가 1이라 어느 분포의 행인지 알려 준다.
func summaryQuery(where search.Statement, h Histogram) (string, []any) {
	return `SELECT grouping(bucket, severity, source_type, action) AS dimension,
			intDiv(toUnixTimestamp64Milli(timestamp) - {first:Int64}, {step:Int64}) AS bucket,
			severity, source_type, action, count() AS events
		FROM events WHERE ` + where.SQL + `
		GROUP BY GROUPING SETS ((bucket), (severity), (source_type), (action))
		ORDER BY events DESC, severity, source_type, action
		LIMIT {rows:UInt64} BY dimension`,
		append(named(where.Params),
			clickhouse.Named("first", fmt.Sprint(h.Buckets[0].Start.UnixMilli())),
			clickhouse.Named("step", fmt.Sprint(h.IntervalSeconds*1000)),
			clickhouse.Named("rows", fmt.Sprint(max(len(h.Buckets), maxFacetValues))))
}

func (s *Store) summarize(ctx context.Context, q search.Query, scope search.Scope) (SearchResult, error) {
	where, err := search.CompileFilter(q.Filter, scope)
	if err != nil {
		return SearchResult{}, err
	}
	res := SearchResult{Histogram: newHistogram(scope.From, scope.To, time.Second), Facets: Facets{[]FacetValue{}, []FacetValue{}, []FacetValue{}}}
	buckets := res.Histogram.Buckets
	sql, args := summaryQuery(where, res.Histogram)
	rows, err := s.conn.Query(searchContext(ctx), sql, args...)
	if err != nil {
		return SearchResult{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var dimension, count uint64
		var bucket int64
		var severity uint8
		var sourceType, action string
		if err := rows.Scan(&dimension, &bucket, &severity, &sourceType, &action, &count); err != nil {
			return SearchResult{}, err
		}
		switch dimension {
		case 0b0111:
			buckets[bucket].Count = count
			res.Total += count
		case 0b1011:
			res.Facets.Severity = addFacet(res.Facets.Severity, severity, count)
		case 0b1101:
			res.Facets.SourceType = addFacet(res.Facets.SourceType, sourceType, count)
		case 0b1110:
			res.Facets.Action = addFacet(res.Facets.Action, action, count)
		}
	}
	return res, rows.Err()
}

func addFacet(values []FacetValue, value any, count uint64) []FacetValue {
	if len(values) == maxFacetValues {
		return values
	}
	return append(values, FacetValue{value, count})
}

// newHistogram은 CompileFilter가 확인한 기간을 받아, 구간이 maxHistogramBuckets개를 넘지 않는 finest 이상의 가장 짧은 간격으로 빈 히스토그램을 만든다.
func newHistogram(from, to time.Time, finest time.Duration) Histogram {
	var step time.Duration
	for _, step = range []time.Duration{time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second,
		time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour} {
		if step >= finest && to.Sub(from) <= (maxHistogramBuckets-1)*step {
			break
		}
	}
	h := Histogram{IntervalSeconds: int64(step / time.Second)}
	// Truncate는 서기 1년부터 세므로 6시간 이하의 간격에서는 UTC 자정에 맞는다.
	for start := from.UTC().Truncate(step); start.Before(to.Truncate(time.Millisecond)); start = start.Add(step) {
		h.Buckets = append(h.Buckets, Bucket{Start: start})
	}
	return h
}

func (s *Store) readItems(ctx context.Context, res *SearchResult, q search.Query, scope search.Scope, page search.Page) error {
	stmt, err := search.Compile(q, scope, page)
	if err != nil {
		return err
	}
	rows, err := s.conn.Query(searchContext(ctx), stmt.SQL, named(stmt.Params)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if q.Stats != nil && q.Stats.By == nil {
			if err := rows.Scan(&res.Distinct); err != nil {
				return err
			}
			continue
		}
		if q.Stats != nil {
			g, err := scanGroup(rows, q.Stats.By.Name)
			if err != nil {
				return err
			}
			res.Groups = append(res.Groups, g)
			continue
		}
		ev, err := scanEvent(rows)
		if err != nil {
			return err
		}
		res.Events = append(res.Events, ev)
	}
	if q.Paged() && len(res.Events) > page.Size {
		res.Events = res.Events[:page.Size]
		res.Next = nextPosition(res.Events, page.After)
	}
	return rows.Err()
}

// nextPosition은 마지막 이벤트와, 시각과 id가 그와 같은 행을 지금까지 읽은 수를 구한다.
func nextPosition(events []event.Event, after *search.Position) *search.Position {
	last := events[len(events)-1]
	next := &search.Position{Time: last.Timestamp, ID: last.ID}
	for i := len(events) - 1; i >= 0 && events[i].ID == last.ID && events[i].Timestamp.Equal(last.Timestamp); i-- {
		next.Skip++
	}
	if after != nil && after.ID == last.ID && after.Time.Equal(last.Timestamp) {
		next.Skip += after.Skip // 앞 페이지에서도 같은 이벤트를 읽었다.
	}
	return next
}

// Event는 id가 같은 이벤트 하나를 raw까지 읽는다. 같은 이벤트가 여러 번 저장됐으면 먼저 수집된 것을,
// id만 같고 시각이 다르면 가장 최근 것을 고른다. 없으면 ErrNotFound다.
func (s *Store) Event(ctx context.Context, id string, scope search.Scope) (event.Event, error) {
	ev, err := s.readEvent(ctx, id, scope)
	if err != nil {
		return event.Event{}, fmt.Errorf("read event: %w", searchError(ctx, err))
	}
	return ev, nil
}

func (s *Store) readEvent(ctx context.Context, id string, scope search.Scope) (event.Event, error) {
	where, err := search.CompileFilter([]search.Condition{{Field: search.Field{Name: "id"}, Op: search.OpEqual, Value: id}}, scope)
	if err != nil {
		return event.Event{}, err
	}
	rows, err := s.conn.Query(searchContext(ctx), "SELECT "+search.EventColumns+", raw FROM events WHERE "+where.SQL+
		" ORDER BY timestamp DESC, source_type, ingested_at LIMIT 1", named(where.Params)...)
	if err != nil {
		return event.Event{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return event.Event{}, err
		}
		return event.Event{}, ErrNotFound
	}
	var raw string
	ev, err := scanEvent(rows, &raw)
	ev.Raw = json.RawMessage(raw)
	return ev, err
}

// Events는 ids의 이벤트를 raw 없이 최신순으로 읽고, 시각이 같으면 ids의 순서로 둔다. id마다 하나만 고르며 기준은 Event와 같다.
// ids는 비어 있지 않아야 한다. 찾지 못한 id는 결과에 없다.
// 상한과 오류는 Search와 같다.
func (s *Store) Events(ctx context.Context, ids []string, scope search.Scope) ([]event.Event, error) {
	events, err := s.readEvents(ctx, ids, scope)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", searchError(ctx, err))
	}
	return events, nil
}

func (s *Store) readEvents(ctx context.Context, ids []string, scope search.Scope) ([]event.Event, error) {
	where, err := search.CompileFilter(nil, scope)
	if err != nil {
		return nil, err
	}
	// 읽을 행을 작은 컬럼으로 먼저 고른다. 이벤트 전체를 정렬하면 큰 이벤트 100개가 두 번만 저장돼 있어도 maxSearchMemory를 넘는다.
	// 바깥의 LIMIT BY는 네 값이 모두 같은 행이 있을 때 하나만 남긴다.
	filter := where.SQL + " AND id IN {ids:Array(UUID)}"
	rows, err := s.conn.Query(searchContext(ctx), "SELECT "+search.EventColumns+" FROM events WHERE "+filter+`
		AND (source_type, timestamp, id, ingested_at) IN (
			SELECT source_type, timestamp, id, ingested_at FROM events WHERE `+filter+`
			ORDER BY timestamp DESC, source_type, ingested_at LIMIT 1 BY id)
		LIMIT 1 BY id`, append(named(where.Params), clickhouse.Named("ids", ids))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []event.Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	slices.SortFunc(events, func(a, b event.Event) int {
		return cmp.Or(b.Timestamp.Compare(a.Timestamp), cmp.Compare(slices.Index(ids, a.ID), slices.Index(ids, b.ID)))
	})
	return events, rows.Err()
}

func searchContext(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time":                 maxSearchSeconds,
		"max_memory_usage":                   maxSearchMemory,
		"max_bytes_before_external_group_by": maxGroupMemory,
		"max_result_bytes":                   maxResultBytes,
		// 아래는 서버의 기본값이다. 연결이나 사용자 프로파일이 다른 값을 쓰면 건수가 오류 없이 틀리거나 검색이 실패한다.
		// 텍스트 검색은 인덱스를 써야 대소문자를 무시한다.
		"use_skip_indexes": 1,
		// 연결에 compatibility가 있으면 빈 문자열은 해석 오류(clickhouse:6)가 되므로 없는 인덱스의 이름을 쓴다.
		"ignore_data_skipping_indices": "__none__",
		// summaryQuery가 읽는 grouping()의 비트와, 묶는 데 쓰지 않은 컬럼의 값
		"force_grouping_standard_compatibility": 1,
		"group_by_use_nulls":                    0,
		// 상한을 넘으면 일부만 돌려주지 않고 실패해야 한다.
		"timeout_overflow_mode": "throw",
		"result_overflow_mode":  "throw",
	}))
}

func named(params map[string]string) []any {
	args := make([]any, 0, len(params)+3)
	for name, value := range params {
		args = append(args, clickhouse.Named(name, value))
	}
	return args
}

// scanEvent는 search.EventColumns와 그 뒤의 extra를 읽는다.
func scanEvent(rows driver.Rows, extra ...any) (event.Event, error) {
	var ev event.Event
	var src, dst *netip.Addr
	var attributes string
	if err := rows.Scan(append([]any{&ev.ID, &ev.TenantID, &ev.Timestamp, &ev.IngestedAt, &ev.SourceType, &ev.Source, &ev.Host,
		&ev.Severity, &ev.Category, &ev.Action, &ev.Message, &src, &dst, &ev.Username, &ev.ProcessName, &ev.EventCode,
		&ev.Tags, &attributes}, extra...)...); err != nil {
		return event.Event{}, err
	}
	// 컬럼이 IPv6라 IPv4는 ::ffff:a.b.c.d로 읽힌다.
	if src != nil {
		ev.SrcIP = src.Unmap()
	}
	if dst != nil {
		ev.DstIP = dst.Unmap()
	}
	ev.Attributes = json.RawMessage(attributes)
	return ev, nil
}

func scanGroup(rows driver.Rows, field string) (Group, error) {
	var g Group
	switch field {
	case "severity":
		var key uint8
		err := rows.Scan(&key, &g.Count)
		g.Key = key
		return g, err
	case "src_ip", "dst_ip":
		var key *netip.Addr
		err := rows.Scan(&key, &g.Count)
		if key != nil {
			g.Key = key.Unmap()
		}
		return g, err
	}
	var key string
	err := rows.Scan(&key, &g.Count)
	g.Key = key
	return g, err
}

// searchError는 safeError에 검색에서만 구분하는 오류를 더한다.
func searchError(ctx context.Context, err error) error {
	var exception *clickhouse.Exception
	switch {
	case errors.Is(err, ErrNotFound):
		return ErrNotFound
	case errors.Is(err, search.ErrTimeRange):
		return search.ErrTimeRange
	case ctx.Err() == nil && errors.As(err, &exception):
		switch exception.Code {
		case 159: // TIMEOUT_EXCEEDED
			return ErrTimeout
		case 241: // MEMORY_LIMIT_EXCEEDED
			return ErrMemoryLimit
		case 396: // TOO_MANY_ROWS_OR_BYTES
			return ErrResultTooLarge
		}
	}
	return safeError(ctx, err)
}
