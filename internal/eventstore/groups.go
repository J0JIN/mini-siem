package eventstore

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/search"
)

const (
	// MaxGroupValueBytes를 넘는 값은 해시로 구분한다. 그룹 1,000개에 값을 그대로 담으면 결과가 maxResultBytes를 넘을 수 있다. 정규화 필드의 값은 모두 이 길이 안에 든다.
	MaxGroupValueBytes = 1024
	maxGroupEventIDs   = 100
)

// MatchedGroup은 임계치 이상인 그룹 하나다. 건수, 시각, EventIDs는 한 쿼리에서 구해 서로 맞는다.
type MatchedGroup struct {
	Value string // 값을 문자열로 바꾼 것의 앞 1,024바이트. NUL이 있거나 문자 중간에서 잘렸을 수 있다.
	// Digest는 Value가 잘렸을 때만 있으며, 전체 값의 SHA-256을 16진수로 쓴 것이다.
	Digest              string
	EventCount          uint64
	DistinctCount       uint64 // 서로 다른 값의 수. distinct를 넘기지 않았으면 0이다.
	FirstSeen, LastSeen time.Time
	EventIDs            []string // 최신순 최대 100개. 두 번 저장된 이벤트는 건수에는 두 번, 여기에는 한 번 들어간다.
}

// MatchGroups는 조건에 맞는 이벤트를 by로 묶어 threshold건 이상인 그룹을 건수가 많은 순으로 limit개까지 반환한다.
// distinct가 있으면 이벤트 수 대신 그 필드의 서로 다른 값의 수를 threshold와 비교하고 그 수로 정렬한다. 값이 없는 이벤트는 EventCount에만 들어간다.
// by가 nil이면 전체가 한 그룹이다. by의 값이 없는 이벤트는 세지 않는다. 상한과 오류는 Search와 같다.
func (s *Store) MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]MatchedGroup, error) {
	groups, err := s.matchGroups(ctx, filter, by, distinct, scope, threshold, limit)
	if err != nil {
		return nil, fmt.Errorf("match groups: %w", searchError(ctx, err))
	}
	return groups, nil
}

func (s *Store) matchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]MatchedGroup, error) {
	where, column, count, err := search.CompileGroup(filter, by, distinct, scope)
	if err != nil {
		return nil, err
	}
	// 긴 값은 앞부분과 해시로 묶어, 값이 달라도 합쳐지지 않으면서 메모리와 결과가 커지지 않게 한다.
	rows, err := s.conn.Query(searchContext(ctx), fmt.Sprintf(`
		WITH ifNull(toString(%s), '') AS whole
		SELECT left(whole, %[2]d) AS value, if(length(whole) > %[2]d, lower(hex(SHA256(whole))), '') AS digest,
			count() AS events, %[5]s AS matched, min(timestamp), max(timestamp),
			arrayMap(e -> toString(e.2), groupArraySorted(%[3]d)((-toUnixTimestamp64Milli(timestamp), id)))
		FROM events WHERE %[4]s
		GROUP BY value, digest HAVING matched >= {threshold:UInt64}
		ORDER BY matched DESC, events DESC, value, digest LIMIT {rows:UInt64}`, column, MaxGroupValueBytes, maxGroupEventIDs, where.SQL, count),
		append(named(where.Params), clickhouse.Named("threshold", fmt.Sprint(threshold)), clickhouse.Named("rows", fmt.Sprint(limit)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []MatchedGroup
	for rows.Next() {
		var g MatchedGroup
		var matched uint64
		if err := rows.Scan(&g.Value, &g.Digest, &g.EventCount, &matched, &g.FirstSeen, &g.LastSeen, &g.EventIDs); err != nil {
			return nil, err
		}
		if distinct != nil {
			g.DistinctCount = matched
		}
		if by != nil && (by.Name == "src_ip" || by.Name == "dst_ip") {
			ip, err := netip.ParseAddr(g.Value)
			if err != nil {
				return nil, err
			}
			g.Value = ip.Unmap().String()
		}
		g.EventIDs = slices.Compact(g.EventIDs) // 두 번 저장된 이벤트는 시각과 id가 같아 붙어 있다.
		groups = append(groups, g)
	}
	return groups, rows.Err()
}
