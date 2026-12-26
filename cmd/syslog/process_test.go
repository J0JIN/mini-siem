package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/bulk"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/postgrestest"
	"minisiem/internal/search"
	chschema "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

const childEnv = "MINISIEM_TEST_SYSLOG"

// TestMain은 이 테스트 파일을 syslog 프로그램으로도 쓴다. 따로 빌드하지 않고 실제 프로세스를 시험할 수 있다.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		main()
		return
	}
	os.Setenv(bulk.TokenEnv, tokenValue) // 자식 프로세스도 이어받는다.
	os.Exit(m.Run())
}

// child는 실행 중인 syslog 프로세스다.
type child struct {
	*exec.Cmd
	tcp, udp string

	mu   sync.Mutex
	logs strings.Builder
}

func (c *child) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logs.Write(p)
}

func (c *child) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.logs.String()
}

// find는 msg가 같은 로그를 모두 찾는다.
func (c *child) find(msg string) (found []map[string]any) {
	for line := range strings.Lines(c.output()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

func start(t *testing.T, ctx context.Context, url string) *child {
	t.Helper()
	c := &child{Cmd: exec.Command(os.Args[0], "-listen", "127.0.0.1:0", "-url", url)}
	c.Env = append(os.Environ(), childEnv+"=1")
	c.Stdout, c.Stderr = c, c
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	eventually(t, ctx, "시작", func() bool {
		if found := c.find("syslog starting"); found != nil {
			c.tcp, c.udp = found[0]["tcp"].(string), found[0]["udp"].(string)
		} else if strings.Contains(c.output(), "syslog failed") {
			t.Fatal(c.output())
		}
		return c.tcp != ""
	})
	return c
}

func eventually(t *testing.T, ctx context.Context, step string, done func() bool) {
	t.Helper()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("%s: 끝나지 않았다", step)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func dial(t *testing.T, network, address string) net.Conn {
	t.Helper()
	conn, err := net.Dial(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func write(t *testing.T, conn net.Conn, text string) {
	t.Helper()
	if _, err := conn.Write([]byte(text)); err != nil {
		t.Error(err)
	}
}

// serve는 address에서 API를 띄운다.
func serve(t *testing.T, ctx context.Context, address string, handler http.Handler) *http.Server {
	t.Helper()
	var listener net.Listener
	eventually(t, ctx, "API 시작", func() bool {
		var err error
		listener, err = net.Listen("tcp", address)
		return err == nil
	})
	server := &http.Server{Addr: listener.Addr().String(), Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	return server
}

// 실제 프로세스, API, 두 DB에서 API가 멈췄다 켜져도 TCP는 모두 한 번씩 저장되고, UDP는 저장된 수와 버린 수의 합이 보낸 수여야 한다.
func TestSyslogDatabase(t *testing.T) {
	conn, pool := clickhousetest.Open(t), postgrestest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if _, err := chschema.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pgschema.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, store, nil, testToken{})
	server := serve(t, ctx, "127.0.0.1:0", handler)
	c := start(t, ctx, "http://"+server.Addr)
	count := func(where string) (total, unique uint64) {
		t.Helper()
		if err := conn.QueryRow(ctx, "SELECT count(), uniqExact(message) FROM events WHERE "+where).Scan(&total, &unique); err != nil {
			t.Fatal(err)
		}
		return total, unique
	}
	stored := func(where string, n uint64) {
		t.Helper()
		eventually(t, ctx, where, func() bool { total, _ := count(where); return total >= n })
		if total, unique := count(where); total != n || unique != n {
			t.Errorf("%s: %d건, 서로 다른 %d건, want %d", where, total, unique, n)
		}
	}

	// 규칙과 검색. 로그인 실패 5건은 형식과 전송 방식이 모두 다르다.
	stamp, full := time.Now().Format(time.Stamp), time.Now().Format(time.RFC3339Nano)
	tcp, udp := dial(t, "tcp", c.tcp), dial(t, "udp", c.udp)
	fail := func(n int) string { return fmt.Sprintf("Failed password for root from 192.0.2.1 port %d ssh2", n) }
	write(t, tcp, "<38>"+stamp+" web-1 sshd[1]: "+fail(1)+"\n")
	write(t, tcp, "<38>1 "+full+" web-1 sshd 1 - - "+fail(2)+"\n")
	frame := "<38>" + full + " web-1 sshd[1]: " + fail(3)
	framed := dial(t, "tcp", c.tcp)
	write(t, framed, fmt.Sprintf("%d %s", len(frame), frame))
	write(t, udp, "<38>"+stamp+" web-1 sshd[1]: "+fail(4))
	write(t, udp, "<38>1 - web-1 sshd-session 1 - - "+fail(5))
	write(t, udp, "<34>1 - web-1 sshd 1 ID47 [a.b@1 c=\"d\" c=\"e\"] fatal: x")
	stored("message LIKE 'Failed password%' OR message = 'fatal: x'", 6)
	rules, err := metastore.New(pool).ListRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	evaluate := func() map[string]int {
		t.Helper()
		found := map[string]int{}
		for _, rule := range rules {
			result, err := detection.Evaluate(ctx, store, rule, time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range result.Detections {
				found[rule.Name+" "+d.GroupKey] = int(d.EventCount)
			}
		}
		return found
	}
	if found := evaluate(); found["반복 로그인 실패 src_ip=192.0.2.1"] != 5 || found["치명 이벤트 "] != 0 {
		t.Errorf("규칙: %v", found)
	}
	write(t, udp, "<0>1 - web-1 kernel - - - panic")
	stored("message = 'panic'", 1)
	if found := evaluate(); found["치명 이벤트 "] != 1 {
		t.Errorf("규칙: %v", found)
	}
	query, err := search.Parse(`attributes.syslog.facility=4 attributes.syslog.msgid=ID47 attributes.syslog.structured_data="[a.b@1 c=\"d\" c=\"e\"]" process_name=sshd`)
	if err != nil {
		t.Fatal(err)
	}
	scope := search.Scope{TenantID: event.DefaultTenant, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
	if groups, err := store.MatchGroups(ctx, query.Filter, nil, nil, scope, 1, 10); err != nil || len(groups) != 1 || groups[0].EventCount != 1 {
		t.Errorf("검색: %+v, %v", groups, err)
	}

	// 저장하기 어려운 값도 모두 저장된다.
	odd := []string{
		"<13>1 - odd a - - [a@1 b=\"\x00\"] \x00.", "<13>1 - odd a - - [a.b c=\"1\" c=\"2\"][a b.c=\"3\"] x", "<13>1 - odd " + strings.Repeat("a", 1024) + " - - - " + strings.Repeat("\x01", 30000),
		"<13>1 - odd a - - - \xff\xfe {\"a\":\"\\ud800\"}", `<13>1 - odd a - - - {"timestamp":"2026-12-25T00:00:00Z","severity":5}`, "<13>1 1970-01-01T00:00:00Z odd a - - - 옛날",
	}
	for _, text := range odd {
		write(t, framed, fmt.Sprintf("%d %s", len(text), text))
	}
	stored("host = 'odd' AND severity = 1", uint64(len(odd)))
	write(t, udp, "<13>1 - big a - - - "+strings.Repeat("x", 40000)) // 둘로 나뉜다.
	stored("message LIKE 'xxxxx%'", 2)

	// API를 멈춘다. TCP는 세 연결에서 두 가지 나누는 방식으로, UDP는 큐보다 많이 보낸다.
	server.Close()
	write(t, tcp, "<13>1 - down a - - - first\n")
	eventually(t, ctx, "전송 실패", func() bool { return c.find("send failed, retrying") != nil })
	const connections, perConnection = 3, 3000
	var writers sync.WaitGroup
	for i := range connections {
		conn := dial(t, "tcp", c.tcp)
		writers.Go(func() {
			for n := range perConnection {
				text := fmt.Sprintf("<13>1 - tcp a - - - %d-%d %s", i, n, strings.Repeat("x", 1000))
				if i == 0 {
					write(t, conn, text+"\n")
				} else {
					write(t, conn, fmt.Sprintf("%d %s", len(text), text))
				}
			}
			conn.Close()
		})
	}
	const packets = udpQueue + 5000
	for n := range packets {
		write(t, udp, fmt.Sprintf("<13>1 - udp a - - - %d", n))
		if n%50 == 49 { // 운영체제의 버퍼에서 버려지지 않게 한다.
			time.Sleep(time.Millisecond)
		}
	}
	var dropped uint64
	lost := func() uint64 {
		dropped = 0
		for _, entry := range c.find("udp queue full, messages dropped") {
			dropped += uint64(entry["dropped"].(float64))
		}
		return dropped + kernelDrops(t, c.udp)
	}
	eventually(t, ctx, "버린 수", func() bool { return lost() >= packets-udpQueue })
	serve(t, ctx, server.Addr, handler)
	writers.Wait()
	stored("host = 'tcp'", connections*perConnection)
	stored("host = 'down'", 1)
	stored("host = 'udp'", packets-lost())
	if dropped == 0 {
		t.Error("버린 수를 로그에 남기지 않았다")
	}
	t.Logf("UDP %d건 중 %d건을 버렸다고 알림, 운영체제가 버린 것 %d건", packets, dropped, kernelDrops(t, c.udp))

	if out := c.output(); strings.Contains(out, "Failed password") || strings.Contains(out, "192.0.2.1") || strings.Contains(out, tokenValue) {
		t.Errorf("로그에 내용이나 토큰이 있다: %s", out)
	}
}

// kernelDrops는 운영체제가 받는 버퍼에서 버린 수다. Linux에서만 알 수 있다.
func kernelDrops(t *testing.T, address string) (drops uint64) {
	t.Helper()
	data, err := os.ReadFile("/proc/net/udp")
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(address)
	n, _ := net.LookupPort("udp", port)
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) > 1 && strings.HasSuffix(f[1], fmt.Sprintf(":%04X", n)) {
			_, _ = fmt.Sscan(f[len(f)-1], &drops)
		}
	}
	return drops
}

// 종료할 때 운영체제의 버퍼에 이미 온 메시지도 저장한다. 실제 소켓으로 확인한다.
func TestStopReceived(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var mu sync.Mutex
	store := &memoryStore{ids: map[string]bool{}}
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, store, nil, testToken{})
	requested, release := make(chan struct{}, 100), make(chan struct{})
	api := serve(t, ctx, "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		<-release
		mu.Lock()
		defer mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	listener, packets, err := open("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	s := newServer(bulk.NewClient(1), "http://"+api.Addr+"/api/v1/events/bulk", tokenValue, slog.New(slog.NewTextHandler(&logs, nil)))
	stopping, stop := context.WithCancel(ctx)
	unsent := make(chan int, 1)
	go func() { unsent <- s.run(stopping, listener, packets) }()
	conn := dial(t, "tcp", listener.Addr().String())
	write(t, conn, "<13>first\n")
	<-requested // 이제 큐와 버퍼가 차면 나머지는 운영체제에 남는다.
	const n = 8000
	write(t, conn, strings.Repeat("<13>0123456789\n", n))
	stop()
	close(release)
	if lost := <-unsent; lost != 0 || len(store.messages) != n+1 {
		t.Errorf("못 보낸 것 %d, %d건 저장", lost, len(store.messages))
	}
	if !strings.Contains(logs.String(), "unread messages cannot be counted\" connections=1") {
		t.Errorf("끊은 연결을 알리지 않았다: %s", logs.String())
	}
}

func TestRefuse(t *testing.T) {
	run := func(token string, args ...string) (string, int) {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, bulk.TokenEnv+"=") }), childEnv+"=1", bulk.TokenEnv+"="+token)
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	if out, code := run(tokenValue, "-listen", "0.0.0.0:0"); code != 1 || !strings.Contains(out, "이 PC 안의 주소") {
		t.Errorf("%d %s", code, out)
	}
	if out, code := run("", "-listen", "127.0.0.1:0"); code != 2 || !strings.Contains(out, bulk.TokenEnv) {
		t.Errorf("%d %s", code, out)
	}
}
