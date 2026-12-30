package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
	"minisiem/internal/search"
)

const recentAlerts = 10

type dashboardResponse struct {
	From   time.Time       `json:"from"` // 분에 맞춘 실제 조회 구간
	To     time.Time       `json:"to"`
	Events dashboardEvents `json:"events"`
	Alerts dashboardAlerts `json:"alerts"`
}

// 이벤트와 Alert는 저장소가 달라 한쪽만 실패할 수 있다. 실패한 쪽에는 error만 있고 다른 필드는 없다.
type dashboardEvents struct {
	*eventstore.Dashboard
	Error *partError `json:"error"`
}

type dashboardAlerts struct {
	*alertSummary
	Error *partError `json:"error"`
}

type alertSummary struct {
	Open     int64                     `json:"open"`
	Severity []metastore.SeverityCount `json:"severity"` // open인 Alert만 센다.
	Recent   []alertResponse           `json:"recent"`   // 모든 상태에서 만든 시각의 최신순

	InvestigatingNewGroups int64 `json:"investigating_new_groups"` // 확인한 뒤에 그룹이 더해진 investigating Alert의 수
}

// dashboard는 구간의 이벤트 요약과 현재 Alert를 함께 돌려준다.
func (h *alerter) dashboard(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	query, err := url.ParseQuery(r.URL.RawQuery)
	valid := err == nil
	for name, values := range query { // 모르는 조건을 무시하면 걸러진 결과로 오해한다.
		valid = valid && (name == "from" || name == "to") && len(values) == 1
	}
	if !valid {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "from과 to만 한 번씩 쓸 수 있습니다.", nil)
		return
	}
	scope, ok := parseScope(w, r, query.Get("from"), query.Get("to"))
	if !ok {
		return
	}
	scope.From = scope.From.UTC().Truncate(time.Minute)
	scope.To = scope.To.UTC().Add(time.Minute - time.Millisecond).Truncate(time.Minute)
	if _, err := search.CompileFilter(nil, scope); err != nil {
		writeRangeError(w, r)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(start.Add(responseLimit))

	// 검색과 함께 쓰는 자리는 PostgreSQL이 응답한 뒤에 얻는다. 자리를 얻고 기다리면 검색이 막힌다.
	resp := dashboardResponse{From: scope.From, To: scope.To}
	alerts, err := h.summarizeAlerts(r.Context())
	if err != nil {
		h.logDashboardError(r, "dashboard alerts failed", err)
		resp.Alerts.Error = &partError{"alert_store_failed", "Alert를 읽지 못했습니다. 잠시 뒤 다시 시도하세요."}
	} else {
		resp.Alerts.alertSummary = &alerts
	}

	if h.search.tryReserve() {
		defer func() { <-h.search.responding }()
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(requestTimeout))
		defer cancel()
		var events eventstore.Dashboard
		events, err = readSlot(ctx, h.search, func(ctx context.Context) (eventstore.Dashboard, error) {
			return h.search.store.Dashboard(ctx, scope, time.Now())
		})
		resp.Events.Dashboard = &events
	} else {
		err = errBusy
	}
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	if err != nil {
		if !errors.Is(err, errBusy) { // 검색의 429처럼 장애로 남기지 않는다.
			h.logDashboardError(r, "dashboard events failed", err)
		}
		resp.Events = dashboardEvents{Error: newDashboardError(err)}
	}
	respondFresh(w, http.StatusOK, resp)
}

func (h *alerter) summarizeAlerts(ctx context.Context) (alertSummary, error) {
	ctx, cancel := context.WithTimeout(ctx, ruleStoreTimeout)
	defer cancel()
	res := alertSummary{Severity: []metastore.SeverityCount{}, Recent: []alertResponse{}}
	counts, err := h.store.CountOpenAlerts(ctx)
	if err != nil {
		return res, err
	}
	for _, c := range counts {
		res.Open += c.Count
		res.Severity = append(res.Severity, c)
	}
	if res.InvestigatingNewGroups, err = h.store.CountNewGroupAlerts(ctx); err != nil {
		return res, err
	}
	alerts, err := h.store.ListAlerts(ctx, metastore.AlertFilter{Limit: recentAlerts})
	for _, a := range alerts {
		res.Recent = append(res.Recent, newAlertResponse(a))
	}
	return res, err
}

// logDashboardError의 err는 저장소의 오류라 SQL, 주소, 이벤트의 값이 없다. 클라이언트가 끊은 것은 남기지 않는다.
func (h *alerter) logDashboardError(r *http.Request, message string, err error) {
	if r.Context().Err() == nil {
		h.logger.Error(message, "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
	}
}

func newDashboardError(err error) *partError {
	switch {
	case errors.Is(err, errBusy):
		return &partError{"too_many_requests", "처리 중인 검색이 많아 이벤트를 읽지 않았습니다. 잠시 뒤 다시 시도하세요."}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout), errors.Is(err, eventstore.ErrPoolTimeout):
		return &partError{"search_timeout", "제한 시간 안에 이벤트를 읽지 못했습니다. 기간을 좁히세요."}
	case errors.Is(err, eventstore.ErrMemoryLimit):
		return &partError{"search_memory_limit", "이벤트를 읽는 데 쓸 수 있는 메모리를 넘었습니다. 기간을 좁히세요."}
	}
	return &partError{"search_failed", "이벤트를 읽지 못했습니다. 계속되면 API 로그를 확인하세요."}
}
