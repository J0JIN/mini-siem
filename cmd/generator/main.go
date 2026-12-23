// Command generator sends synthetic security events to the ingest API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"minisiem/internal/event"
)

// API가 동시에 저장하는 요청 수다. 넘으면 저장이 느릴 때 429를 연달아 받는 요청이 생겨 실행이 멈춘다.
const maxConcurrency = 4

func main() {
	s, err := parseFlags(os.Args[1:], os.Stderr, time.Now())
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 한 번 더 누르면 응답을 기다리지 않고 바로 끝난다.
	context.AfterFunc(ctx, stop)

	// 같은 이벤트를 다시 만들 때 필요한 값이다.
	fmt.Printf("seed=%d count=%d end=%s range=%s\n", s.gen.seed, s.gen.count, s.gen.end.Format(time.RFC3339Nano), s.gen.span)
	res := s.run(ctx)
	report(os.Stdout, res, s.gen.count)
	if !res.complete(s.gen.count) {
		os.Exit(1)
	}
}

func parseFlags(args []string, output io.Writer, now time.Time) (sender, error) {
	var s sender
	fs := flag.NewFlagSet("generator", flag.ContinueOnError)
	fs.SetOutput(output)
	base := fs.String("url", "http://127.0.0.1:8080", "수집 API 주소")
	fs.IntVar(&s.gen.count, "count", 1000, "보낼 이벤트 수")
	fs.IntVar(&s.batch, "batch", 5000, fmt.Sprintf("요청 하나의 이벤트 수(1~%d)", event.MaxBulkEvents))
	fs.IntVar(&s.concurrency, "concurrency", 4, fmt.Sprintf("동시 요청 수(1~%d)", maxConcurrency))
	fs.IntVar(&s.rate, "rate", 0, "초당 이벤트 수. 0이면 제한하지 않는다")
	fs.Uint64Var(&s.gen.seed, "seed", 1, "seed, count, end, range가 같으면 같은 이벤트를 만든다")
	fs.TextVar(&s.gen.end, "end", now.UTC().Truncate(time.Millisecond), "가장 최근 이벤트의 시각(RFC 3339)")
	fs.DurationVar(&s.gen.span, "range", time.Hour, "end 이전으로 이벤트를 펼칠 시간")
	if err := fs.Parse(args); err != nil {
		return s, err
	}

	target, err := url.Parse(*base)
	switch {
	case fs.NArg() > 0:
		return s, fmt.Errorf("알 수 없는 인자: %s", fs.Arg(0))
	case err != nil || target.Scheme != "http" && target.Scheme != "https" || target.Host == "":
		return s, errors.New("-url은 http:// 또는 https:// 주소여야 합니다")
	case s.gen.count < 1:
		return s, errors.New("-count는 1 이상이어야 합니다")
	case s.batch < 1 || s.batch > event.MaxBulkEvents:
		return s, fmt.Errorf("-batch는 1~%d이어야 합니다", event.MaxBulkEvents)
	case s.concurrency < 1 || s.concurrency > maxConcurrency:
		return s, fmt.Errorf("-concurrency는 1~%d이어야 합니다", maxConcurrency)
	case s.rate < 0:
		return s, errors.New("-rate는 0 이상이어야 합니다")
	case s.gen.span <= 0 || s.gen.end.Add(-s.gen.span).Before(now.Add(-event.Retention)):
		return s, fmt.Errorf("-range는 0보다 크고, 시작 시각이 보관 기간(%s)보다 최근이어야 합니다", event.Retention)
	case s.gen.end.After(now.Add(24 * time.Hour)):
		return s, errors.New("-end는 24시간 뒤보다 늦을 수 없습니다")
	}

	s.url = strings.TrimRight(*base, "/") + "/api/v1/events/bulk"
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = s.concurrency // 기본값 2로는 요청마다 연결을 새로 맺는다.
	s.client = &http.Client{Transport: transport, Timeout: requestTimeout}
	return s, nil
}

// complete는 중단되어 보내지 못한 이벤트가 있어도 false다.
func (t stats) complete(count int) bool { return t.accepted == count }

func report(w io.Writer, t stats, count int) {
	fmt.Fprintf(w, `보낸 이벤트       %d
보내지 않음       %d
accepted          %d
rejected          %d
duplicates        %d (accepted에 포함)
재시도 횟수       %d
저장 확인 안 됨   %d
걸린 시간         %s
초당 저장 건수    %.0f
`, t.sent, count-t.sent, t.accepted, t.rejected, t.duplicates, t.retries, t.unconfirmed,
		t.elapsed.Round(time.Millisecond), float64(t.accepted)/t.elapsed.Seconds())
	if t.rejection != nil {
		fmt.Fprintf(w, "거부 이유의 예: %v\n", t.rejection.Errors)
	}
	if t.failure != nil {
		fmt.Fprintf(w, "멈춘 이유: %v\n", t.failure)
	}
}
