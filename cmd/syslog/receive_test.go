package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestOpen(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "localhost:0", "[::1]:0", "127.0.0.2:0", "[::ffff:127.0.0.1]:0"} {
		listener, packets, err := open(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		for _, bound := range []net.Addr{listener.Addr(), packets.LocalAddr()} {
			if ip := netip.MustParseAddrPort(bound.String()).Addr(); !ip.IsLoopback() {
				t.Errorf("%s: %s에서 받는다", address, bound)
			}
		}
		listener.Close()
		packets.Close()
	}
	addresses := []string{":0", "0.0.0.0:0", "[::]:0", "[::ffff:0.0.0.0]:0", "192.0.2.1:0", "[2001:db8::1]:0", "[fe80::1]:0", "255.255.255.255:0", "127.0.0.1", ""}
	// 이 PC에 실제로 있는 주소도 안 된다.
	all, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range all {
		if ip, _, err := net.ParseCIDR(a.String()); err == nil && !ip.IsLoopback() {
			addresses = append(addresses, net.JoinHostPort(ip.String(), "0"))
		}
	}
	for _, address := range addresses {
		if listener, packets, err := open(address); err == nil {
			listener.Close()
			packets.Close()
			t.Errorf("%q에서 받는다", address)
		}
	}
	// UDP 포트를 다른 프로그램이 쓰고 있으면 TCP도 놓는다.
	// 127.0.0.2를 쓴다. 127.0.0.1에서는 함께 도는 다른 테스트의 나가는 연결이 같은 번호의 TCP 포트를 쓰고 있을 수 있다.
	// 그러면 open이 UDP가 아니라 TCP에서 실패해 보려던 것을 보지 못하고, 아래의 Listen도 실패한다.
	used, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Fatal(err)
	}
	defer used.Close()
	address := used.LocalAddr().String()
	if _, _, err := open(address); err == nil {
		t.Fatal("쓰고 있는 UDP 포트를 열었다")
	}
	if listener, err := net.Listen("tcp", address); err != nil {
		t.Error(err)
	} else {
		listener.Close()
	}
}

func TestFlags(t *testing.T) {
	listen, url, err := parseFlags(nil, io.Discard)
	if err != nil || listen != "127.0.0.1:5514" || url != "http://127.0.0.1:8080/api/v1/events/bulk" {
		t.Error(listen, url, err)
	}
	for _, args := range [][]string{{"x"}, {"-url", "ftp://a"}, {"-url", "http://a:b@c"}, {"-insecure"}} {
		if _, _, err := parseFlags(args, io.Discard); err == nil {
			t.Error(args)
		}
	}
}

// connection은 synctest 안에서 연결 하나를 돌린다. 보내지 않으므로 큐에 받은 것이 그대로 남는다.
type connection struct {
	net.Conn
	s      *server
	logs   bytes.Buffer
	cancel context.CancelFunc
	closed chan struct{}
}

type namedConn struct{ net.Conn }

func (namedConn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(sender) }

func connect(t *testing.T) *connection {
	c := &connection{closed: make(chan struct{})}
	c.s = newServer(nil, "", "", slog.New(slog.NewTextHandler(&c.logs, nil)))
	var ctx context.Context
	ctx, c.cancel = context.WithCancel(t.Context())
	client, conn := net.Pipe()
	c.Conn = client
	go func() { defer close(c.closed); c.s.serveConn(ctx, namedConn{conn}) }()
	return c
}

func (c *connection) send(t *testing.T, text string) {
	t.Helper()
	if _, err := io.WriteString(c, text); err != nil {
		t.Fatal(err)
	}
}

// got은 큐에 있는 메시지를 "종류:내용"으로 꺼낸다. 줄바꿈뿐인 것은 뺀다.
func got(queue chan message) []string {
	synctest.Wait()
	out := []string{}
	for len(queue) > 0 {
		m := <-queue
		if text := strings.TrimRight(string(m.data), "\r\n"); text != "" {
			out = append(out, fmt.Sprintf("%d:%s", m.part, text))
		}
	}
	return out
}

