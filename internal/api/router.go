// Package api는 HTTP API와 웹 UI를 연결한다.
package api

import (
	"log/slog"
	"net/http"

	"minisiem/internal/platform/httpserver"
	"minisiem/web"
)

// New는 API 라우터와 미들웨어를 구성한다.
func New(logger *slog.Logger, clickhouse, postgres Pinger, store EventStore) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", healthHandler(logger, map[string]Pinger{
		"clickhouse": clickhouse,
		"postgres":   postgres,
	}, healthTimeout))
	ingest := newIngester(logger, store)
	mux.HandleFunc("POST /api/v1/events", ingest.handler(singleRoute))
	mux.HandleFunc("POST /api/v1/events/bulk", ingest.handler(bulkRoute))
	// 메서드가 다르면 아래 "/"의 파일 서버로 넘어가므로 경로마다 따로 받는다.
	for path, allow := range map[string]string{
		"/api/v1/health":      "GET, HEAD",
		"/api/v1/events":      "POST",
		"/api/v1/events/bulk": "POST",
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "지원하지 않는 메서드입니다.", nil)
		})
	}
	// 그 외 경로에는 임베디드 웹 UI를 제공한다.
	mux.Handle("/", http.FileServerFS(web.Assets))

	var handler http.Handler = mux
	// 요청 ID를 만든 뒤 요청 로그를 남긴다.
	handler = httpserver.WithLogging(logger)(handler)
	handler = httpserver.WithRequestID(handler)
	return handler
}
