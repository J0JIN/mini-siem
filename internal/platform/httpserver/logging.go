package httpserver

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// statusRecorder는 응답 상태 코드를 기록한다.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap은 http.ResponseController가 연결의 제한 시간을 바꿀 수 있게 한다.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// WithLogging은 요청 정보를 구조화 로그로 남긴다.
func WithLogging(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			start := time.Now()

			next.ServeHTTP(rec, r)

			logger.Info("http request",
				"request_id", RequestIDFromContext(r.Context()),
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		})
	}
}

// WithPanicLog는 panic의 위치만 남기고 연결을 끊는다. net/http가 직접 처리하면 입력이 들어 있을 수 있는 panic 값까지 남긴다.
func WithPanicLog(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if v := recover(); v != nil {
					if v != http.ErrAbortHandler {
						logger.Error("http handler panicked",
							"request_id", RequestIDFromContext(r.Context()), "stack", string(debug.Stack()))
					}
					panic(http.ErrAbortHandler)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
