// Command syslog receives syslog messages on a loopback address and sends them to the ingest API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"

	"minisiem/internal/bulk"
	"minisiem/internal/platform/logging"
)

func main() {
	listen, url, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	var token string
	if err == nil {
		token, err = bulk.Token()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	logger := logging.New("info")
	listener, packets, err := open(listen)
	if err != nil {
		logger.Error("syslog failed", "error", err.Error())
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 한 번 더 누르면 남은 것을 보내지 않고 바로 끝난다.
	context.AfterFunc(ctx, stop)

	logger.Info("syslog starting", "tcp", listener.Addr().String(), "udp", packets.LocalAddr().String())
	if unsent := newServer(bulk.NewClient(1), url, token, logger).run(ctx, listener, packets); unsent > 0 {
		logger.Error("syslog stopped, messages lost", "unsent", unsent)
		os.Exit(1)
	}
	logger.Info("syslog stopped", "unsent", 0)
}

func parseFlags(args []string, output io.Writer) (listen, url string, err error) {
	fs := flag.NewFlagSet("syslog", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&listen, "listen", "127.0.0.1:5514", "TCP와 UDP로 받을 주소. 이 PC 안의 주소(loopback)만 쓸 수 있다")
	base := fs.String("url", "http://127.0.0.1:8080", "수집 API 주소")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if fs.NArg() > 0 {
		return "", "", fmt.Errorf("알 수 없는 인자: %s", fs.Arg(0))
	}
	url, err = bulk.URL(*base)
	return listen, url, err
}

// open은 같은 주소에서 TCP와 UDP를 연다. 이름은 한 번만 IP로 바꾸고 loopback인지 확인한 그 IP에 묶는다.
func open(address string) (net.Listener, *net.UDPConn, error) {
	addr, err := net.ResolveTCPAddr("tcp", address)
	if err != nil {
		return nil, nil, err
	}
	// 호스트가 비어 있으면 IP가 nil이고 모든 주소라는 뜻이다.
	if !addr.IP.IsLoopback() {
		return nil, nil, fmt.Errorf("-listen %s: 127.0.0.1처럼 이 PC 안의 주소에서만 받을 수 있습니다", address)
	}
	listener, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	packets, err := net.ListenUDP("udp", &net.UDPAddr{IP: addr.IP, Port: addr.Port, Zone: addr.Zone})
	if err != nil {
		listener.Close()
		return nil, nil, err
	}
	_ = packets.SetReadBuffer(udpSocketBytes) // 운영체제가 허용하는 만큼만 늘어난다.
	return listener, packets, nil
}
