package eventstore

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/search"
)

const recentSpan = 15 * time.Minute

// Dashboard에서 Total, Histogram, Severity, SourceType은 한 쿼리로 구해 서로 합이 맞는다.
// SrcIP와 Username은 그 뒤에 원본에서 구하므로 그사이 저장된 이벤트가 더 들어갈 수 있다.
// 분포는 상위 10개이고, 값이 없는 이벤트도 한 값으로 센다. IP는 nil, Username은 빈 문자열이다.
type Dashboard struct {
	Total      uint64       `json:"total"`
	Histogram  Histogram    `json:"histogram"`
	Severity   []FacetValue `json:"severity"`
	SourceType []FacetValue `json:"source_type"`
	SrcIP      []FacetValue `json:"src_ip"`
	Username   []FacetValue `json:"username"`
	// 아래 둘은 조회 구간과 관계없다.
	Last15m        uint64     `json:"last_15m"`
	LastIngestedAt *time.Time `json:"last_ingested_at"` // 보관 중인 이벤트가 없으면 nil이다.
}

// Dashboard는 now까지의 상태와 scope의 요약을 쿼리를 하나씩 실행해 구한다. 집계가 분 단위라 scope의 양 끝은 분이어야 한다.
// 상한과 오류는 Search와 같다.
func (s *Store) Dashboard(ctx context.Context, scope search.Scope, now time.Time) (Dashboard, error) {
	d := Dashboard{Severity: []FacetValue{}, SourceType: []FacetValue{}, SrcIP: []FacetValue{}, Username: []FacetValue{}}
	err := s.readMinutes(ctx, &d, scope)
	if err == nil {
		err = s.readTop(ctx, &d, scope)
	}
	if err == nil {
		d.Last15m, err = s.countEvents(ctx, search.Scope{TenantID: scope.TenantID, From: now.Add(-recentSpan), To: now})
	}
	if err == nil {
		d.LastIngestedAt, err = s.lastIngested(ctx, scope.TenantID)
	}
	if err != nil {
		return Dashboard{}, fmt.Errorf("read dashboard: %w", searchError(ctx, err))
	}
	return d, nil
}

// readMinutes는 분 단위 집계에서 읽는다. 병합 전에는 같은 키가 여러 행이라 행이 아니라 events의 합을 센다.
func (s *Store) readMinutes(ctx context.Context, d *Dashboard, scope search.Scope) error {
	where, err := search.CompileFilter(nil, scope)
	if err != nil {
		return err
	}
	d.Histogram = newHistogram(scope.From, scope.To, time.Minute)
	buckets := d.Histogram.Buckets
	// where는 timestamp로 기간을 거르므로 minute에 그 이름을 붙인다.
	rows, err := s.conn.Query(searchContext(ctx), `WITH minute AS timestamp
		SELECT grouping(bucket, severity, source_type) AS dimension,
			intDiv(toInt64(toUnixTimestamp(minute)) - {first:Int64}, {step:Int64}) AS bucket,
			severity, source_type, sum(events) AS total
		FROM events_per_minute WHERE `+where.SQL+`
		GROUP BY GROUPING SETS ((bucket), (severity), (source_type))
		ORDER BY total DESC, severity, source_type
		LIMIT {rows:UInt64} BY dimension`,
		append(named(where.Params),
			clickhouse.Named("first", fmt.Sprint(buckets[0].Start.Unix())),
			clickhouse.Named("step", fmt.Sprint(d.Histogram.IntervalSeconds)),
			clickhouse.Named("rows", fmt.Sprint(max(len(buckets), maxFacetValues))))...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var dimension, total uint64
		var bucket int64
		var severity uint8
		var sourceType string
		if err := rows.Scan(&dimension, &bucket, &severity, &sourceType, &total); err != nil {
			return err
		}
		switch dimension {
		case 0b011:
			buckets[bucket].Count = total
			d.Total += total
		case 0b101:
			d.Severity = addFacet(d.Severity, severity, total)
		case 0b110:
			d.SourceType = addFacet(d.SourceType, sourceType, total)
		}
	}
	return rows.Err()
}

// readTop은 집계에 없는 필드의 분포를 원본에서 구한다.
func (s *Store) readTop(ctx context.Context, d *Dashboard, scope search.Scope) error {
	where, err := search.CompileFilter(nil, scope)
	if err != nil {
		return err
	}
	rows, err := s.conn.Query(searchContext(ctx), `SELECT grouping(src_ip, username) AS dimension, src_ip, username, count() AS total
		FROM events WHERE `+where.SQL+`
		GROUP BY GROUPING SETS ((src_ip), (username))
		ORDER BY total DESC, src_ip, username
		LIMIT {rows:UInt64} BY dimension`, append(named(where.Params), clickhouse.Named("rows", fmt.Sprint(maxFacetValues)))...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var dimension, total uint64
		var ip *netip.Addr
		var username string
		if err := rows.Scan(&dimension, &ip, &username, &total); err != nil {
			return err
		}
		switch {
		case dimension == 0b10:
			d.Username = append(d.Username, FacetValue{username, total})
		case ip == nil:
			d.SrcIP = append(d.SrcIP, FacetValue{nil, total})
		default:
			d.SrcIP = append(d.SrcIP, FacetValue{ip.Unmap(), total})
		}
	}
	return rows.Err()
}

func (s *Store) countEvents(ctx context.Context, scope search.Scope) (n uint64, err error) {
	where, err := search.CompileFilter(nil, scope)
	if err != nil {
		return 0, err
	}
	err = s.conn.QueryRow(searchContext(ctx), "SELECT count() FROM events WHERE "+where.SQL, named(where.Params)...).Scan(&n)
	return n, err
}

// lastPart는 마지막에 저장된 이벤트가 든 part를 고르는 조건이다. 블록 번호는 날짜와 관계없이 저장할 때마다 늘고,
// 병합한 part는 그 안에서 가장 큰 번호를 이어받는다.
const lastPart = ` AND _part = (SELECT name FROM system.parts
	WHERE active AND database = currentDatabase() AND table = 'events' ORDER BY max_block_number DESC LIMIT 1)`

// lastIngested는 가장 늦은 ingested_at을 구한다. 발생 시각은 얼마든지 과거일 수 있어 기간으로 좁히지 못하고,
// 마지막에 저장된 part만 읽는다. 동시에 저장된 요청의 순서가 바뀌면 그 간격만큼 이를 수 있다.
func (s *Store) lastIngested(ctx context.Context, tenantID string) (*time.Time, error) {
	// 쿼리를 준비하는 사이 part가 병합됐거나 다른 tenant의 것뿐이면 전체에서 찾는다.
	for _, part := range []string{lastPart, ""} {
		var at time.Time
		var n uint64
		if err := s.conn.QueryRow(searchContext(ctx), "SELECT max(ingested_at), count() FROM events WHERE tenant_id = {tenant:String}"+part,
			clickhouse.Named("tenant", tenantID)).Scan(&at, &n); err != nil {
			return nil, err
		}
		if n > 0 {
			return &at, nil
		}
	}
	return nil, nil
}
