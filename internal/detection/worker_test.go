package detection

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/search"
)

// memoryQueue는 metastore.Store와 같은 규칙으로 일정과 lease를 다루는 저장소다. synctest의 시계를 쓴다.
type memoryQueue struct {
	mu       sync.Mutex
	rules    []*memoryRule
	claimErr error
	claims   int           // 부른 횟수
	claiming time.Duration // claim에 걸리는 시간
	complete func(ctx context.Context, name, code string) error
	prunes   []time.Time
	pruneErr error
	panics   bool // claim과 정리가 panic을 낸다.
}

type memoryRule struct {
	metastore.Rule
	due, leased time.Time
	token       byte
	runs        []metastore.Run
}

func newQueue(names ...string) *memoryQueue {
	q := &memoryQueue{}
	for _, name := range names {
		r := &memoryRule{Rule: metastore.Rule{ID: name, RuleSpec: spec()}, due: time.Now()}
		r.Name, r.Query = name, "host="+name
		q.rules = append(q.rules, r)
	}
	return q
}

func (q *memoryQueue) ClaimRule(ctx context.Context, lease time.Duration) (metastore.Claim, bool, error) {
	time.Sleep(q.claiming)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.claims++
	if q.panics {
		panic("secret-value")
	}
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		return metastore.Claim{}, false, errors.New("제한 시간이 없거나 끝난 ctx")
	}
	if q.claimErr != nil {
		return metastore.Claim{}, false, q.claimErr
	}
	now := time.Now()
	var next *memoryRule
	for _, r := range q.rules {
		if !r.due.After(now) && !r.leased.After(now) && (next == nil || r.due.Before(next.due)) {
			next = r
		}
	}
	if next == nil {
		return metastore.Claim{}, false, nil
	}
	next.leased = now.Add(lease)
	next.token++
	return metastore.Claim{Rule: next.Rule, DueAt: next.due, StartedAt: now, LeaseToken: pgtype.UUID{Bytes: [16]byte{next.token}, Valid: true}}, true, nil
}

