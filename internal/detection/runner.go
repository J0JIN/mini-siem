package detection

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
)

const (
	// EvaluateTimeout은 평가 한 번의 제한 시간이다. HTTP 쓰기 제한의 기본값 10초 안에 결과를 기록하고 응답할 시간을 남긴다.
	EvaluateTimeout = 6500 * time.Millisecond
	// completeTimeout은 결과를 기록하는 제한 시간이다. 평가의 제한 시간이나 취소와 관계없이 따로 센다.
	completeTimeout = 2 * time.Second
	// failureTimeout은 결과를 기록하지 못했을 때 실패만 남기는 제한 시간이다. 앞의 기록이 시간을 다 썼어도 따로 센다.
	failureTimeout = 500 * time.Millisecond
	// Lease는 claim, 평가, 기록에 제한 시간을 모두 써도 걸리는 약 11.5초의 두 배쯤이다.
	// 기록하지 못하고 끝나면 규칙은 이만큼만 멈춘다.
	Lease = 20 * time.Second
)

// Completer는 실행 결과를 기록한다. 계약은 metastore.Store를 따른다.
type Completer interface {
	CompleteRule(ctx context.Context, claim metastore.Claim, result metastore.Result) error
}

// EvaluationError는 평가가 실패했다는 뜻이다. 실패한 실행으로 기록을 마친 뒤 반환한다.
type EvaluationError struct{ Err error }

func (e *EvaluationError) Error() string { return "evaluate rule: " + e.Err.Error() }
func (e *EvaluationError) Unwrap() error { return e.Err }

// Execute는 맡은 규칙을 평가하고 결과를 기록해 lease를 푼다. ctx가 끝나거나 평가가 panic으로 끝나도 기록은 한다.
// 평가가 실패하면 *EvaluationError를, 기록하지 못하면 CompleteRule의 오류를 반환한다.
func Execute(ctx context.Context, logger *slog.Logger, events EventStore, rules Completer, claim metastore.Claim) (Evaluation, error) {
	logger = logger.With("rule_id", claim.ID)
	evalCtx, cancel := context.WithTimeout(ctx, EvaluateTimeout)
	var res Evaluation
	evalErr := guard(logger, func() (err error) {
		res, err = Evaluate(evalCtx, events, claim.Rule, claim.StartedAt)
		return err
	})
	cancel()
	result := metastore.Result{Detections: res.Detections}
	if evalErr != nil {
		result = metastore.Result{ErrorCode: errorCode(evalErr)}
		logger.Error("rule evaluation failed", "cause", result.ErrorCode)
	} else if res.Truncated {
		logger.Warn("rule matched too many groups", "max_groups", MaxGroups)
	}

	complete := func(timeout time.Duration, result metastore.Result) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		return guard(logger, func() error { return rules.CompleteRule(ctx, claim, result) })
	}
	err := complete(completeTimeout, result)
	if err != nil && !errors.Is(err, metastore.ErrLeaseLost) {
		// 저장할 수 없는 결과라도 실패로 남겨야 lease가 풀리고 다음 실행이 잡힌다.
		// 앞의 호출이 실제로는 기록됐다면 lease가 없어 아무것도 바뀌지 않는다.
		_ = complete(failureTimeout, metastore.Result{ErrorCode: "record_failed"})
	}
	if err != nil {
		// metastore의 오류에는 필드 이름과 이유만 있고 입력값, SQL, 주소가 없다.
		logger.Error("rule result not recorded", "cause", err.Error())
		return Evaluation{}, fmt.Errorf("record rule result: %w", err)
	}
	if evalErr != nil {
		return Evaluation{}, &EvaluationError{evalErr}
	}
	return res, nil
}

// errorCode는 rule_runs에 남길 분류다. eventstore의 오류는 가장 안쪽이 분류 이름이다.
func errorCode(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout):
		return "timeout"
	}
	for inner := err; inner != nil; inner = errors.Unwrap(inner) {
		err = inner
	}
	return err.Error()
}
