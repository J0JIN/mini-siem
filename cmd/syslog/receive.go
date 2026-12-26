package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"minisiem/internal/bulk"
	"minisiem/internal/event"
)

const (
	// TCP는 이만큼만 쌓고 읽기를 멈춘다. 나머지는 보내는 쪽에 남으므로, 갑자기 꺼졌을 때 잃는 것이 적게 작게 둔다.
	tcpQueue = 256 // 메시지. 최대 8MiB

	// UDP는 보내는 쪽을 기다리게 할 수 없다. 요청 하나를 저장하는 동안 다음 요청 두 개만큼 쌓는다.
	udpQueue      = 2 * event.MaxBulkEvents // 메시지
	udpQueueBytes = 16 << 20

	// 운영체제가 대신 쌓아 주는 크기다. Linux는 net.core.rmem_max까지만 준다.
	udpSocketBytes = 4 << 20

	// 연결마다 읽는 버퍼 32KiB를 쓴다. 같은 PC의 프로그램 수보다 넉넉하다.
	maxConnections = 64
	// 닫힌 연결에 쓴 첫 메시지를 잃는 프로그램이 있어, 가끔 쓰는 연결은 닫히지 않게 길게 둔다.
	idleTimeout = time.Hour
	// 메시지 하나를 다 보내기까지의 시간이다. 조금씩 보내는 연결이 자리를 계속 차지하지 못하게 한다.
	messageTimeout = time.Minute

	// 종료할 때 이미 온 메시지를 마저 읽는 시간이다. 남은 시간에 보낼 수 있게 drainTimeout보다 짧게 둔다. 연결이 이만큼
	// 조용하면 다 읽은 것으로 본다.
	stopReading = 5 * time.Second
	stopQuiet   = time.Second

	reportInterval = 10 * time.Second
	retryAccept    = time.Second
	maxLengthDigit = 7
)

// server는 메시지를 받아 큐에 넣고 묶어서 보낸다. TCP와 UDP의 큐를 나눠 한쪽이 몰려도 다른 쪽을 막지 않는다.
type server struct {
	client *http.Client
	url    string
	token  string // 로그에 넣지 않는다.
	logger *slog.Logger

	tcp, udp  chan message
	udpBytes  atomic.Int64
	dropped   atomic.Int64 // 큐가 차서 버린 UDP 메시지
	contended atomic.Int64 // 연결 수가 상한에 닿은 횟수
	misframed atomic.Int64 // 길이가 틀려 해석하지 않은 조각
	cut       atomic.Int64 // 종료할 때 끊은 열린 연결

	stopAt func() time.Time // 모든 연결이 읽기를 끝낼 시각. ctx가 끝난 뒤 처음 부를 때 정한다.
}

func newServer(client *http.Client, url, token string, logger *slog.Logger) *server {
	return &server{client: client, url: url, token: token, logger: logger,
		tcp: make(chan message, tcpQueue), udp: make(chan message, udpQueue),
		stopAt: sync.OnceValue(func() time.Time { return time.Now().Add(stopReading) })}
}

// run은 ctx가 끝날 때까지 받아서 보낸다. 그 뒤에는 새 연결을 받지 않고, 이미 온 것까지 drainTimeout 동안 보낸다.
// 보내지 못한 메시지 수를 반환한다.
func (s *server) run(ctx context.Context, listener net.Listener, packets *net.UDPConn) (unsent int) {
	defer context.AfterFunc(ctx, func() { s.stopAt(); listener.Close(); packets.Close() })()
	go func() { defer close(s.tcp); s.serveTCP(ctx, listener) }()
	go func() { defer close(s.udp); s.serveUDP(ctx, packets) }()

	sent := make(chan struct{})
	reported := make(chan struct{})
	go func() { defer close(reported); s.report(sent) }()
	unsent = s.send(ctx)
	close(sent)
	<-reported
	if n := s.cut.Load(); n > 0 {
		s.logger.Warn("open connections closed, their unread messages cannot be counted", "connections", n)
	}
	return unsent
}

