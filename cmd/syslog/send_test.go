package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/auth"
	"minisiem/internal/bulk"
	"minisiem/internal/event"
	"minisiem/internal/metastore"
)

const tokenValue = "TEST-TOKEN-VALUE"

// testToken은 tokenValue만 쓸 수 있는 토큰 저장소다.
type testToken struct{ api.MetaStore }

func (testToken) CheckIngestToken(_ context.Context, digest []byte) error {
	if !bytes.Equal(digest, auth.Digest(tokenValue)) {
		return metastore.ErrNotFound
	}
	return nil
}

// memoryStore는 id로 중복을 뺀다.
type memoryStore struct {
	ids      map[string]bool
	messages []string
}

func (m *memoryStore) WithoutDuplicates(_ context.Context, events []event.Event) (fresh []event.Event, err error) {
	for _, ev := range events {
		if !m.ids[ev.ID] {
			fresh = append(fresh, ev)
		}
	}
	return fresh, nil
}

func (m *memoryStore) Insert(_ context.Context, events []event.Event) (int, error) {
	for _, ev := range events {
		m.ids[ev.ID] = true
		m.messages = append(m.messages, ev.Message)
	}
	return len(events), nil
}

type request struct {
	at        time.Time
	key, body string
}

// fixture는 synctest 안에서 실제 API 처리기로 send를 돌린다.
type fixture struct {
	*server
	store     memoryStore
	api       http.Handler
	mu        sync.Mutex
	intercept func(w http.ResponseWriter, r *http.Request) error // nil이면 api가 응답한다.
	requests  []request
	logs      bytes.Buffer
	started   time.Time
	cancel    context.CancelFunc
	unsent    chan int
}

func (f *fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request{time.Now(), r.Header.Get("Idempotency-Key"), string(body)})
	rec := httptest.NewRecorder()
	if f.intercept == nil {
		f.api.ServeHTTP(rec, r)
	} else if err := f.intercept(rec, r); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

func inBubble(t *testing.T, name string, test func(t *testing.T, f *fixture)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := &fixture{store: memoryStore{ids: map[string]bool{}}, unsent: make(chan int, 1), started: time.Now()}
			f.server = newServer(&http.Client{Transport: f}, "http://test/api/v1/events/bulk", tokenValue, slog.New(slog.NewTextHandler(&f.logs, nil)))
			f.api = api.New(slog.New(slog.DiscardHandler), nil, nil, &f.store, nil, testToken{})
			var ctx context.Context
			ctx, f.cancel = context.WithCancel(t.Context())
			go func() { f.unsent <- f.send(ctx) }()
			test(t, f)
			if strings.Contains(f.logs.String(), tokenValue) || strings.Contains(f.logs.String(), "SECRET") {
				t.Errorf("로그에 토큰이나 내용이 있다: %s", f.logs.String())
			}
		})
	})
}

// reply는 다음 요청부터 응답할 방법을 바꾼다.
func (f *fixture) reply(intercept func(http.ResponseWriter, *http.Request) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intercept = intercept
}

// pause는 d가 지나고 더 할 일이 없을 때까지 기다린다. 그 뒤에는 요청과 저장한 것을 읽어도 된다.
func (f *fixture) pause(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// put은 큐에 메시지를 넣는다. 자리가 없으면 기다린다.
func (f *fixture) put(texts ...string) {
	for _, text := range texts {
		f.tcp <- message{[]byte(text), time.Now(), sender, "tcp", whole}
	}
}

// stop은 받는 쪽이 모두 끝난 것처럼 큐를 닫고 보내지 못한 수를 반환한다.
func (f *fixture) stop() int {
	f.cancel()
	close(f.tcp)
	close(f.udp)
	return <-f.unsent
}

func (f *fixture) wantStored(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(f.store.messages, want) {
		t.Errorf("저장 %q, want %q\n%s", f.store.messages, want, f.logs.String())
	}
}

func respond(status int, body string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return nil
	}
}

