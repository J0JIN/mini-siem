package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/platform/database"
	"minisiem/internal/platform/httpserver"
)

type pingFunc func(context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

func noSummary(context.Context) healthSummary { return healthSummary{} }

const noSummaryJSON = `,"summary":{"window_seconds":0,"ingest_failures":0,"slow_searches":0,"rule_runs":null,"rule_failures":null,"rule_delay_seconds":null}`

func TestHealth(t *testing.T) {
	up := pingFunc(func(context.Context) error { return nil })
	down := pingFunc(func(context.Context) error {
		return errors.New("dial postgres://user:secret-value@db.example:5432")
	})
	slow := pingFunc(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	// context를 무시하는 드라이버 호출도 응답을 붙잡지 못해야 한다.
	release := make(chan struct{})
	defer close(release)
	stuck := pingFunc(func(context.Context) error { <-release; return nil })

	tests := []struct {
		name                 string
		clickhouse, postgres Pinger
		wantCode             int
		wantBody             string // summary는 뺀다.
	}{
		{"정상", up, up, 200, `{"status":"ok","components":{"api":"ok","clickhouse":"ok","postgres":"ok"}}`},
		{"PostgreSQL 장애", up, down, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"ok","postgres":"unavailable"},"code":"database_unavailable","message":"일부 DB가 준비되지 않았습니다.","details":{"unavailable":["postgres"]},"request_id":"req-1"}`},
		{"ClickHouse 장애", down, up, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"ok"},"code":"database_unavailable","message":"일부 DB가 준비되지 않았습니다.","details":{"unavailable":["clickhouse"]},"request_id":"req-1"}`},
		{"모두 장애", down, down, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"unavailable"},"code":"database_unavailable","message":"일부 DB가 준비되지 않았습니다.","details":{"unavailable":["clickhouse","postgres"]},"request_id":"req-1"}`},
		{"timeout", up, slow, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"ok","postgres":"unavailable"},"code":"database_unavailable","message":"일부 DB가 준비되지 않았습니다.","details":{"unavailable":["postgres"]},"request_id":"req-1"}`},
		{"context 무시", stuck, slow, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"unavailable"},"code":"database_unavailable","message":"일부 DB가 준비되지 않았습니다.","details":{"unavailable":["clickhouse","postgres"]},"request_id":"req-1"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			handler := healthHandler(slog.New(slog.NewTextHandler(&logs, nil)),
				map[string]Pinger{"clickhouse": tt.clickhouse, "postgres": tt.postgres}, noSummary, 200*time.Millisecond)

			rec := httptest.NewRecorder()
			start := time.Now()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
			req.Header.Set(httpserver.RequestIDHeader, "req-1")
			httpserver.WithRequestID(handler).ServeHTTP(rec, req)

			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("응답 시간 = %v, timeout이 적용되지 않음", elapsed)
			}
			if rec.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantCode)
			}
			if got := strings.Replace(strings.TrimSpace(rec.Body.String()), noSummaryJSON, "", 1); got != tt.wantBody {
				t.Errorf("body = %s, want %s", got, tt.wantBody)
			}
			if strings.Contains(logs.String(), "secret-value") || strings.Contains(logs.String(), "db.example") {
				t.Errorf("로그에 드라이버 오류 원문이 노출됨: %s", logs.String())
			}
		})
	}
}

func TestHealthLogsCause(t *testing.T) {
	down := pingFunc(func(context.Context) error { return errors.New("refused") })
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	for _, tt := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"DB 장애", context.Background(), true},
		{"클라이언트 취소", canceled, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			handler := healthHandler(slog.New(slog.NewTextHandler(&logs, nil)), map[string]Pinger{"postgres": down}, noSummary, time.Second)
			handler(httptest.NewRecorder(), httptest.NewRequestWithContext(tt.ctx, http.MethodGet, "/api/v1/health", nil))
			if got := strings.Contains(logs.String(), "component=postgres cause=connect"); got != tt.want {
				t.Errorf("장애 로그 = %v, want %v: %s", got, tt.want, logs.String())
			}
		})
	}
}

// 멈춘 ClickHouse에 health 요청이 몰려도 저장에 쓸 연결 자리가 남아야 한다.
func TestHealthKeepsPoolAvailable(t *testing.T) {
	// 연결은 맺어지지만 handshake에 응답하지 않는 서버
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := database.OpenClickHouse("clickhouse://" + listener.Addr().String() + "/minisiem")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	handler := healthHandler(slog.New(slog.DiscardHandler), map[string]Pinger{"clickhouse": conn}, noSummary, 200*time.Millisecond)

	var wg sync.WaitGroup
	for range 2 * conn.Stats().MaxOpenConns {
		wg.Go(func() {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want 503", rec.Code)
			}
		})
	}
	wg.Wait()
	// 응답은 끝났지만 드라이버는 DialTimeout까지 자리를 놓지 않는다.
	if got := conn.Stats().Open; got != 1 {
		t.Errorf("health가 쓰는 연결 = %d/%d, want 1", got, conn.Stats().MaxOpenConns)
	}
}

// 먼저 온 요청이 끊겨도 같은 확인을 기다리던 요청은 결과를 받고, 다음 요청은 새로 확인한다.
func TestSharedCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, result := 0, error(nil)
		ping := &shared[int]{timeout: time.Minute, call: func(ctx context.Context) (int, error) {
			calls++
			select {
			case <-time.After(time.Second):
				return calls, result
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}}
		first, cancel := context.WithCancel(t.Context())
		firstErr, secondErr := make(chan error, 1), make(chan error, 1)
		go func() { _, err := ping.get(first); firstErr <- err }()
		synctest.Wait()
		go func() { _, err := ping.get(t.Context()); secondErr <- err }()
		synctest.Wait()
		cancel()
		if err := <-firstErr; !errors.Is(err, context.Canceled) {
			t.Errorf("끊긴 요청의 err = %v", err)
		}
		if err := <-secondErr; err != nil || calls != 1 {
			t.Errorf("기다리던 요청의 err = %v, 확인 %d번", err, calls)
		}

		result = errors.New("down")
		if n, err := ping.get(t.Context()); err != result || calls != 2 || n != 2 {
			t.Errorf("다음 요청의 err = %v, 확인 %d번", err, calls)
		}
	})
}

func TestRoutes(t *testing.T) {
	up := pingFunc(func(context.Context) error { return nil })
	handler := newHandler(slog.New(slog.DiscardHandler), up, up, nil, nil, nil)

	for _, path := range []string{"/", "/api/v1/health"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s status = %d, want %d", path, rec.Code, http.StatusOK)
		}
		if rec.Header().Get("X-Request-ID") == "" {
			t.Errorf("%s X-Request-ID header not set", path)
		}
	}
}