func TestFrames(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	for name, c := range map[string]struct {
		sent string
		want []string
	}{
		"줄바꿈":       {"<1>a\n<1>b\r\n\n\n<1>c\n", []string{"0:<1>a", "0:<1>b", "0:<1>c"}},
		"줄바꿈 없는 끝":  {"<1>a\n<1>b", []string{"0:<1>a", "0:<1>b"}},
		"길이":        {"4 <1>a6 <1>b\nc4 <1>d", []string{"0:<1>a", "0:<1>b\nc", "0:<1>d"}},
		"길이는 바이트 수": {"9 <1>가나4 <1>d", []string{"0:<1>가나", "0:<1>d"}},
		// 길이로 시작한 연결에서 길이가 없는 것은 앞의 길이가 틀려 남은 조각일 수 있다. 저장하되 해석하지 않고, 다음 줄에서 길이를 다시 찾는다.
		"섞임":        {"4 <1>a<1>b\n4 <1>c\n<1>d\nplain\n4 <1>e", []string{"0:<1>a", "2:<1>b", "0:<1>c", "2:<1>d", "2:plain", "0:<1>e"}},
		"도중에 끊긴 길이": {"4 <1>a90 <1>bcd", []string{"0:<1>a", "1:<1>bcd"}},
		"너무 작은 길이":  {"4 <1>abc\n4 <1>d", []string{"0:<1>a", "2:bc", "0:<1>d"}},
		"너무 큰 길이":   {"10 <1>a\n<1>b\n<1>c\n", []string{"0:<1>a\n<1>b", "2:<1>c"}},
		"길이가 아닌 숫자": {"2026 year\n0 <1>a\n12345678 <1>b\n-4 <1>c\n4  <1>d\n12\n7", []string{"0:2026 year", "0:0 <1>a", "0:12345678 <1>b", "0:-4 <1>c", "0:4  <1>d", "0:12", "0:7"}},
		// 첫 메시지 앞의 빈 줄로는 방식을 정하지 않는다.
		"빈 줄 뒤의 길이": {"\n\r\n\n4 <1>a4 <1>b", []string{"0:<1>a", "0:<1>b"}},
		"빈 줄 뒤의 줄":  {"\r\n<1>a\n4 <1>b\n", []string{"0:<1>a", "0:4 <1>b"}},
		// 줄로 시작한 연결은 끝까지 줄이다. 본문에 들어온 남의 글이 뒤의 메시지를 삼키지 못한다.
		"줄에 섞인 길이":      {"<1>a\n9999999 <b>\n<1>c\n9999999 <13>d\n<1>e\n", []string{"0:<1>a", "0:9999999 <b>", "0:<1>c", "0:9999999 <13>d", "0:<1>e"}},
		"첫 줄이 길이 비슷함":   {"404 <html> not found\n<1>a\n", []string{"0:404 <html> not found", "0:<1>a"}},
		"첫 줄의 틀린 PRI":   {"404 <200> x\n<1>a\n", []string{"0:404 <200> x", "0:<1>a"}},
		"첫 줄의 짧은 PRI":   {"40 <1\n<1>a\n", []string{"0:40 <1", "0:<1>a"}},
		"길이가 틀리고 긴 나머지": {"4 <1>a" + x(maxMessageBytes+2) + "4 <1>b", []string{"0:<1>a", "2:" + x(maxMessageBytes+2)}},
		"긴 줄":           {"<1>" + x(maxMessageBytes*2) + "\n<1>b\n", []string{"1:<1>" + x(maxMessageBytes-1), "2:" + x(maxMessageBytes+1), "0:<1>b"}},
		"긴 줄의 가운데":      {x(maxMessageBytes+2) + "<38>forged\n<1>b\n", []string{"1:" + x(maxMessageBytes+2), "2:<38>forged", "0:<1>b"}},
		"딱 맞는 줄":        {x(maxMessageBytes) + "\n<1>b\n", []string{"0:" + x(maxMessageBytes), "0:<1>b"}},
		"긴 길이":          {fmt.Sprintf("%d <1>%s4 <1>b", maxMessageBytes+10, x(maxMessageBytes+7)), []string{"1:<1>" + x(maxMessageBytes-3), "2:" + x(10), "0:<1>b"}},
		"긴 길이가 도중에 끊김":  {fmt.Sprintf("9999999 <1>%s", x(maxMessageBytes)), []string{"1:<1>" + x(maxMessageBytes-3), "2:xxx"}},
		"긴 줄이 줄바꿈 없이 끝": {x(maxMessageBytes + 5), []string{"1:" + x(maxMessageBytes+2), "2:xxx"}},
	} {
		// 한꺼번에 오거나 한 바이트씩 와도 같아야 한다.
		for _, size := range []int{1 << 20, 1} {
			if size == 1 && len(c.sent) > 1000 {
				size = 1000
			}
			t.Run(fmt.Sprintf("%s/%d", name, size), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					conn := connect(t)
					for part := range slices.Chunk([]byte(c.sent), size) {
						if _, err := conn.Write(part); err != nil {
							break // 받는 쪽이 먼저 닫을 수 있다.
						}
					}
					conn.Close()
					<-conn.closed
					if got := got(conn.s.tcp); !slices.Equal(got, c.want) {
						t.Errorf("\n got %.300q\nwant %.300q", got, c.want)
					}
				})
			})
		}
	}
}

