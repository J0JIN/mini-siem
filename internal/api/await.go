package api

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"
)

const (
	// 요청 하나의 전체 시간이다. HTTP 쓰기 제한의 기본값 10초 안에 오류 응답까지 보내야 한다.
	// 본문을 읽는 데 HTTP 읽기 제한의 기본값 5초를 다 써도 저장소에 4초가 남는다.
	requestTimeout = 9 * time.Second
	// 드라이버는 handshake 중에 기한을 무시한다. 기한이 지나면 이만큼만 더 기다리고 응답한다.
	storeGrace    = 500 * time.Millisecond
	responseLimit = requestTimeout + time.Second
	// 짧은 요청이 몰렸을 때 바로 거절하지 않으려고 자리를 잠깐만 기다린다.
	slotWait = time.Second
)

// await는 저장소 호출인 call의 결과를 기다린다. release는 호출이 실제로 끝나야 실행해 자리를 비운다.
// 저장소가 기한을 무시하면 결과를 기다리지 않고 빈 값과 ctx의 오류를 반환한다.
func await[T any](ctx context.Context, logger *slog.Logger, release func(), call func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer release()
		var res result
		// net/http는 이 고루틴의 panic을 막아 주지 않아 프로세스 전체가 끝난다. panic 값에는 입력이 들어갈 수 있어 버린다.
		defer func() {
			if recover() != nil {
				logger.Error("event store panicked", "stack", string(debug.Stack()))
				res.err = errors.New("panic")
			}
			done <- res
		}()
		res.value, res.err = call()
	}()

	select {
	case res := <-done:
		return res.value, res.err
	case <-ctx.Done():
	}
	select {
	case res := <-done:
		return res.value, res.err
	case <-time.After(storeGrace):
		var zero T
		return zero, ctx.Err()
	}
}