// report는 버린 수처럼 몰릴 때 늘어나는 것을 모아서 알린다. 한 건씩 남기면 로그가 넘친다.
func (s *server) report(done <-chan struct{}) {
	tick := time.NewTicker(reportInterval)
	defer tick.Stop()
	var total int64
	for finished := false; !finished; {
		select {
		case <-tick.C:
		case <-done:
			finished = true
		}
		if n := s.dropped.Swap(0); n > 0 {
			total += n
			s.logger.Warn("udp queue full, messages dropped", "dropped", n, "total", total)
		}
		if n := s.misframed.Swap(0); n > 0 {
			s.logger.Warn("wrong message length, leftover text stored but not interpreted", "pieces", n)
		}
		if n := s.contended.Swap(0); n > 0 {
			s.logger.Warn("connection limit reached, new connections wait until one closes", "limit", maxConnections)
		}
	}
}

func (s *server) serveUDP(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, 64<<10) // UDP 메시지의 최대 크기보다 크다.
	for ctx.Err() == nil {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Warn("udp read failed, retrying", "error", err.Error())
				bulk.Sleep(ctx, retryAccept)
			}
			continue
		}
		s.packet(buf[:n], from)
	}
}

// packet은 datagram 하나를 넣는다. 자리가 없으면 기다리지 않고 통째로 버린다. 넣는 쪽이 하나뿐이라 자리를 확인한 뒤에는 막히지 않는다.
func (s *server) packet(data []byte, from netip.AddrPort) {
	pieces := (len(data) + maxMessageBytes - 1) / maxMessageBytes
	if len(s.udp)+pieces > cap(s.udp) || s.udpBytes.Load()+int64(len(data)) > udpQueueBytes {
		s.dropped.Add(1)
		return
	}
	s.udpBytes.Add(int64(len(data)))
	m := message{at: time.Now(), sender: from, transport: "udp"}
	if pieces > 1 {
		m.part = head
	}
	for len(data) > 0 {
		n := min(len(data), maxMessageBytes)
		m.data = bytes.Clone(data[:n])
		s.udp <- m
		data, m.part = data[n:], rest
	}
}

// serveTCP는 모든 연결이 끝난 뒤에 돌아온다.
func (s *server) serveTCP(ctx context.Context, listener net.Listener) {
	var conns sync.WaitGroup
	defer conns.Wait()
	slots := make(chan struct{}, maxConnections)
	for {
		// 자리가 없으면 받지 않는다. 받아서 닫으면 이미 보낸 메시지가 사라지지만, 기다리게 하면 운영체제에 남아 있다.
		select {
		case slots <- struct{}{}:
		default:
			s.contended.Add(1)
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
		conn, err := listener.Accept()
		if ctx.Err() != nil {
			if err == nil {
				conn.Close()
			}
			return
		}
		if err != nil {
			<-slots
			s.logger.Warn("accept failed, retrying", "error", err.Error())
			bulk.Sleep(ctx, retryAccept)
			continue
		}
		conns.Go(func() {
			defer func() { <-slots }()
			s.serveConn(ctx, conn)
		})
	}
}

// serveConn은 연결 하나를 끝까지 읽는다. 큐가 차면 넣는 데서 기다리므로 그동안 이 연결을 읽지 않는다.
func (s *server) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	// ctx가 끝나면 이미 온 것만 읽는다. 계속 보내는 연결도 stopAt에는 끝난다.
	stop := func() {
		until := time.Now().Add(stopQuiet)
		if last := s.stopAt(); until.After(last) {
			until = last
		}
		_ = conn.SetReadDeadline(until)
	}
	defer context.AfterFunc(ctx, stop)()

	sender, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
	f := frames{r: newReader(conn), misframed: &s.misframed}
	f.wait = func(d time.Duration) {
		_ = conn.SetReadDeadline(time.Now().Add(d))
		if ctx.Err() != nil {
			stop()
		}
	}
	f.put = func(data []byte, p part) {
		s.tcp <- message{bytes.Clone(data), time.Now(), sender, "tcp", p}
		f.wait(messageTimeout) // 큐에서 기다린 시간은 보내는 쪽의 탓이 아니다.
	}
	err := f.read()
	switch {
	case errors.Is(err, errFraming):
		s.logger.Warn("wrong message length, connection closed, its unread messages cannot be counted", "sender", sender.String())
	case !errors.Is(err, os.ErrDeadlineExceeded):
	case ctx.Err() != nil:
		s.cut.Add(1)
	default:
		s.logger.Warn("connection timed out, closed", "sender", sender.String())
	}
}

// errFraming은 길이가 틀려 다음 메시지의 시작을 찾지 못했다는 뜻이다.
var errFraming = errors.New("message boundary lost")