func TestConnectionLimits(t *testing.T) {
	run := func(name string, f func(t *testing.T, c *connection)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := connect(t)
				f(t, c)
				c.Close()
				c.cancel()
				<-c.closed
			})
		})
	}
	closed := func(c *connection) bool {
		synctest.Wait()
		select {
		case <-c.closed:
			return true
		default:
			return false
		}
	}
	run("쉬는 연결", func(t *testing.T, c *connection) {
		c.send(t, "<1>a\n")
		time.Sleep(idleTimeout - time.Second)
		c.send(t, "<1>b\n")
		time.Sleep(idleTimeout - time.Second)
		if closed(c) {
			t.Fatal("쓰고 있는 연결을 닫았다")
		}
		time.Sleep(2 * time.Second)
		if !closed(c) || !strings.Contains(c.logs.String(), "timed out") {
			t.Errorf("쉬는 연결을 닫지 않았다: %s", c.logs.String())
		}
		if got := got(c.s.tcp); !slices.Equal(got, []string{"0:<1>a", "0:<1>b"}) {
			t.Errorf("%q", got)
		}
	})
	// 메시지를 끝내지 않으면 조금씩 보내고 있어도 닫고, 받은 데까지 남긴다.
	for _, start := range []string{"<1>a", "100 <1>a"} {
		run("느린 연결 "+start, func(t *testing.T, c *connection) {
			c.send(t, start)
			sent := time.Now()
			for !closed(c) && time.Since(sent) < 2*messageTimeout {
				time.Sleep(time.Second)
				_, _ = io.WriteString(c, ".")
			}
			if took := time.Since(sent); took > messageTimeout+time.Second {
				t.Errorf("%s 뒤에 닫았다", took)
			}
			if got := got(c.s.tcp); len(got) != 1 || !strings.HasPrefix(got[0], "1:<1>a.....") {
				t.Errorf("%q", got)
			}
		})
	}
	// 빈 줄만 보내면 쓰는 연결로 보지 않는다. 종료도 늦추지 못한다.
	for _, stopping := range []bool{false, true} {
		run(fmt.Sprintf("빈 줄만 보내는 연결 %t", stopping), func(t *testing.T, c *connection) {
			sent, limit := time.Now(), idleTimeout
			if stopping {
				limit = stopReading
				c.cancel()
			}
			for !closed(c) && time.Since(sent) < 2*limit {
				_, _ = io.WriteString(c, "\n")
				time.Sleep(stopQuiet / 2)
			}
			if took := time.Since(sent); took > limit+time.Second {
				t.Errorf("%s 뒤에 닫았다", took)
			}
		})
	}
	run("큐가 차면 읽지 않고 기다림", func(t *testing.T, c *connection) {
		// 메시지 하나를 넣느라 기다린 시간은 연결의 제한에 들지 않는다. 가운데 있는 긴 메시지도 끊기지 않는다.
		long := strings.Repeat("x", 3*maxMessageBytes)
		go func() {
			_, _ = io.WriteString(c, strings.Repeat("<1>a\n", tcpQueue)+long+"\n<1>b\n")
		}()
		for range 3 {
			time.Sleep(10 * time.Hour)
			if closed(c) || len(c.s.tcp) != tcpQueue {
				t.Fatalf("연결을 닫았거나 큐가 다르다: %d", len(c.s.tcp))
			}
			<-c.s.tcp
		}
		var all []string
		for !slices.Contains(all, "0:<1>b") {
			all = append(all, got(c.s.tcp)...)
		}
		if len(all) != tcpQueue-3+3+1 || len(strings.Join(all[tcpQueue-3:tcpQueue], ""))-3*len("0:") != len(long) {
			t.Errorf("%d개", len(all))
		}
	})
	run("짧은 줄에서 기다리지 않음", func(t *testing.T, c *connection) {
		c.send(t, "40 <1\n")
		if got := got(c.s.tcp); !slices.Equal(got, []string{"0:40 <1"}) {
			t.Errorf("%q", got)
		}
	})
	run("틀린 길이를 알림", func(t *testing.T, c *connection) {
		c.send(t, "4 <1>a\n4 <1>bcd\n4 <1>e")
		if got := got(c.s.tcp); !slices.Equal(got, []string{"0:<1>a", "0:<1>b", "2:cd", "0:<1>e"}) || c.s.misframed.Load() != 1 {
			t.Errorf("%q, 조각 %d", got, c.s.misframed.Load())
		}
		_, _ = io.WriteString(c, strings.Repeat("x", 2*maxMessageBytes))
		if !closed(c) || !strings.Contains(c.logs.String(), "wrong message length, connection closed") {
			t.Errorf("닫지 않았거나 알리지 않았다: %s", c.logs.String())
		}
	})
	run("종료", func(t *testing.T, c *connection) {
		c.send(t, "<1>a\n<1>b\n<1>c")
		synctest.Wait() // 나머지를 읽으려고 기다리는 중이어야 한다.
		c.cancel()
		time.Sleep(stopQuiet)
		if !closed(c) {
			t.Fatal("ctx가 끝났는데 읽고 있다")
		}
		if got := got(c.s.tcp); !slices.Equal(got, []string{"0:<1>a", "0:<1>b", "1:<1>c"}) {
			t.Errorf("%q", got)
		}
		if c.logs.Len() > 0 {
			t.Error(c.logs.String())
		}
	})
}

