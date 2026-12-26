package main

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"minisiem/internal/bulk"
	"minisiem/internal/event"
)

const maxRetries = 8

// 요청마다 같은 안내를 되풀이하지 않는다.
var tokenNotice sync.Once

var errInterrupted = errors.New("중단 요청")

// stats는 이벤트 수를 센다. sent = accepted + rejected + unconfirmed다.
type stats struct {
	sent, accepted, rejected, duplicates, unconfirmed int
	retries                                           int
	elapsed                                           time.Duration
	failure                                           error            // 실행을 멈추게 한 첫 오류
	rejection                                         *event.Rejection // 거부 이유의 예
}

type sender struct {
	client      *http.Client
	url         string
	token       string
	gen         generator
	batch       int
	concurrency int
	rate        int // 초당 이벤트 수. 0이면 제한하지 않는다.
}

// run은 모든 이벤트를 보내고 결과를 센다. ctx가 끝나거나 요청 하나가 끝내 실패하면 새 요청과 재시도를 멈추고,
// 이미 보낸 요청의 응답만 기다린다.
func (s sender) run(ctx context.Context) stats {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	start := time.Now()
	// 실행마다 키가 달라야 한다. 같으면 같은 이벤트를 일부러 다시 넣을 때 중복으로 버려진다.
	runKey := cryptorand.Text()

	var (
		total stats
		mu    sync.Mutex
		wg    sync.WaitGroup
	)
	batches := make(chan int)
	for range s.concurrency {
		wg.Go(func() {
			for first := range batches {
				if ctx.Err() != nil {
					continue
				}
				n := min(s.batch, s.gen.count-first)
				res := s.send(ctx, fmt.Sprintf("%s-%d", runKey, first), s.gen.body(first, n), n)
				if res.failure != nil {
					cancel()
				}
				mu.Lock()
				total.add(res)
				mu.Unlock()
			}
		})
	}
	for first := 0; first < s.gen.count; first += s.batch {
		var due time.Duration
		if s.rate > 0 {
			// batch의 마지막 이벤트를 기준으로 해야 첫 batch만큼 앞서 나가지 않는다.
			due = time.Duration(float64(min(first+s.batch, s.gen.count)) / float64(s.rate) * float64(time.Second))
		}
		if !bulk.Sleep(ctx, due-time.Since(start)) {
			break
		}
		select {
		case batches <- first:
		case <-ctx.Done():
		}
	}
	close(batches)
	wg.Wait()
	total.elapsed = time.Since(start)
	return total
}

func (t *stats) add(res stats) {
	t.sent += res.sent
	t.accepted += res.accepted
	t.rejected += res.rejected
	t.duplicates += res.duplicates
	t.unconfirmed += res.unconfirmed
	t.retries += res.retries
	// 다른 요청의 실패로 멈춘 재시도보다 원래 오류를 남긴다.
	if t.failure == nil || errors.Is(t.failure, errInterrupted) && res.failure != nil {
		t.failure = res.failure
	}
	if t.rejection == nil {
		t.rejection = res.rejection
	}
}

// send는 요청 하나를 결과가 확인될 때까지 같은 키와 같은 본문으로 보낸다.
func (s sender) send(ctx context.Context, key string, body []byte, n int) stats {
	res := stats{sent: n}
	refused := 0 // 토큰이 틀려 다시 보낸 횟수. 이벤트의 실패가 아니므로 maxRetries에 넣지 않는다.
	for {
		rep, err := bulk.Post(s.client, s.url, s.token, key, body)
		if err == nil && rep.Complete(n) {
			res.accepted, res.rejected, res.duplicates = rep.Accepted, rep.Rejected, rep.Duplicates
			res.setRejection(rep.Errors)
			return res
		}

		wait, retry := bulk.DefaultRetryAfter, err != nil
		if err == nil {
			err = fmt.Errorf("HTTP %d %s", rep.Status, rep.Code)
			wait, retry = rep.RetryAfter, rep.Retryable()
			if rep.Unauthorized() {
				retry = true
				refused++
				tokenNotice.Do(func() {
					fmt.Fprintf(os.Stderr, "HTTP %d: 수집 토큰이 맞지 않아 기다립니다. 멈추고 %s을 고친 뒤 다시 실행하세요.\n", rep.Status, bulk.TokenEnv)
				})
			}
			// 저장에 실패한 요청도 일부는 저장이 확인됐을 수 있다. 다음 시도가 건수를 주지 않아도 잊지 않는다.
			if d := rep.Details; d.Stored+d.Duplicates+d.Rejected > res.accepted+res.rejected {
				res.accepted, res.rejected, res.duplicates = d.Stored+d.Duplicates, d.Rejected, d.Duplicates
				res.setRejection(d.Errors)
			}
			if rep.AllRejected(n) {
				return res
			}
		}
		if retry && res.retries-refused < maxRetries {
			if bulk.Sleep(ctx, wait) {
				res.retries++
				continue
			}
			err = fmt.Errorf("%w으로 재시도하지 않음: %w", errInterrupted, err)
		}
		res.failure = err
		res.unconfirmed = n - res.accepted - res.rejected
		return res
	}
}

func (t *stats) setRejection(errs []event.Rejection) {
	if len(errs) > 0 {
		t.rejection = &errs[0]
	}
}
