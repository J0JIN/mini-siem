package main

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"minisiem/internal/event"
)

const (
	maxRetries = 8
	// 응답을 받지 못했으면 DB가 아직 저장 중일 수 있어, API가 503에 주는 값만큼 기다렸다가 다시 보낸다.
	defaultRetryAfter = 5 * time.Second
	// API는 본문을 5초 안에 받고 10초 안에 응답한다.
	requestTimeout = 20 * time.Second
)

var errInterrupted = errors.New("중단 요청")

// stats는 이벤트 수를 센다. sent = accepted + rejected + unconfirmed다.
type stats struct {
	sent, accepted, rejected, duplicates, unconfirmed int
	retries                                           int
	elapsed                                           time.Duration
	failure                                           error            // 실행을 멈추게 한 첫 오류
	rejection                                         *event.Rejection // 거부 이유의 예
}

// counts는 bulk 응답과 저장 실패의 details에 있는 건수다.
type counts struct {
	Accepted   int               `json:"accepted"`
	Stored     int               `json:"stored"`
	Rejected   int               `json:"rejected"`
	Duplicates int               `json:"duplicates"`
	Errors     []event.Rejection `json:"errors"`
}

type reply struct {
	status     int
	retryAfter time.Duration
	counts
	Code    string `json:"code"`
	Details counts `json:"details"`
}

type sender struct {
	client      *http.Client
	url         string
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
		if !sleep(ctx, due-time.Since(start)) {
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
	for {
		rep, err := s.post(key, body)
		if err == nil && rep.status == http.StatusOK && rep.Accepted+rep.Rejected == n {
			res.accepted, res.rejected, res.duplicates = rep.Accepted, rep.Rejected, rep.Duplicates
			res.setRejection(rep.Errors)
			return res
		}

		wait, retry := defaultRetryAfter, err != nil
		if err == nil {
			err = fmt.Errorf("HTTP %d %s", rep.status, rep.Code)
			wait = rep.retryAfter
			switch rep.status {
			case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable:
				retry = true
			}
			// 저장에 실패한 요청도 일부는 저장이 확인됐을 수 있다. 다음 시도가 건수를 주지 않아도 잊지 않는다.
			if d := rep.Details; d.Stored+d.Duplicates+d.Rejected > res.accepted+res.rejected {
				res.accepted, res.rejected, res.duplicates = d.Stored+d.Duplicates, d.Rejected, d.Duplicates
				res.setRejection(d.Errors)
			}
			if rep.Code == "all_events_rejected" && res.rejected == n {
				return res
			}
		}
		if retry && res.retries < maxRetries {
			if sleep(ctx, wait) {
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

// post는 요청을 한 번 보낸다. 중단해도 저장 결과를 알 수 있게 응답은 끝까지 기다린다.
func (s sender) post(key string, body []byte) (reply, error) {
	req, err := http.NewRequest(http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Idempotency-Key", key)
	resp, err := s.client.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return reply{}, err
	}
	var rep reply
	// 다른 서버의 응답이면 해석되지 않는다. 건수가 0으로 남아 실패로 처리된다.
	if json.Unmarshal(data, &rep) != nil {
		rep = reply{}
	}
	rep.status, rep.retryAfter = resp.StatusCode, defaultRetryAfter
	if sec, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && sec >= 0 {
		rep.retryAfter = time.Duration(sec) * time.Second
	}
	return rep, nil
}

// sleep은 d가 지나면 true, 그 전에 ctx가 끝나면 false를 반환한다.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
	return ctx.Err() == nil
}