// 종료할 때 이미 온 것은 마저 읽고, 계속 보내는 연결은 정한 시각에 끊는다.
func TestStopReading(t *testing.T) {
	for _, total := range []int{2000, math.MaxInt} {
		synctest.Test(t, func(t *testing.T) {
			c := connect(t)
			written, stopped := 0, make(chan struct{})
			go func() {
				defer close(stopped)
				for ; written < total; written++ {
					if total == math.MaxInt {
						time.Sleep(stopQuiet / 2) // 쉬지 않은 것으로 보일 만큼만 쉰다.
					}
					if _, err := io.WriteString(c, "<1>a\n"); err != nil {
						return
					}
				}
			}()
			if total != math.MaxInt {
				synctest.Wait()
			}
			at := time.Now()
			c.cancel()
			received := 0
			for open := true; open; {
				select {
				case <-c.s.tcp:
					received++
				case <-c.closed:
					open = false
				}
			}
			took := time.Since(at)
			received += len(c.s.tcp)
			<-stopped
			if total != math.MaxInt && written != total || received != written || received == 0 || took > stopReading || c.s.cut.Load() != 1 {
				t.Errorf("%d건 중 %d건, %s, 끊은 연결 %d", written, received, took, c.s.cut.Load())
			}
			c.Close()
		})
	}
}