func (q *memoryQueue) CompleteRule(ctx context.Context, claim metastore.Claim, result metastore.Result) error {
	if q.complete != nil {
		if err := q.complete(ctx, claim.Name, result.ErrorCode); err != nil {
			return err
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	for _, r := range q.rules {
		if r.ID != claim.ID {
			continue
		}
		if r.token != claim.LeaseToken.Bytes[0] || !r.leased.After(now) {
			return metastore.ErrLeaseLost
		}
		every := time.Duration(r.ScheduleSeconds) * time.Second
		if result.ErrorCode == "" {
			r.due = now.Add(every)
		} else if retry := now.Add(min(every, time.Minute)); retry.After(r.due) {
			r.due = retry
		}
		r.leased = time.Time{}
		r.runs = append(r.runs, metastore.Run{StartedAt: claim.StartedAt, FinishedAt: now, ErrorCode: result.ErrorCode})
	}
	return nil
}

func (q *memoryQueue) PruneRuns(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.prunes = append(q.prunes, time.Now())
	if q.panics {
		panic("secret-value")
	}
	return q.pruneErr
}

func (q *memoryQueue) fail(claim, prune error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.claimErr, q.pruneErr = claim, prune
}

// eventsByHost는 규칙의 검색식 host=<이름>에서 이름을 꺼내 넘긴다. 이름은 newQueue가 정한다.
type eventsByHost func(ctx context.Context, name string) ([]eventstore.MatchedGroup, error)

func (f eventsByHost) MatchGroups(ctx context.Context, filter []search.Condition, _, _ *search.Field, _ search.Scope, _, _ int) ([]eventstore.MatchedGroup, error) {
	return f(ctx, fmt.Sprint(filter[0].Value))
}

func untilDone(ctx context.Context) ([]eventstore.MatchedGroup, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type workerRun struct {
	stop    context.CancelFunc
	stopped chan struct{}
	logs    bytes.Buffer
}

func startWorker(t *testing.T, events EventStore, rules RuleQueue) *workerRun {
	ctx, stop := context.WithCancel(t.Context())
	w := &workerRun{stop: stop, stopped: make(chan struct{})}
	go func() {
		defer close(w.stopped)
		RunWorker(ctx, slog.New(slog.NewTextHandler(&w.logs, nil)), events, rules)
	}()
	return w
}

// shutdown은 worker를 끝내고 걸린 시간을 반환한다.
func (w *workerRun) shutdown() time.Duration {
	start := time.Now()
	w.stop()
	<-w.stopped
	return time.Since(start)
}

// 실패하는 규칙이 있어도 다른 규칙은 제때 실행되고, 실패한 규칙은 정한 간격으로 다시 실행한다.
func TestWorkerIsolatesFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rules := newQueue("panic", "error", "slow", "record_panic", "healthy", "invalid", "hourly")
		rules.rules[5].Query = "secret-value=1" // DB에서 직접 바꾼 규칙
		rules.rules[6].ScheduleSeconds = 3600
		rules.complete = func(_ context.Context, name, code string) error {
			if name == "record_panic" && code == "" {
				panic("secret-value")
			}
			return nil
		}
		w := startWorker(t, eventsByHost(func(ctx context.Context, name string) ([]eventstore.MatchedGroup, error) {
			switch name {
			case "panic":
				panic("secret-value")
			case "error":
				return nil, errors.New("clickhouse:47")
			case "slow", "hourly":
				return untilDone(ctx)
			}
			return nil, nil
		}), rules)
		time.Sleep(10*time.Minute + 500*time.Millisecond)
		w.shutdown()

		for i, want := range []struct {
			code         string
			least, most  time.Duration // 끝난 뒤 다시 시작할 때까지
			atLeast, max int           // 실행 횟수
		}{
			{"panic", 15 * time.Second, 16 * time.Second, 37, 41}, {"clickhouse:47", 15 * time.Second, 16 * time.Second, 37, 41},
			{"timeout", 15 * time.Second, 16 * time.Second, 26, 29}, {"record_failed", 15 * time.Second, 16 * time.Second, 37, 41},
			{"", 15 * time.Second, 16 * time.Second, 37, 41}, {"invalid_rule", 15 * time.Second, 16 * time.Second, 37, 41},
			{"timeout", time.Minute, 61 * time.Second, 9, 10},
		} {
			r := rules.rules[i]
			if len(r.runs) < want.atLeast || len(r.runs) > want.max {
				t.Errorf("%s: %d번 실행", r.Name, len(r.runs))
			}
			for j, run := range r.runs {
				if run.ErrorCode != want.code && (j < len(r.runs)-1 || run.ErrorCode != "canceled") {
					t.Errorf("%s: %d번째 실행의 error_code = %q", r.Name, j, run.ErrorCode)
				}
				if j == 0 {
					continue
				}
				if gap := run.StartedAt.Sub(r.runs[j-1].FinishedAt); gap < want.least || gap > want.most {
					t.Errorf("%s: 끝난 뒤 %s 만에 다시 실행", r.Name, gap)
				}
			}
		}
		logs := w.logs.String()
		for _, secret := range []string{"secret", "host=", "SELECT"} {
			if strings.Contains(logs, secret) {
				t.Errorf("로그에 %q가 있다", secret)
			}
		}
		// 규칙마다 같은 오류는 1분에 한 번만 남긴다.
		for _, line := range []string{"rule_id=error cause=clickhouse:47", "rule_id=slow cause=timeout", "rule_id=hourly cause=timeout"} {
			if n := strings.Count(logs, line); n < 9 || n > 11 {
				t.Errorf("%s 로그가 %d번", line, n)
			}
		}
		// 다른 규칙의 panic 때문에 stack이 빠지지 않는다.
		for _, name := range []string{"panic", "record_panic"} {
			if !strings.Contains(logs, `msg="rule worker panicked" rule_id=`+name+" stack=") {
				t.Errorf("%s의 stack이 없다", name)
			}
		}
		if strings.Contains(logs, "ran late") {
			t.Errorf("로그 = %.3000s", logs)
		}
		if n := len(rules.prunes); n != 11 {
			t.Errorf("이력 정리 = %d번", n)
		}
	})
}

