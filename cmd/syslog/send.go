package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"time"

	"minisiem/internal/bulk"
	"minisiem/internal/event"
)

const (
	// 첫 메시지를 받은 뒤 이만큼 모아서 보낸다. 규칙은 15초마다 돌므로 1초는 늦지 않고, 초당 요청이 하나를 넘지 않아
	// ClickHouse에 작은 part가 쌓이지 않는다. 몰릴 때는 기다리지 않고 아래의 크기까지 채운다.
	batchDelay = time.Second
	// 요청 본문의 목표 크기다. 마지막 메시지(되풀이하면 약 6MiB)만큼 넘어도 API의 한도 16MiB 안이다.
	maxBatchBytes = 4 << 20

	// 끝낼 때 남은 것을 보내는 시간이다. 한 번 실패해 5초를 기다린 뒤 다시 보낼 수 있다.
	drainTimeout = 15 * time.Second

	// 같은 이유로 재시도가 이어지면 이 횟수마다 한 번만 로그를 남긴다.
	retryLogEvery = 12
)

// batch는 요청 하나로 보낼 이벤트들이다.
type batch struct {
	key      string
	body     []byte
	events   int
	messages int
	repeats  int // 상한까지만 센 반복 메시지
}

func (b *batch) full() bool {
	return b.events+maxRepeat > event.MaxBulkEvents || len(b.body) >= maxBatchBytes
}

func (b *batch) add(m message) {
	line, count := m.encode()
	if count > maxRepeat {
		count = maxRepeat
		b.repeats++
	}
	if count > 0 {
		b.messages++
	}
	b.events += count
	for range count {
		b.body = append(b.body, line...)
	}
}

// send는 두 큐가 닫히고 빌 때까지 한 번에 한 묶음씩 보낸다. ctx가 끝나고 drainTimeout이 지나면 보내지 않고 세기만 한다.
func (s *server) send(ctx context.Context) (unsent int) {
	drain, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		bulk.Sleep(drain, drainTimeout)
		cancel()
	})()

	run := rand.Text() // 다시 켜도 키가 겹치지 않는다.
	tcp, udp := s.tcp, s.udp
	for n := 0; tcp != nil || udp != nil; n++ {
		b := batch{key: fmt.Sprintf("syslog-%s-%d", run, n)}
		var delay <-chan time.Time
	collect:
		for (tcp != nil || udp != nil) && !b.full() {
			var m message
			var ok bool
			select {
			case m, ok = <-tcp:
				if !ok {
					tcp = nil
					continue
				}
			case m, ok = <-udp:
				if !ok {
					udp = nil
					continue
				}
				s.udpBytes.Add(-int64(len(m.data)))
			case <-delay:
				break collect
			}
			b.add(m)
			if delay == nil && b.events > 0 {
				delay = time.After(batchDelay)
			}
		}
		if b.repeats > 0 {
			s.logger.Warn("repeated messages counted only up to the limit", "messages", b.repeats, "limit", maxRepeat)
		}
		if b.events > 0 && !s.post(drain, b) {
			unsent += b.messages
		}
	}
	return unsent
}

// post는 결과가 확인될 때까지 같은 키와 같은 본문으로 보낸다. ctx가 먼저 끝나면 false다.
func (s *server) post(ctx context.Context, b batch) bool {
	var last string
	for attempt := 0; ctx.Err() == nil; attempt++ {
		rep, err := bulk.Post(s.client, s.url, s.token, b.key, b.body)
		wait := bulk.DefaultRetryAfter
		if err == nil {
			switch {
			case rep.Complete(b.events):
				s.logResult(b, rep.Counts)
				return true
			case rep.AllRejected(b.events):
				s.logResult(b, rep.Details)
				return true
			case rep.Status == http.StatusUnprocessableEntity:
				// DB가 값을 받지 않아 다시 보내도 같다. 기다리면 뒤의 메시지를 모두 막는다.
				s.logger.Error("batch refused by the database, events lost", "code", rep.Code, "messages", b.messages,
					"events", b.events, "stored", rep.Details.Stored, "duplicates", rep.Details.Duplicates)
				return true
			}
			err = fmt.Errorf("HTTP %d %s", rep.Status, rep.Code)
			if rep.Unauthorized() {
				err = fmt.Errorf("%w: check the ingest token in %s", err, bulk.TokenEnv)
			}
			// 404처럼 주소가 틀린 때도 버리지 않고 기다린다. 끝내면 쌓인 메시지가 사라진다.
			wait = rep.RetryAfter
		}
		if attempt%retryLogEvery == 0 || err.Error() != last {
			s.logger.Warn("send failed, retrying", "messages", b.messages, "attempt", attempt+1, "cause", err.Error())
		}
		last = err.Error()
		bulk.Sleep(ctx, wait)
	}
	return false
}

func (s *server) logResult(b batch, res bulk.Counts) {
	if res.Rejected > 0 {
		// 이유에는 필드 이름만 있고 입력값은 없다.
		var reason string
		if len(res.Errors) > 0 {
			reason = res.Errors[0].Errors.Error()
		}
		s.logger.Warn("events rejected and lost", "rejected", res.Rejected, "first_reason", reason)
	}
	s.logger.Info("batch confirmed", "messages", b.messages,
		"accepted", res.Accepted, "duplicates", res.Duplicates, "rejected", res.Rejected)
}