func TestBatches(t *testing.T) {
	inBubble(t, "적으면 1초 모아서", func(t *testing.T, f *fixture) {
		f.put("<1>a")
		f.pause(batchDelay / 2)
		f.packet([]byte("<1>b"), sender)
		f.pause(batchDelay)
		if len(f.requests) != 1 || f.requests[0].at.Sub(f.started) != batchDelay || f.udpBytes.Load() != 0 {
			t.Errorf("%+v", f.requests)
		}
		f.put("\n", "<1>c")
		f.pause(2 * batchDelay)
		if n := f.stop(); n != 0 || len(f.requests) != 2 || f.requests[0].key == f.requests[1].key {
			t.Errorf("못 보낸 것 %d, %+v", n, f.requests)
		}
		f.wantStored(t, "a", "b", "c")
	})
	inBubble(t, "몰리면 크게", func(t *testing.T, f *fixture) {
		for range event.MaxBulkEvents + 10 {
			f.put("<1>a")
		}
		f.pause(batchDelay)
		big := "<1>" + strings.Repeat("x", 30<<10)
		for range 200 {
			f.put(big)
		}
		f.pause(batchDelay)
		f.stop()
		// 수의 한도는 되풀이하는 메시지가 넘지 않게 여유를 둔다. 크기의 한도로도 나뉜다.
		if n := strings.Count(f.requests[0].body, "\n"); n != event.MaxBulkEvents-maxRepeat+1 || f.requests[0].at != f.started {
			t.Errorf("첫 요청 %d건, %s 뒤", n, f.requests[0].at.Sub(f.started))
		}
		for _, r := range f.requests {
			if len(r.body) > maxBatchBytes+event.MaxEventBytes {
				t.Errorf("본문 %d바이트", len(r.body))
			}
		}
		if len(f.requests) != 5 || len(f.store.messages) != event.MaxBulkEvents+210 {
			t.Errorf("요청 %d번, %d건 저장", len(f.requests), len(f.store.messages))
		}
	})
	inBubble(t, "TCP가 몰려도 UDP를 보냄", func(t *testing.T, f *fixture) {
		go func() {
			for range 5 * event.MaxBulkEvents {
				f.put("<1>flood")
			}
		}()
		for range 100 {
			f.packet([]byte("<1>udp"), sender)
		}
		f.pause(10 * batchDelay)
		f.stop()
		if n := strings.Count(f.requests[0].body, "<1>udp"); n != 100 || len(f.store.messages) != 5*event.MaxBulkEvents+100 {
			t.Errorf("첫 요청의 UDP %d건, %d건 저장", n, len(f.store.messages))
		}
	})
	inBubble(t, "반복 상한", func(t *testing.T, f *fixture) {
		f.put("<38>1 - h sshd - - - message repeated 5000 times: [ " + failedLogin + "]")
		f.pause(2 * batchDelay)
		f.stop()
		if len(f.store.messages) != maxRepeat || !strings.Contains(f.logs.String(), "counted only up to the limit") {
			t.Errorf("%d건, %s", len(f.store.messages), f.logs.String())
		}
	})
}