// 드라이버가 기한을 무시해도 평가와 기록은 제때 끝나고, 끝나지 않은 쿼리는 동시 상한에 남는다.
func TestWorkerCountsAbandonedQueries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rules := newQueue("a", "b", "c", "d", "e")
		var running, most int
		var mu sync.Mutex
		stuck := make(chan struct{})
		add := func(n int) {
			mu.Lock()
			defer mu.Unlock()
			running += n
			most = max(most, running)
		}
		w := startWorker(t, eventsByHost(func(context.Context, string) ([]eventstore.MatchedGroup, error) {
			add(1)
			defer add(-1)
			<-stuck
			return nil, nil
		}), rules)
		time.Sleep(time.Minute)
		synctest.Wait()
		for i, r := range rules.rules {
			switch {
			case i >= maxRunning && r.token != 0:
				t.Errorf("%s: 빈 자리가 없는데 실행했다", r.Name)
			case i < maxRunning && (len(r.runs) != 1 || r.runs[0].ErrorCode != "timeout" || r.runs[0].FinishedAt.Sub(r.runs[0].StartedAt) != EvaluateTimeout):
				t.Errorf("%s: %+v", r.Name, r.runs)
			}
		}
		if logs := w.logs.String(); !strings.Contains(logs, "rule queries are not finishing") {
			t.Errorf("로그 = %s", logs)
		}
		close(stuck)
		time.Sleep(time.Second)
		synctest.Wait()
		for _, r := range rules.rules {
			if n := len(r.runs); n == 0 || r.runs[n-1].ErrorCode != "" {
				t.Errorf("%s: 쿼리가 끝난 뒤에도 실행하지 않았다: %+v", r.Name, r.runs)
			}
		}
		if most != maxRunning {
			t.Errorf("동시에 %d개를 실행했다", most)
		}
		w.shutdown()
	})
}

// 모든 규칙이 제한 시간을 다 써도 9개까지는 실행과 대기가 30초 안에 끝난다. 넘으면 로그로 알 수 있다.
func TestWorkerCapacity(t *testing.T) {
	for n, late := range map[int]bool{9: false, 18: true} {
		synctest.Test(t, func(t *testing.T) {
			var names []string
			for i := range n {
				names = append(names, fmt.Sprintf("r%d", i))
			}
			rules := newQueue(names...)
			rules.complete = func(ctx context.Context, _, code string) error {
				deadline, _ := ctx.Deadline()
				time.Sleep(time.Until(deadline))
				if code != "record_failed" {
					return context.DeadlineExceeded
				}
				return nil // 실패 기록은 마지막 순간에 된다.
			}
			w := startWorker(t, eventsByHost(func(ctx context.Context, _ string) ([]eventstore.MatchedGroup, error) { return untilDone(ctx) }), rules)
			time.Sleep(10 * time.Minute)
			w.shutdown()
			var longest time.Duration
			for _, r := range rules.rules {
				for i := 1; i < len(r.runs); i++ {
					longest = max(longest, r.runs[i].StartedAt.Sub(r.runs[i-1].StartedAt)-15*time.Second)
				}
			}
			if longest > scheduleSlack != late || strings.Contains(w.logs.String(), "rule ran late") != late {
				t.Errorf("규칙 %d개: 실행과 대기 %s\n%.2000s", n, longest, w.logs.String())
			}
		})
	}
}

// PostgreSQL이 끊기면 1초마다 다시 시도하고, 돌아오면 바로 실행한다. 같은 오류는 1분에 한 번만 남긴다.
func TestWorkerSurvivesQueueOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rules := newQueue("r")
		rules.fail(errors.New("claim rule: connect"), errors.New("prune rule runs: connect"))
		w := startWorker(t, eventsByHost(func(context.Context, string) ([]eventstore.MatchedGroup, error) { return nil, nil }), rules)
		time.Sleep(10*time.Minute - time.Millisecond) // 시작할 때부터 끊겨 있다.
		synctest.Wait()
		if rules.claims != 600 {
			t.Errorf("%d번 시도했다", rules.claims)
		}
		if got := strings.Count(w.logs.String(), "\n"); got != 20 {
			t.Errorf("로그 %d줄\n%s", got, w.logs.String())
		}
		rules.fail(nil, nil)
		time.Sleep(time.Second)
		synctest.Wait()
		if len(rules.rules[0].runs) != 1 || !strings.Contains(w.logs.String(), "rule claim recovered") {
			t.Errorf("돌아온 뒤: %+v\n%s", rules.rules[0].runs, w.logs.String())
		}
		if got := w.shutdown(); got != 0 { // 다음 확인을 기다리는 중
			t.Errorf("종료에 %s 걸렸다", got)
		}
	})
}

