// Command collector tails one log file and sends its lines to the ingest API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"minisiem/internal/bulk"
	"minisiem/internal/event"
	"minisiem/internal/platform/logging"
)

func main() {
	c, fromEnd, err := parseFlags(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	c.logger = logging.New("info")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 한 번 더 누르면 응답을 기다리지 않고 바로 끝난다.
	context.AfterFunc(ctx, stop)

	if err := c.run(ctx, fromEnd); err != nil {
		c.logger.Error("collector failed", "error", err)
		os.Exit(1)
	}
	c.logger.Info("collector stopped", "offset", c.state.Offset)
}

func parseFlags(args []string, output io.Writer) (c *collector, fromEnd bool, err error) {
	c = &collector{}
	fs := flag.NewFlagSet("collector", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&c.path, "file", "", "읽을 로그 파일(필수)")
	fs.StringVar(&c.statePath, "state", "", "읽은 위치를 남길 상태 파일(필수)")
	fs.BoolVar(&fromEnd, "from-end", false, "상태 파일이 없을 때 이미 있는 내용을 건너뛴다")
	fs.StringVar(&c.format, "format", formatText, "줄의 형식: text, linux-auth, windows-security, ecs")
	base := fs.String("url", "http://127.0.0.1:8080", "수집 API 주소")
	fs.StringVar(&c.text.SourceType, "source-type", "application", "일반 텍스트 줄과 인증이 아닌 ECS 이벤트의 source_type")
	fs.StringVar(&c.text.Source, "source", "", "일반 텍스트 줄의 source(기본값은 파일 이름)")
	fs.StringVar(&c.text.Host, "host", "", "일반 텍스트 줄의 host")
	fs.IntVar(&c.text.Severity, "severity", 1, "일반 텍스트 줄의 severity(1~5)")
	if err := fs.Parse(args); err != nil {
		return nil, false, err
	}
	switch {
	case fs.NArg() > 0:
		return nil, false, fmt.Errorf("알 수 없는 인자: %s", fs.Arg(0))
	case c.path == "" || c.statePath == "":
		return nil, false, errors.New("-file과 -state가 필요합니다")
	case !validFormat(c.format):
		return nil, false, errors.New("-format은 text, linux-auth, windows-security, ecs 중 하나여야 합니다")
	}
	if c.url, err = bulk.URL(*base); err != nil {
		return nil, false, err
	}
	if c.token, err = bulk.Token(); err != nil {
		return nil, false, err
	}
	c.client = bulk.NewClient(1)

	if c.path, err = filepath.Abs(c.path); err != nil {
		return nil, false, err
	}
	if c.statePath, err = filepath.Abs(c.statePath); err != nil {
		return nil, false, err
	}
	// 상태를 저장하면서 로그 파일을 덮어쓰면 안 된다.
	if slices.ContainsFunc(c.ownFiles(), func(own string) bool { return fold(own) == fold(c.path) }) {
		return nil, false, errors.New("-state는 -file과 다른 파일이어야 합니다")
	}
	if c.text.Source == "" {
		c.text.Source = filepath.Base(c.path)
	}
	// API와 같은 규칙으로 확인한다. 잘못된 옵션으로 모든 줄이 거부되는 것을 막는다.
	now := time.Now()
	if _, err := event.Parse(c.text.line(now, []byte("x")), now); err != nil {
		return nil, false, fmt.Errorf("옵션이 올바르지 않습니다: %w", err)
	}
	return c, fromEnd, nil
}
