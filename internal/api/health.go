package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"minisiem/internal/platform/database"
	"minisiem/internal/platform/httpserver"
)

// healthTimeout은 health 요청 하나에서 모든 DB 확인에 쓰는 전체 시간이다.
const healthTimeout = 2 * time.Second

// Pinger는 DB가 요청을 받을 준비가 됐는지 확인한다.
type Pinger interface {
	Ping(ctx context.Context) error
}

type healthResponse struct {
	Status     string            `json:"status"`
	Components map[string]string `json:"components"`
	// 503일 때만 공통 오류 형식의 필드를 함께 넣는다.
	*healthError
}

type healthError struct {
	Code      string        `json:"code"`
	Message   string        `json:"message"`
	Details   healthDetails `json:"details"`
	RequestID string        `json:"request_id"`
}

type healthDetails struct {
	Unavailable []string `json:"unavailable"`
}

// healthHandler는 API 프로세스와 각 DB의 준비 상태를 구분해 응답한다.
// 응답 자체가 프로세스 정상을 뜻하고, 준비되지 않은 DB가 있으면 503이다.
func healthHandler(logger *slog.Logger, dbs map[string]Pinger, timeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		type pingResult struct {
			name string
			err  error
		}
		// 버퍼가 있어 응답이 먼저 끝나도 고루틴이 전송에서 막히지 않는다.
		pings := make(chan pingResult, len(dbs))
		for name, db := range dbs {
			go func() { pings <- pingResult{name, db.Ping(ctx)} }()
		}

		// 도착한 순서로 받아야 느린 DB를 기다리다 정상 DB까지 timeout으로 처리하지 않는다.
		errs := make(map[string]error, len(dbs))
		for len(errs) < len(dbs) && ctx.Err() == nil {
			select {
			case ping := <-pings:
				errs[ping.name] = ping.err
			case <-ctx.Done():
			}
		}

		resp := healthResponse{Status: "ok", Components: map[string]string{"api": "ok"}}
		requestID := httpserver.RequestIDFromContext(r.Context())
		var unavailable []string
		for name := range dbs {
			err, answered := errs[name]
			if !answered {
				err = ctx.Err()
			}
			if err == nil {
				resp.Components[name] = "ok"
				continue
			}
			resp.Components[name] = "unavailable"
			unavailable = append(unavailable, name)
			// 클라이언트가 먼저 끊은 요청은 DB 장애로 볼 수 없다.
			if r.Context().Err() != nil {
				continue
			}
			logger.Warn("health check failed",
				"request_id", requestID,
				"component", name,
				"cause", database.ErrorKind(err),
			)
		}

		code := http.StatusOK
		if len(unavailable) > 0 {
			slices.Sort(unavailable)
			code = http.StatusServiceUnavailable
			resp.Status = "degraded"
			resp.healthError = &healthError{
				Code:      "database_unavailable",
				Message:   "일부 DB가 준비되지 않았습니다.",
				Details:   healthDetails{Unavailable: unavailable},
				RequestID: requestID,
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(resp)
	}
}
