// Package api는 HTTP API와 웹 UI를 연결한다.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
	"minisiem/web"
)

// MetaStore는 규칙, Alert, 저장된 검색, 계정, 감사 로그를 함께 두는 저장소다.
type MetaStore interface {
	RuleStore
	AlertStore
	SavedSearchStore
	AuthStore
	RuleStats(ctx context.Context, window time.Duration) (metastore.RuleStats, error)
}

type route struct {
	path    string
	methods []string
	handler http.HandlerFunc
}

// routes는 API의 모든 경로다. docs/openapi.json과 다르면 테스트가 실패한다.
func routes(logger *slog.Logger, clickhouse, postgres Pinger, store EventStore, events EventSearcher, meta MetaStore) []route {
	m := newMetrics(logger, meta)
	ingest, search := newIngester(logger, m, store), newSearcher(logger, m, events)
	m.pools = []namedPool{{"clickhouse", clickhouse}, {"postgres", postgres}}
	m.slots = []namedSlots{{slotStore, ingest.storing}, {slotSearch, search.searching}, {slotResponse, search.responding}}
	rule, alert, saved := &ruler{logger, meta, search}, &alerter{logger, meta, search}, &saver{logger, meta}
	login := newLogin(logger, meta)
	list := []route{
		{"/api/v1/health", []string{"GET", "HEAD"}, healthHandler(logger, map[string]Pinger{
			"clickhouse": clickhouse,
			"postgres":   postgres,
		}, m.summary, healthTimeout)},
		{"/metrics", []string{"GET", "HEAD"}, m.handler},
		{"/api/v1/login", []string{"POST"}, login.create},
		{"/api/v1/logout", []string{"POST"}, login.remove},
		{"/api/v1/me", []string{"GET", "HEAD"}, login.show},
		{"/api/v1/events", []string{"POST"}, ingest.handler(singleRoute)},
		{"/api/v1/events/bulk", []string{"POST"}, ingest.handler(bulkRoute)},
		{"/api/v1/events/search", []string{"POST"}, countResults(m.searchRequests.addResult, search.search)},
		{"/api/v1/events/{id}", []string{"GET", "HEAD"}, search.detail},
		{"/api/v1/saved-searches", []string{"GET", "HEAD", "POST"}, saved.collection},
		{"/api/v1/saved-searches/{id}", []string{"DELETE"}, saved.remove},
		{"/api/v1/rules", []string{"GET", "HEAD", "POST"}, rule.collection},
		{"/api/v1/rules/{id}", []string{"GET", "HEAD", "PUT", "DELETE"}, rule.item},
		{"/api/v1/rules/{id}/preview", []string{"POST"}, rule.preview},
		{"/api/v1/rules/{id}/run", []string{"POST"}, rule.run},
		{"/api/v1/alerts", []string{"GET", "HEAD"}, alert.list},
		{"/api/v1/alerts/{id}", []string{"GET", "HEAD"}, alert.detail},
		{"/api/v1/alerts/{id}/status", []string{"PATCH"}, alert.setStatus},
		{"/api/v1/alerts/{id}/assignee", []string{"PATCH"}, alert.setAssignee},
		{"/api/v1/alerts/{id}/notes", []string{"POST"}, alert.addNote},
		{"/api/v1/dashboard/summary", []string{"GET", "HEAD"}, alert.dashboard},
	}
	for i, r := range list {
		switch r.path {
		case "/api/v1/health", "/metrics": // 누구나 읽는다.
		case "/api/v1/login":
			list[i].handler = sameOrigin(r.handler)
		case "/api/v1/events", "/api/v1/events/bulk":
			list[i].handler = m.countIngest(requireToken(logger, meta, r.handler))
		default: // 위에 적지 않은 경로는 새로 더한 것까지 로그인이 필요하다.
			list[i].handler = requireSession(logger, meta, r.handler)
		}
	}
	return list
}

// New는 API 라우터와 미들웨어를 구성한다.
func New(logger *slog.Logger, clickhouse, postgres Pinger, store EventStore, events EventSearcher, meta MetaStore) http.Handler {
	mux := http.NewServeMux()
	for _, route := range routes(logger, clickhouse, postgres, store, events, meta) {
		// 메서드를 패턴에 넣으면 맞지 않는 요청이 아래 "/"의 파일 서버로 넘어가고, {id}가 bulk와 충돌한다.
		mux.HandleFunc(route.path, func(w http.ResponseWriter, r *http.Request) {
			if !slices.Contains(route.methods, r.Method) {
				w.Header().Set("Allow", strings.Join(route.methods, ", "))
				writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "지원하지 않는 메서드입니다.", nil)
				return
			}
			route.handler(w, r)
		})
	}
	// 그 외 경로에는 임베디드 웹 UI를 제공한다. 화면의 파일은 로그인하지 않아도 받는다.
	files := http.FileServerFS(web.Assets)
	mux.Handle("/", files)
	// routes를 거치지 않고 더한 API도 막힌다. 없는 경로는 로그인한 뒤에만 404다.
	mux.Handle("/api/v1/", requireSession(logger, meta, files.ServeHTTP))

	var handler http.Handler = mux
	handler = httpserver.WithPanicLog(logger)(handler)
	// 요청 ID를 만든 뒤 요청 로그를 남긴다.
	handler = httpserver.WithLogging(logger)(handler)
	handler = httpserver.WithRequestID(handler)
	return handler
}
