package detection

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"sync"
	"time"

	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/search"
)

const (
	// maxRunning은 worker 하나가 동시에 평가하는 규칙 수다. 쿼리마다 메모리 상한이 256MiB라 worker마다 최대 768MiB를 쓴다.
	// 실행은 최대 9초(평가와 기록의 제한 시간)이므로, 모두 가장 오래 걸려도 규칙 9개는 scheduleSlack 안에 끝난다.
	maxRunning = 3
	// pollInterval은 맡을 규칙이 없거나 PostgreSQL에 접속하지 못할 때 다시 확인하는 간격이다.
	pollInterval = time.Second
	claimTimeout = 2 * time.Second
	// 정리는 이 간격마다 한 묶음만 지운다.
	pruneInterval = time.Minute
	pruneTimeout  = 5 * time.Second
	// logInterval 안에 같은 로그를 다시 남기지 않는다.
	logInterval = time.Minute
)

// RuleQueue는 worker가 쓰는 규칙 저장소다. 계약은 metastore.Store를 따른다.
type RuleQueue interface {
	ClaimRule(ctx context.Context, lease time.Duration) (metastore.Claim, bool, error)
	PruneRuns(ctx context.Context) error
	Completer
}

// RunWorker는 ctx가 끝날 때까지 실행할 때가 된 규칙을 맡아 실행한다. DB에 접속하지 못해도 끝나지 않고 계속 시도한다.
//
// ctx가 끝나면 새로 맡지 않고, 평가를 취소하고, 결과를 기록해 lease를 푼 뒤 반환한다. claim과 기록의 제한 시간을
// 모두 써도 4.5초다. 기한을 무시한 쿼리는 기다리지 않는다.
func RunWorker(ctx context.Context, logger *slog.Logger, events EventStore, rules RuleQueue) {
	logger = slog.New(throttle{Handler: logger.Handler(), seen: &seen{at: map[string]time.Time{}}})
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { pruneRuns(ctx, logger, rules) })

	slots := make(chan struct{}, maxRunning)
	failing := false
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		case <-time.After(scheduleSlack):
			logger.Error("rule queries are not finishing", "running", maxRunning)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		claim, ok, err := claimRule(ctx, logger, rules)
		if err != nil {
			logger.Error("rule claim failed", "cause", err.Error())
		} else if failing {
			logger.Info("rule claim recovered")
		}
		failing = err != nil
		if !ok {
			<-slots
			sleep(ctx, pollInterval)
			continue
		}
		wg.Go(func() {
			start := time.Now()
			query := &detachedEvents{store: events, logger: logger.With("rule_id", claim.ID)}
			// 실패는 Execute가 기록하고 로그로 남긴다.
			_, _ = Execute(ctx, logger, query, rules, claim)
			if delay := claim.StartedAt.Sub(claim.DueAt) + time.Since(start); delay > scheduleSlack {
				logger.Warn("rule ran late", "rule_id", claim.ID, "delay_ms", delay.Milliseconds())
			}
			// 기한을 무시한 쿼리도 실제로 끝나야 자리를 비운다. 종료할 때는 기다리지 않는다.
			go func() { query.running.Wait(); <-slots }()
		})
	}
}

// claimRule은 종료 신호가 와도 끝까지 맡는다. 중간에 취소하면 DB에는 반영돼 lease만 남을 수 있다.
func claimRule(ctx context.Context, logger *slog.Logger, rules RuleQueue) (claim metastore.Claim, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	err = guard(logger, func() (err error) {
		claim, ok, err = rules.ClaimRule(ctx, Lease)
		return err
	})
	return claim, ok, err
}

func pruneRuns(ctx context.Context, logger *slog.Logger, rules RuleQueue) {
	for ctx.Err() == nil {
		pruneCtx, cancel := context.WithTimeout(ctx, pruneTimeout)
		err := guard(logger, func() error { return rules.PruneRuns(pruneCtx) })
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Error("rule run cleanup failed", "cause", err.Error())
		}
		sleep(ctx, pruneInterval)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// guard는 call의 panic을 오류로 바꾼다. panic 값에는 입력이 들어갈 수 있어 버리고 stack만 남긴다.
func guard(logger *slog.Logger, call func() error) (err error) {
	defer func() {
		if recover() != nil {
			logger.Error("rule worker panicked", "stack", string(debug.Stack()))
			err = errors.New("panic")
		}
	}()
	return call()
}

// detachedEvents는 규칙 하나의 평가 쿼리를 다른 고루틴에서 실행한다. 드라이버가 접속 중에 기한을 무시해도 평가는 제때 끝난다.
type detachedEvents struct {
	store   EventStore
	logger  *slog.Logger
	running sync.WaitGroup
}

func (e *detachedEvents) MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]eventstore.MatchedGroup, error) {
	type result struct {
		groups []eventstore.MatchedGroup
		err    error
	}
	done := make(chan result, 1)
	e.running.Go(func() {
		var res result
		res.err = guard(e.logger, func() (err error) {
			res.groups, err = e.store.MatchGroups(ctx, filter, by, distinct, scope, threshold, limit)
			return err
		})
		done <- res
	})
	select {
	case res := <-done:
		return res.groups, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// throttle은 메시지, 규칙, 원인이 같은 로그를 logInterval에 한 번만 남긴다. DB가 끊기면 같은 오류가 계속 반복된다.
type throttle struct {
	slog.Handler
	attrs string // With로 붙인 속성
	seen  *seen
}

type seen struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (t throttle) WithAttrs(attrs []slog.Attr) slog.Handler {
	t.Handler = t.Handler.WithAttrs(attrs)
	t.attrs += fmt.Sprint(attrs)
	return t
}

func (t throttle) Handle(ctx context.Context, r slog.Record) error {
	key := r.Message + t.attrs
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "rule_id" || a.Key == "cause" {
			key += a.String()
		}
		return true
	})
	t.seen.mu.Lock()
	maps.DeleteFunc(t.seen.at, func(_ string, at time.Time) bool { return r.Time.Sub(at) >= logInterval })
	_, repeated := t.seen.at[key]
	if !repeated {
		t.seen.at[key] = r.Time
	}
	t.seen.mu.Unlock()
	if repeated {
		return nil
	}
	return t.Handler.Handle(ctx, r)
}
