package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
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

// shared는 동시에 온 DB 호출을 하나로 합친다. ClickHouse 드라이버는 handshake에서 context를 무시하고
// DialTimeout까지 연결 풀의 자리를 차지하므로, 요청마다 확인하면 멈춘 DB에서 이벤트 저장이 자리를 얻지 못한다.
// 그래서 DB가 복구돼도 진행 중인 확인이 끝날 때까지는 실패로 보일 수 있다.
type shared[T any] struct {
	logger  *slog.Logger
	call    func(ctx context.Context) (T, error)
	timeout time.Duration

	mu      sync.Mutex
	current *sharedCall[T] // 진행 중인 호출. 없으면 nil이다.
}

type sharedCall[T any] struct {
	done chan struct{}
	// done이 닫힌 뒤에만 읽는다.
	value T
	err   error
}

func (p *shared[T]) get(ctx context.Context) (T, error) {
	p.mu.Lock()
	call := p.current
	if call == nil {
		call = &sharedCall[T]{done: make(chan struct{})}
		p.current = call
		go func() {
			// 먼저 온 요청이 끊겨도 함께 기다리는 요청에는 영향이 없도록 요청의 ctx를 쓰지 않는다.
			ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
			defer cancel()
			// await와 같은 이유로 panic을 막는다.
			defer func() {
				if recover() != nil {
					p.logger.Error("shared database call panicked", "stack", string(debug.Stack()))
					call.err = errors.New("panic")
				}
				p.mu.Lock()
				p.current = nil
				p.mu.Unlock()
				close(call.done)
			}()
			call.value, call.err = p.call(ctx)
		}()
	}
	p.mu.Unlock()

	select {
	case <-call.done:
		return call.value, call.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

type healthResponse struct {
	Status     string            `json:"status"`
	Components map[string]string `json:"components"`
	Summary    healthSummary     `json:"summary"`
	// 503일 때만 공통 오류 형식의 필드를 함께 넣는다.
	*errorBody
}

type healthDetails struct {
	Unavailable []string `json:"unavailable"`
}

// healthHandler는 API 프로세스와 각 DB의 준비 상태를 구분해 응답한다.
// 응답 자체가 프로세스 정상을 뜻하고, 준비되지 않은 DB가 있으면 503이다. 요약은 상태 코드에 영향을 주지 않는다.
func healthHandler(logger *slog.Logger, dbs map[string]Pinger, summarize func(context.Context) healthSummary, timeout time.Duration) http.HandlerFunc {
	checks := make(map[string]*shared[struct{}], len(dbs))
	for name, db := range dbs {
		checks[name] = &shared[struct{}]{logger: logger, timeout: timeout, call: func(ctx context.Context) (struct{}, error) {
			return struct{}{}, db.Ping(ctx)
		}}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()

		type pingResult struct {
			name string
			err  error
		}
		// 버퍼가 있어 응답이 먼저 끝나도 고루틴이 전송에서 막히지 않는다.
		pings := make(chan pingResult, len(dbs))
		for name, check := range checks {
			go func() {
				_, err := check.get(ctx)
				pings <- pingResult{name, err}
			}()
		}
		summary := make(chan healthSummary, 1)
		go func() { summary <- summarize(ctx) }()

		// 도착한 순서로 받아야 느린 DB를 기다리다 정상 DB까지 timeout으로 처리하지 않는다.
		errs := make(map[string]error, len(dbs))
		for len(errs) < len(dbs) && ctx.Err() == nil {
			select {
			case ping := <-pings:
				errs[ping.name] = ping.err
			case <-ctx.Done():
			}
		}

		resp := healthResponse{Status: "ok", Components: map[string]string{"api": "ok"}, Summary: <-summary}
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
			resp.errorBody = &errorBody{
				Code:      "database_unavailable",
				Message:   "일부 DB가 준비되지 않았습니다.",
				Details:   healthDetails{Unavailable: unavailable},
				RequestID: requestID,
			}
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, code, resp)
	}
}