// 갑자기 끊긴 연결은 받은 데까지 남기고, 온전하지 않다고 표시한다.
func TestReset(t *testing.T) {
	broken := errors.New("reset")
	var got []string
	f := frames{wait: func(time.Duration) {}, put: func(data []byte, p part) { got = append(got, fmt.Sprintf("%d:%s", p, data)) }}
	for _, text := range []string{"<1>a\n<1>b", "4 <1>a9 <1>b"} {
		got, f.framing = nil, unknown
		f.r = newReader(io.MultiReader(strings.NewReader(text), errReader{broken}))
		if err := f.read(); !errors.Is(err, broken) || len(got) != 2 || got[1] != "1:<1>b" {
			t.Errorf("%q %v", got, err)
		}
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestPackets(t *testing.T) {
	s := newServer(nil, "", "", slog.New(slog.DiscardHandler))
	s.packet(nil, sender)
	s.packet([]byte("<1>a\n<1>b"), sender) // datagram 하나는 메시지 하나다.
	s.packet(bytes.Repeat([]byte("x"), 65507), sender)
	if n := s.udpBytes.Load(); n != 9+65507 {
		t.Errorf("%d바이트", n)
	}
	var parts []part
	for len(s.udp) > 0 {
		m := <-s.udp
		parts = append(parts, m.part)
		if len(m.data) > maxMessageBytes || m.transport != "udp" || m.sender != sender {
			t.Errorf("%d %+v", len(m.data), m.sender)
		}
	}
	if !slices.Equal(parts, []part{whole, head, rest}) {
		t.Errorf("%v", parts)
	}

	// 수가 차거나 크기가 차면 버리고 센다. 나눠야 하는 것은 통째로 버린다.
	for range udpQueue - 1 {
		s.packet([]byte("x"), sender)
	}
	s.packet(make([]byte, maxMessageBytes+1), sender)
	s.packet([]byte("x"), sender)
	s.packet([]byte("x"), sender)
	if len(s.udp) != udpQueue || s.dropped.Load() != 2 {
		t.Errorf("%d개, 버린 것 %d개", len(s.udp), s.dropped.Load())
	}
	s = newServer(nil, "", "", slog.New(slog.DiscardHandler))
	for range 1000 {
		s.packet(make([]byte, maxMessageBytes), sender)
	}
	if n := int64(udpQueueBytes / maxMessageBytes); int64(len(s.udp)) != n || s.dropped.Load() != 1000-n {
		t.Errorf("%d개, 버린 것 %d개", len(s.udp), s.dropped.Load())
	}
}

// pipeListener는 accept에 넣은 연결이나 오류를 차례로 준다.
type pipeListener struct {
	accept chan any
	closed chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case v := <-l.accept:
		if err, ok := v.(error); ok {
			return nil, err
		}
		return v.(net.Conn), nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { close(l.closed); return nil }
func (l *pipeListener) Addr() net.Addr { return nil }

func (l *pipeListener) dial() net.Conn {
	client, conn := net.Pipe()
	l.accept <- namedConn{conn}
	return client
}

func TestServeTCP(t *testing.T) {
	serve := func(name string, f func(t *testing.T, s *server, l *pipeListener)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newServer(nil, "", "", slog.New(slog.DiscardHandler))
				l := &pipeListener{make(chan any, 100), make(chan struct{})}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { defer close(done); s.serveTCP(ctx, l) }()
				f(t, s, l)
				cancel()
				l.Close()
				<-done // 남은 연결도 모두 끝나야 한다.
			})
		})
	}
	serve("연결 수의 상한", func(t *testing.T, s *server, l *pipeListener) {
		l.accept <- errors.New("일시적인 오류") // 한 번 실패해도 계속 받는다.
		var conns []net.Conn
		for range maxConnections {
			conns = append(conns, l.dial())
		}
		time.Sleep(2 * retryAccept)
		late := l.dial()
		sent := false
		go func() { _, _ = io.WriteString(late, "<1>late\n"); sent = true }()
		if got := got(s.tcp); len(l.accept) != 1 || sent || len(got) != 0 || s.contended.Load() != 1 {
			t.Fatalf("받지 않은 연결 %d개, 보냄 %t, %q", len(l.accept), sent, got)
		}
		// 자리를 차지한 다른 연결은 계속 쓸 수 있다.
		_, _ = io.WriteString(conns[0], "<1>a\n")
		if got := got(s.tcp); !slices.Equal(got, []string{"0:<1>a"}) {
			t.Errorf("%q", got)
		}
		conns[1].Close()
		if got := got(s.tcp); !slices.Equal(got, []string{"0:<1>late"}) {
			t.Errorf("%q", got)
		}
	})
	serve("몰아서 보내는 연결 옆의 연결", func(t *testing.T, s *server, l *pipeListener) {
		flood, other := l.dial(), l.dial()
		go func() {
			for {
				if _, err := io.WriteString(flood, "<1>flood\n"); err != nil {
					return
				}
			}
		}()
		synctest.Wait()
		go func() { _, _ = io.WriteString(other, "<1>a\n") }()
		synctest.Wait()
		n := 0
		for string((<-s.tcp).data) != "<1>a\n" {
			n++
			synctest.Wait()
		}
		if n > tcpQueue+2 {
			t.Errorf("앞에 %d건이 있었다", n)
		}
		flood.Close()
		for {
			synctest.Wait()
			if len(s.tcp) == 0 {
				break
			}
			<-s.tcp
		}
	})
}
