package metastore

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const statsWindow = 5 * time.Minute

func TestRuleStats(t *testing.T) {
	s, ctx := openStore(t)
	check := func(step string, at time.Duration, want RuleStats) {
		t.Helper()
		got := must[RuleStats](t)(s.at(at).RuleStats(ctx, statsWindow))
		if !maps.Equal(got.Runs, want.Runs) || got.Overdue != want.Overdue || got.Delay != want.Delay {
			t.Errorf("%s = %+v, want %+v", step, got, want)
		}
	}
	runs := func(ok, timeout int64) map[string]int64 {
		all := map[string]int64{}
		if ok > 0 {
			all[""] = ok
		}
		if timeout > 0 {
			all["timeout"] = timeout
		}
		return all
	}
	check("규칙 없음", 0, RuleStats{})

	disabled := spec("disabled")
	disabled.Enabled = false
	must[Rule](t)(s.at(-time.Hour).CreateRule(ctx, "tester", disabled))
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("first")))
	check("예정 시각 전", -time.Millisecond, RuleStats{})
	check("예정 시각", 0, RuleStats{Overdue: 1})
	must[Rule](t)(s.at(10*time.Second).CreateRule(ctx, "tester", spec("second")))
	check("가장 오래 밀린 규칙", 12500*time.Millisecond, RuleStats{Overdue: 2, Delay: 12500 * time.Millisecond})

	// 실행 중인 규칙도 끝날 때까지 밀린 것이다. 끝나면 다음 예정은 15초 뒤다.
	first := mustClaim(t, ctx, s.at(20*time.Second))
	check("실행 중", 20*time.Second, RuleStats{Overdue: 2, Delay: 20 * time.Second})
	if err := s.at(20*time.Second).CompleteRule(ctx, first, Result{}); err != nil {
		t.Fatal(err)
	}
	check("하나가 끝남", 20*time.Second, RuleStats{Runs: runs(1, 0), Overdue: 1, Delay: 10 * time.Second})
	second := mustClaim(t, ctx, s.at(30*time.Second))
	if err := s.at(30*time.Second).CompleteRule(ctx, second, Result{ErrorCode: "timeout"}); err != nil {
		t.Fatal(err)
	}
	check("하나가 실패함", 30*time.Second, RuleStats{Runs: runs(1, 1)})

	// 구간을 벗어난 실행부터 하나씩 빠진다.
	check("구간의 끝", 20*time.Second+statsWindow, RuleStats{Runs: runs(1, 1), Overdue: 2, Delay: statsWindow - 15*time.Second})
	check("첫 실행이 벗어남", 20*time.Second+statsWindow+time.Millisecond, RuleStats{Runs: runs(0, 1), Overdue: 2, Delay: statsWindow - 15*time.Second + time.Millisecond})
	check("모두 벗어남", 31*time.Second+statsWindow, RuleStats{Overdue: 2, Delay: statsWindow - 4*time.Second})
}

// 이력이 많아도 최근 구간의 행만 읽는다.
func TestRuleStatsPlan(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("busy")))
	insertRuns(t, ctx, s, rule.ID, "1 day", 190_000)
	insertRuns(t, ctx, s, rule.ID, "1 minute", 1_000)
	for _, step := range []string{"통계 없음", "ANALYZE 뒤"} {
		plan := explain(t, ctx, s, s.at(0).recentRuns(), statsWindow)
		// 경계를 찾을 때 최근 1,000행을 지나고, 셀 때 같은 행을 다시 읽는다.
		if strings.Contains(plan, "Seq Scan") || !strings.Contains(plan, "Rows Removed by Filter: 1000\n") || strings.Contains(plan, "rows=190000.00") {
			t.Errorf("%s:\n%s", step, plan)
		}
		must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "ANALYZE rule_runs"))
	}
	if got := must[RuleStats](t)(s.at(0).RuleStats(ctx, statsWindow)); got.Runs[""] != 1000 {
		t.Errorf("%+v", got)
	}
}
