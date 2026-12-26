//go:build !windows

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/event"
)

// lockedStore는 저장한 이벤트를 모은다.
type lockedStore struct {
	mu     sync.Mutex
	events []event.Event
}

func (s *lockedStore) WithoutDuplicates(_ context.Context, events []event.Event) ([]event.Event, error) {
	return events, nil
}

func (s *lockedStore) Insert(_ context.Context, events []event.Event) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, events...)
	return len(events), nil
}

func (s *lockedStore) all() []event.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.events
}

// Ctrl+C를 받으면 남은 것을 보내고, 보낼 수 없으면 몇 건인지 남기고 1로 끝난다. Windows에서는 다른 프로세스에 Ctrl+C를 보낼 수 없다.
func TestSignal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	store := &lockedStore{}
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, store, nil, testToken{})
	requested, release := make(chan struct{}), make(chan struct{})
	server := serve(t, ctx, "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		<-release
		handler.ServeHTTP(w, r)
	}))
	c := start(t, ctx, "http://"+server.Addr)
	write(t, dial(t, "tcp", c.tcp), "<13>a\n")
	<-requested // 프로그램이 메시지를 받아 보냈다.
	if err := c.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	// 새 연결을 받지 않으면 끝내는 중이다.
	eventually(t, ctx, "종료 시작", func() bool {
		conn, err := net.Dial("tcp", c.tcp)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})
	close(release)
	if err := c.Wait(); err != nil || len(store.all()) != 1 || !strings.Contains(c.output(), `"msg":"syslog stopped","unsent":0`) {
		t.Errorf("%v, %d건\n%s", err, len(store.all()), c.output())
	}

	c = start(t, ctx, "http://"+server.Addr)
	server.Close()
	write(t, dial(t, "tcp", c.tcp), "<13>a\n")
	eventually(t, ctx, "전송 실패", func() bool { return c.find("send failed, retrying") != nil })
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if c.ProcessState.ExitCode() != 1 || !strings.Contains(c.output(), `"msg":"syslog stopped, messages lost","unsent":1`) {
		t.Errorf("%d\n%s", c.ProcessState.ExitCode(), c.output())
	}
}

// README의 logger 예시를 실제 프로그램으로 확인한다.
func TestLogger(t *testing.T) {
	path, err := exec.LookPath("logger")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	store := &lockedStore{}
	server := serve(t, ctx, "127.0.0.1:0", api.New(slog.New(slog.DiscardHandler), nil, nil, store, nil, testToken{}))
	c := start(t, ctx, "http://"+server.Addr)
	want := map[string]bool{}
	for i, args := range [][]string{{"--tcp"}, {"--udp"}, {"--tcp", "--rfc3164"}, {"--udp", "--rfc3164"}, {"--tcp", "--octet-count"}} {
		message := fmt.Sprintf("Failed password for user%d from 192.0.2.1 port 1 ssh2", i)
		address := c.tcp
		if args[0] == "--udp" {
			address = c.udp
		}
		args = append(args, "--server", "127.0.0.1", "--port", address[strings.LastIndex(address, ":")+1:], "-p", "authpriv.info", "-t", "sshd", message)
		if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		want[message] = true
	}
	eventually(t, ctx, "저장", func() bool { return len(store.all()) >= len(want) })
	for _, ev := range store.all() {
		if !want[ev.Message] || ev.Action != "failure" || ev.ProcessName != "sshd" || ev.SrcIP.String() != "192.0.2.1" || ev.Host == "" || time.Since(ev.Timestamp).Abs() > time.Minute {
			t.Errorf("%s", ev.Raw)
		}
		delete(want, ev.Message)
	}
}
