package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type pingFunc func(context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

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
		wantBody             string
	}{
		{"정상", up, up, 200, `{"status":"ok","components":{"api":"ok","clickhouse":"ok","postgres":"ok"}}`},
		{"PostgreSQL 장애", up, down, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"ok","postgres":"unavailable"}}`},
		{"ClickHouse 장애", down, up, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"ok"}}`},
		{"모두 장애", down, down, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"unavailable"}}`},
		{"timeout", up, slow, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"ok","postgres":"unavailable"}}`},
		{"context 무시", stuck, slow, 503, `{"status":"degraded","components":{"api":"ok","clickhouse":"unavailable","postgres":"unavailable"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			handler := healthHandler(slog.New(slog.NewTextHandler(&logs, nil)),
				map[string]Pinger{"clickhouse": tt.clickhouse, "postgres": tt.postgres}, 200*time.Millisecond)

			rec := httptest.NewRecorder()
			start := time.Now()
			handler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))

			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("응답 시간 = %v, timeout이 적용되지 않음", elapsed)
			}
			if rec.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantCode)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tt.wantBody {
				t.Errorf("body = %s, want %s", got, tt.wantBody)
			}
			if strings.Contains(logs.String(), "secret-value") || strings.Contains(logs.String(), "db.example") {
				t.Errorf("로그에 드라이버 오류 원문이 노출됨: %s", logs.String())
			}
		})
	}
}

func TestRoutes(t *testing.T) {
	up := pingFunc(func(context.Context) error { return nil })
	handler := New(slog.New(slog.DiscardHandler), up, up)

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