// claim과 이력 정리에서 panic이 나도 worker는 끝나지 않고 계속 시도한다.
func TestWorkerSurvivesQueuePanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rules := newQueue("r")
		rules.panics = true
		w := startWorker(t, eventsByHost(func(context.Context, string) ([]eventstore.MatchedGroup, error) { return nil, nil }), rules)
		time.Sleep(2*time.Minute + 500*time.Millisecond)
		rules.mu.Lock()
		if rules.claims != 121 || len(rules.prunes) != 3 {
			t.Errorf("claim %d번, 정리 %d번", rules.claims, len(rules.prunes))
		}
		rules.panics = false
		rules.mu.Unlock()
		time.Sleep(time.Second)
		w.shutdown()
		if len(rules.rules[0].runs) != 1 {
			t.Errorf("돌아온 뒤: %+v", rules.rules[0].runs)
		}
		logs := w.logs.String()
		for _, want := range []string{"rule worker panicked", `msg="rule claim failed" cause=panic`, `msg="rule run cleanup failed" cause=panic`} {
			if !strings.Contains(logs, want) {
				t.Errorf("로그에 %q가 없다", want)
			}
		}
		if strings.Contains(logs, "secret") {
			t.Errorf("로그 = %s", logs)
		}
	})
}

// 종료 신호를 언제 받아도 새로 맡지 않고, 맡은 규칙의 결과를 기록해 lease를 푼 뒤 10초 안에 끝난다.
func TestWorkerShutdown(t *testing.T) {
	quick := func(context.Context, string) ([]eventstore.MatchedGroup, error) { return nil, nil }
	untilDeadline := func(ctx context.Context) {
		deadline, _ := ctx.Deadline()
		time.Sleep(time.Until(deadline) - time.Millisecond)
	}
	for _, tt := range []struct {
		name   string
		events eventsByHost
		setup  func(*memoryQueue)
		code   string // 기록된 결과
		runs   int
		most   time.Duration
	}{
		{"평가 중", func(ctx context.Context, _ string) ([]eventstore.MatchedGroup, error) { return untilDone(ctx) }, nil, "canceled", maxRunning, 0},
		{"기한을 무시하는 평가 중", func(context.Context, string) ([]eventstore.MatchedGroup, error) {
			time.Sleep(time.Minute)
			return nil, nil
		}, nil, "canceled", maxRunning, 0},
		{"기록 중", quick, func(q *memoryQueue) {
			q.complete = func(ctx context.Context, _, _ string) error { untilDeadline(ctx); return ctx.Err() }
		}, "", maxRunning, completeTimeout},
		{"맡는 중", quick, func(q *memoryQueue) { q.claiming = claimTimeout - time.Millisecond }, "canceled", 1, claimTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rules := newQueue("a", "b", "c", "d")
				if tt.setup != nil {
					tt.setup(rules)
				}
				w := startWorker(t, tt.events, rules)
				time.Sleep(500 * time.Millisecond)
				if got := w.shutdown(); got > tt.most {
					t.Errorf("종료에 %s 걸렸다", got)
				}
				runs := 0
				for _, r := range rules.rules {
					runs += len(r.runs)
					if !r.leased.IsZero() {
						t.Errorf("%s: lease가 남았다", r.Name)
					}
					for _, run := range r.runs {
						if run.ErrorCode != tt.code {
							t.Errorf("%s: error_code = %q, want %q", r.Name, run.ErrorCode, tt.code)
						}
					}
				}
				if runs != tt.runs {
					t.Errorf("%d번 기록했다, want %d", runs, tt.runs)
				}
				synctest.Wait()
				claims := rules.claims
				time.Sleep(2 * time.Minute) // 끝난 뒤에는 맡지 않는다. 기한을 무시한 쿼리도 이 사이에 끝난다.
				synctest.Wait()
				if rules.claims != claims {
					t.Error("종료한 뒤에 규칙을 맡았다")
				}
			})
		})
	}
	if budget := claimTimeout + completeTimeout + failureTimeout; budget > 5*time.Second {
		t.Errorf("종료에 최대 %s 걸린다", budget)
	}
	if claimTimeout+EvaluateTimeout+completeTimeout+failureTimeout >= Lease {
		t.Error("claim부터 기록까지가 lease보다 길다")
	}
}
