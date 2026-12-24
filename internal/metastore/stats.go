package metastore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RuleStats는 규칙 실행의 현재 상태다.
type RuleStats struct {
	Runs map[string]int64 // ErrorCode마다 최근에 끝난 실행 수. 성공은 빈 문자열이다.
	// Overdue는 예정 시각이 지났는데 끝나지 않은 활성 규칙의 수이고, Delay는 그중 가장 오래 지난 시간이다. 실행 중인 규칙도 센다.
	Overdue int64
	Delay   time.Duration
}

// recentRuns는 $1 안에 끝난 실행을 센다. 이력은 id 순서로 끝나므로 최신부터 거꾸로 읽다가 $1보다 오래된 첫 행에서 멈춘다.
// finished_at만 비교하면 인덱스가 없어 7일치를 모두 읽는다.
func (s *Store) recentRuns() string {
	return `SELECT error_code, count(*) FROM rule_runs
		WHERE id > coalesce((SELECT id FROM rule_runs WHERE finished_at < ` + s.clock + ` - $1::interval ORDER BY id DESC LIMIT 1), 0)
		GROUP BY error_code`
}

// RuleStats는 window 안에 끝난 실행과 지금 밀린 규칙을 센다.
func (s *Store) RuleStats(ctx context.Context, window time.Duration) (RuleStats, error) {
	stats := RuleStats{Runs: map[string]int64{}}
	rows, _ := s.pool.Query(ctx, s.recentRuns(), window)
	var code string
	var n int64
	_, err := pgx.ForEachRow(rows, []any{&code, &n}, func() error {
		stats.Runs[code] = n
		return nil
	})
	if err == nil {
		var seconds float64
		err = s.pool.QueryRow(ctx, `SELECT count(*), coalesce(extract(epoch FROM `+s.clock+` - min(next_run_at)), 0)::float8
			FROM rules WHERE enabled AND next_run_at <= `+s.clock).Scan(&stats.Overdue, &seconds)
		stats.Delay = time.Duration(seconds * float64(time.Second))
	}
	if err != nil {
		return RuleStats{}, fmt.Errorf("rule stats: %w", safeError(ctx, err))
	}
	return stats, nil
}