func TestResponses(t *testing.T) {
	// 결과를 모르거나 나중에 되는 응답이면 같은 키와 본문으로 끝없이 다시 보내고 뒤의 메시지는 기다린다.
	for name, c := range map[string]struct {
		reply func(http.ResponseWriter, *http.Request) error
		wait  time.Duration
		log   string
	}{
		"연결 실패": {func(http.ResponseWriter, *http.Request) error { return errors.New("refused") }, bulk.DefaultRetryAfter, "refused"},
		"401":   {respond(401, `{"code":"invalid_token"}`), bulk.DefaultRetryAfter, "check the ingest token in " + bulk.TokenEnv},
		"403":   {respond(403, ""), bulk.DefaultRetryAfter, "check the ingest token in " + bulk.TokenEnv},
		"404":   {respond(404, "SECRET"), bulk.DefaultRetryAfter, "HTTP 404"},
		"429": {func(w http.ResponseWriter, _ *http.Request) error {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
			return nil
		}, 2 * time.Second, "HTTP 429"},
		"500":        {respond(500, ""), bulk.DefaultRetryAfter, "HTTP 500"},
		"503":        {respond(503, `{"code":"storage_failed"}`), bulk.DefaultRetryAfter, "storage_failed"},
		"건수가 다른 200": {respond(200, `{"accepted":1}`), bulk.DefaultRetryAfter, "HTTP 200"},
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.reply(c.reply)
			f.put("<1>SECRET a", "<1>SECRET b")
			f.pause(batchDelay + 20*c.wait + time.Millisecond)
			f.put("<1>later")
			synctest.Wait()
			if len(f.requests) != 21 {
				t.Fatalf("요청 %d번", len(f.requests))
			}
			for i, r := range f.requests {
				if r.key != f.requests[0].key || r.body != f.requests[0].body || r.at.Sub(f.requests[0].at) != time.Duration(i)*c.wait {
					t.Fatalf("%d번째 요청이 다르다: %+v", i, r)
				}
			}
			if n := strings.Count(f.logs.String(), "retrying"); n != 2 || !strings.Contains(f.logs.String(), c.log) {
				t.Errorf("경고 %d번: %s", n, f.logs.String())
			}
			f.reply(nil)
			f.pause(c.wait + 2*batchDelay)
			if n := f.stop(); n != 0 {
				t.Errorf("못 보낸 것 %d", n)
			}
			f.wantStored(t, "SECRET a", "SECRET b", "later")
		})
	}
	inBubble(t, "저장했지만 응답을 받지 못함", func(t *testing.T, f *fixture) {
		f.reply(func(_ http.ResponseWriter, r *http.Request) error {
			f.intercept = nil
			f.api.ServeHTTP(httptest.NewRecorder(), r)
			return errors.New("reset")
		})
		f.put("<1>a", "<1>a")
		f.pause(batchDelay + 2*bulk.DefaultRetryAfter)
		f.stop()
		f.wantStored(t, "a", "a")
		if len(f.requests) != 2 || !strings.Contains(f.logs.String(), "duplicates=2") {
			t.Errorf("%s", f.logs.String())
		}
	})
	// 너무 오래 쌓여 있었으면 API가 거부한다. 다시 보내지 않고 수를 남긴다.
	inBubble(t, "일부 거부, 모두 거부", func(t *testing.T, f *fixture) {
		old := message{[]byte("<1>SECRET"), time.Now().Add(-event.Retention - time.Hour), sender, "tcp", whole}
		f.tcp <- old
		f.put("<1>a")
		f.pause(2 * batchDelay)
		f.tcp <- old
		f.tcp <- old
		f.pause(2 * batchDelay)
		f.put("<1>b")
		if n := f.stop(); n != 0 || len(f.requests) != 3 {
			t.Errorf("못 보낸 것 %d, 요청 %d번", n, len(f.requests))
		}
		f.wantStored(t, "a", "b")
		for _, want := range []string{"rejected and lost\" rejected=1 first_reason=\"timestamp: is older", "rejected and lost\" rejected=2 first_reason"} {
			if !strings.Contains(f.logs.String(), want) {
				t.Errorf("%q가 없다: %s", want, f.logs.String())
			}
		}
	})
	inBubble(t, "DB가 값을 거부", func(t *testing.T, f *fixture) {
		f.reply(respond(422, `{"code":"storage_rejected","details":{"stored":1}}`))
		f.put("<1>a", "<1>b")
		f.pause(2 * batchDelay)
		f.reply(nil)
		f.put("<1>c")
		f.stop()
		f.wantStored(t, "c")
		if !strings.Contains(f.logs.String(), "events lost") || !strings.Contains(f.logs.String(), "messages=2 events=2 stored=1") {
			t.Error(f.logs.String())
		}
	})
}

func TestStop(t *testing.T) {
	inBubble(t, "남은 것을 모으지 않고 보냄", func(t *testing.T, f *fixture) {
		f.put("<1>a")
		f.packet([]byte("<1>b"), sender)
		at := time.Now()
		if n := f.stop(); n != 0 || time.Since(at) != 0 {
			t.Errorf("못 보낸 것 %d, %s", n, time.Since(at))
		}
		slices.Sort(f.store.messages)
		f.wantStored(t, "a", "b")
	})
	inBubble(t, "한 번 실패해도 보냄", func(t *testing.T, f *fixture) {
		f.reply(func(http.ResponseWriter, *http.Request) error { f.intercept = nil; return errors.New("refused") })
		f.put("<1>a")
		if n := f.stop(); n != 0 {
			t.Errorf("못 보낸 것 %d", n)
		}
		f.wantStored(t, "a")
	})
	inBubble(t, "API가 멈춤", func(t *testing.T, f *fixture) {
		f.reply(respond(503, ""))
		f.put("<1>a", "<1>b", "\n")
		f.pause(2 * batchDelay)
		// 큐가 차서 기다리는 연결의 메시지까지 센다.
		for i := range 5 {
			f.packet(fmt.Appendf(nil, "<1>%d", i), sender)
		}
		blocked := make(chan struct{})
		go func() {
			defer close(blocked)
			for range tcpQueue + 7 {
				f.put("<1>c")
			}
		}()
		f.pause(time.Minute)
		at := time.Now()
		f.cancel()
		go func() { <-blocked; close(f.tcp); close(f.udp) }()
		if n := <-f.unsent; n != 2+5+tcpQueue+7 || time.Since(at) != drainTimeout {
			t.Errorf("못 보낸 것 %d, %s", n, time.Since(at))
		}
	})
}