// frames는 연결에서 메시지를 나눈다(RFC 6587). 앞에 길이가 있는 방식인지 줄바꿈으로 끝나는 방식인지는 첫 메시지로 정하고
// 바꾸지 않는다. 메시지마다 정하면 본문에 들어온 "9999999 <13>"이 뒤의 메시지를 삼킨다.
type frames struct {
	r         *bufio.Reader
	framing   framing
	misframed *atomic.Int64
	wait      func(time.Duration) // 다음에 읽는 것을 기다릴 시간을 정한다.
	put       func([]byte, part)  // 받은 것을 넣는다. data는 돌아온 뒤에 바뀐다.
}

func newReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, maxMessageBytes+len("\r\n")) }

type framing uint8

const (
	unknown framing = iota
	counted
	lines
)

// read는 연결이 끝나거나 제한 시간이 지날 때까지 읽는다.
func (f *frames) read() error {
	for {
		f.wait(idleTimeout)
		b, err := f.r.Peek(1)
		// 빈 줄로는 나누는 방식을 알 수 없다. 버리는 동안에는 idleTimeout을 다시 세지 않는다.
		for err == nil && f.framing == unknown && (b[0] == '\n' || b[0] == '\r') {
			_, _ = f.r.Discard(1)
			b, err = f.r.Peek(1)
		}
		if err != nil {
			return err
		}
		f.wait(messageTimeout)
		n := 0
		if f.framing != lines {
			n = f.length()
		}
		switch {
		case n > 0:
			f.framing = counted
			err = f.counted(n)
		case f.framing == counted:
			err = f.leftover()
		default:
			f.framing = lines
			err = f.line()
		}
		if err != nil {
			return err
		}
	}
}

// length는 "길이 <PRI>"로 시작하면 길이를 읽고 길이와 공백을 건너뛴다. 아니면 0이다. PRI까지 확인하므로 "404 <html>"을 길이로
// 읽지 않는다. 짧은 메시지에서 오지 않을 글자를 기다리지 않게 한 글자씩 본다.
func (f *frames) length() int {
	for n := 1; n <= maxLengthDigit+1; n++ {
		b, err := f.r.Peek(n)
		if err != nil {
			return 0
		}
		if c := b[n-1]; c == ' ' && n > 1 {
			size, _ := strconv.Atoi(string(b[:n-1]))
			for end := n + 1; end <= n+len("<191>"); end++ {
				if b, err = f.r.Peek(end); err != nil || b[end-1] == '\n' {
					return 0
				}
				if _, _, ok := priority(string(b[n:])); ok {
					_, _ = f.r.Discard(n)
					return size
				}
			}
			return 0
		} else if c < '0' || c > '9' || b[0] == '0' {
			return 0
		}
	}
	return 0
}

// counted는 길이가 n인 메시지를 읽는다. 도중에 끝나면 받은 데까지 넣는다.
func (f *frames) counted(n int) error {
	p := whole
	if n > maxMessageBytes {
		p = head
	}
	buf := make([]byte, min(n, maxMessageBytes))
	for n > 0 {
		got, err := io.ReadFull(f.r, buf[:min(n, len(buf))])
		if err != nil {
			f.put(buf[:got], max(p, head))
			return err
		}
		f.put(buf[:got], p)
		n, p = n-got, rest
	}
	return nil
}

// leftover는 길이로 나누는 연결에서 길이가 없는 부분을 줄바꿈까지 읽는다. 앞의 길이가 틀려 남은 조각이므로 저장만 한다. 다음
// 줄에서 길이를 다시 찾으며, 줄바꿈이 없으면 찾을 수 없어 연결을 닫는다. 그래야 보내는 쪽이 새 연결에서 다시 맞춘다.
func (f *frames) leftover() error {
	data, err := f.r.ReadSlice('\n')
	if len(bytes.TrimSpace(data)) > 0 { // 메시지 사이의 줄바꿈은 조각이 아니다.
		f.misframed.Add(1)
		f.put(data, rest)
	}
	if err == bufio.ErrBufferFull {
		return errFraming
	}
	return err
}

// line은 줄바꿈까지 읽는다. 연결이 정상으로 닫혔으면 줄바꿈이 없는 마지막 줄도 온전한 메시지다.
func (f *frames) line() error {
	for p := whole; ; p = rest {
		data, err := f.r.ReadSlice('\n')
		if err != nil && err != io.EOF {
			p = max(p, head)
		}
		f.put(data, p)
		if err != bufio.ErrBufferFull {
			return err
		}
	}
}
