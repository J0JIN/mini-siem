package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
	"minisiem/internal/search"
)

// ruleStoreTimeout은 규칙과 Alert의 PostgreSQL 호출 하나의 제한 시간이다. 수동 실행은 읽기와 claim에 두 번을 모두 써도
// detection.EvaluateTimeout 안에 평가를 시작한다.
const ruleStoreTimeout = 2 * time.Second

// RuleStore는 규칙 API가 쓰는 저장소다. 계약은 metastore.Store를 따른다.
type RuleStore interface {
	ListRules(ctx context.Context) ([]metastore.Rule, error)
	GetRule(ctx context.Context, id string) (metastore.Rule, error)
	GetRuleNow(ctx context.Context, id string) (metastore.Rule, time.Time, error)
	CreateRule(ctx context.Context, by metastore.Actor, spec metastore.RuleSpec) (metastore.Rule, error)
	UpdateRule(ctx context.Context, by metastore.Actor, id string, spec metastore.RuleSpec) (metastore.Rule, error)
	DeleteRule(ctx context.Context, by metastore.Actor, id string) error
	ClaimRuleByID(ctx context.Context, by metastore.Actor, id string, lease time.Duration) (metastore.Claim, error)
	detection.Completer
}

type ruler struct {
	logger *slog.Logger
	store  RuleStore
	search *searcher
}

type ruleRequest struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	Enabled         *bool  `json:"enabled"` // 빠뜨린 PUT이 규칙을 조용히 끄지 않도록 필수로 받는다.
	Query           string `json:"query"`
	WindowSeconds   int32  `json:"window_seconds"`
	Threshold       int32  `json:"threshold"`
	GroupBy         string `json:"group_by"`
	DistinctField   string `json:"distinct_field"`
	Severity        int16  `json:"severity"`
	CooldownSeconds int32  `json:"cooldown_seconds"`
	ScheduleSeconds int32  `json:"schedule_seconds"`
	SingleAlert     bool   `json:"single_alert"`
}

type ruleResponse struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	Description     string       `json:"description"`
	Enabled         bool         `json:"enabled"`
	Query           string       `json:"query"`
	WindowSeconds   int32        `json:"window_seconds"`
	Threshold       int32        `json:"threshold"`
	GroupBy         string       `json:"group_by"`
	DistinctField   string       `json:"distinct_field"`
	Severity        int16        `json:"severity"`
	CooldownSeconds int32        `json:"cooldown_seconds"`
	ScheduleSeconds int32        `json:"schedule_seconds"`
	SingleAlert     bool         `json:"single_alert"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
	LastRun         *runResponse `json:"last_run"` // 끝난 실행이 없으면 null
}

type runResponse struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Success    bool      `json:"success"`
	ErrorCode  string    `json:"error_code"` // 성공이면 빈 문자열
}

func newRuleResponse(rule metastore.Rule) ruleResponse {
	resp := ruleResponse{
		ID: rule.ID, Name: rule.Name, Description: rule.Description, Enabled: rule.Enabled, Query: rule.Query,
		WindowSeconds: rule.WindowSeconds, Threshold: rule.Threshold, GroupBy: rule.GroupBy, DistinctField: rule.DistinctField, Severity: rule.Severity,
		CooldownSeconds: rule.CooldownSeconds, ScheduleSeconds: rule.ScheduleSeconds, SingleAlert: rule.SingleAlert,
		CreatedAt: rule.CreatedAt.UTC(), UpdatedAt: rule.UpdatedAt.UTC(),
	}
	if run := rule.LastRun; run != nil {
		resp.LastRun = &runResponse{run.StartedAt.UTC(), run.FinishedAt.UTC(), run.ErrorCode == "", run.ErrorCode}
	}
	return resp
}

// evaluationResponse는 Preview와 수동 실행이 함께 쓴다.
type evaluationResponse struct {
	From       time.Time           `json:"from"`
	To         time.Time           `json:"to"`
	Detections []detectionResponse `json:"detections"`
	Truncated  bool                `json:"truncated"`
}

type detectionResponse struct {
	GroupKey         string    `json:"group_key"`
	EventCount       int64     `json:"event_count"`
	DistinctCount    int64     `json:"distinct_count,omitempty"` // distinct_field가 있는 규칙에서만
	FirstSeen        time.Time `json:"first_seen"`
	LastSeen         time.Time `json:"last_seen"`
	EvidenceEventIDs []string  `json:"evidence_event_ids"`
}

func newEvaluationResponse(res detection.Evaluation) evaluationResponse {
	resp := evaluationResponse{res.From, res.To, make([]detectionResponse, len(res.Detections)), res.Truncated}
	for i, d := range res.Detections {
		resp.Detections[i] = detectionResponse{d.GroupKey, d.EventCount, d.DistinctCount, d.FirstSeen, d.LastSeen, d.EvidenceEventIDs}
	}
	return resp
}

func (h *ruler) collection(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		h.save(w, r, http.StatusCreated, h.store.CreateRule)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	rules, err := h.store.ListRules(ctx)
	if err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	items := make([]ruleResponse, len(rules))
	for i, rule := range rules {
		items[i] = newRuleResponse(rule)
	}
	respondFresh(w, http.StatusOK, map[string]any{"items": items})
}

func (h *ruler) item(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "규칙")
	if !ok {
		return
	}
	if r.Method == http.MethodPut {
		h.save(w, r, http.StatusOK, func(ctx context.Context, by metastore.Actor, spec metastore.RuleSpec) (metastore.Rule, error) {
			return h.store.UpdateRule(ctx, by, id, spec)
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	if r.Method == http.MethodDelete {
		if err := h.store.DeleteRule(ctx, currentUser(r), id); err != nil {
			h.writeRuleError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rule, err := h.store.GetRule(ctx, id)
	if err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	respondFresh(w, http.StatusOK, newRuleResponse(rule))
}

// save는 본문을 검증해 write로 저장하고 저장된 규칙으로 응답한다.
func (h *ruler) save(w http.ResponseWriter, r *http.Request, status int, write func(context.Context, metastore.Actor, metastore.RuleSpec) (metastore.Rule, error)) {
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req ruleRequest
	if err := decodeStrict(body, &req); err != nil {
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) && wrongType.Field != "" {
			writeInvalidRule(w, r, []detection.Problem{{Field: wrongType.Field, Message: "has the wrong type or is out of range"}})
			return
		}
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"요청은 규칙의 필드만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	spec := metastore.RuleSpec{
		Name: req.Name, Description: req.Description, Query: req.Query,
		WindowSeconds: req.WindowSeconds, Threshold: req.Threshold, GroupBy: req.GroupBy, DistinctField: req.DistinctField, Severity: req.Severity,
		CooldownSeconds: req.CooldownSeconds, ScheduleSeconds: req.ScheduleSeconds, SingleAlert: req.SingleAlert,
	}
	problems := detection.Validate(spec)
	if req.Enabled == nil {
		problems = append(problems, detection.Problem{Field: "enabled", Message: "is required"})
	} else {
		spec.Enabled = *req.Enabled
	}
	if len(problems) > 0 {
		writeInvalidRule(w, r, problems)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	rule, err := write(ctx, currentUser(r), spec)
	if err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	respondFresh(w, status, newRuleResponse(rule))
}

// preview는 저장된 규칙을 지금의 DB 시각으로 평가한다. PostgreSQL에는 아무것도 쓰지 않는다.
func (h *ruler) preview(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id, ok := pathID(w, r, "규칙")
	if !ok {
		return
	}
	readCtx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	rule, now, err := h.store.GetRuleNow(readCtx, id)
	if err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	h.evaluate(w, r, start, func(ctx context.Context, events detection.EventStore) (detection.Evaluation, error) {
		res, err := detection.Evaluate(ctx, events, rule, now)
		if err != nil {
			return res, &detection.EvaluationError{Err: err}
		}
		return res, nil
	})
}

// run은 worker와 같은 claim과 완료 절차로 규칙 하나를 바로 실행한다.
func (h *ruler) run(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id, ok := pathID(w, r, "규칙")
	if !ok {
		return
	}
	// 검색과 함께 쓰는 자리를 얻기 전에 PostgreSQL이 응답하는지 확인한다. 자리를 얻고 기다리면 검색이 막힌다.
	readCtx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	if _, err := h.store.GetRule(readCtx, id); err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	h.evaluate(w, r, start, func(ctx context.Context, events detection.EventStore) (detection.Evaluation, error) {
		// 클라이언트가 끊어 claim의 응답을 받지 못하면 아무도 lease를 풀지 못한다.
		claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ruleStoreTimeout)
		defer cancel()
		claim, err := h.store.ClaimRuleByID(claimCtx, currentUser(r), id, detection.Lease)
		if err != nil {
			return detection.Evaluation{}, err
		}
		logger := h.logger.With("request_id", httpserver.RequestIDFromContext(r.Context()))
		return detection.Execute(ctx, logger, events, h.store, claim)
	})
}

// evaluate는 검색과 같은 자리를 얻어 call을 실행하고 결과로 응답한다.
func (h *ruler) evaluate(w http.ResponseWriter, r *http.Request, start time.Time,
	call func(context.Context, detection.EventStore) (detection.Evaluation, error)) {
	_ = http.NewResponseController(w).SetWriteDeadline(start.Add(responseLimit))
	if !h.search.reserve(w, r) {
		return
	}
	defer func() { <-h.search.responding }()
	ctx, cancel := context.WithDeadline(r.Context(), start.Add(detection.EvaluateTimeout))
	defer cancel()
	if !h.search.acquire(ctx, w, r) {
		return
	}
	events := &slotEvents{searcher: h.search}
	defer events.release()
	res, err := call(ctx, events)
	if err != nil {
		h.writeRuleError(w, r, err)
		return
	}
	respondFresh(w, http.StatusOK, newEvaluationResponse(res))
}

// slotEvents는 이미 얻은 검색 자리 하나로 평가 쿼리를 한 번 실행한다.
type slotEvents struct {
	*searcher
	used bool
}

// MatchGroups는 저장소가 기한을 무시해도 storeGrace 안에 반환한다. 자리는 쿼리가 실제로 끝나야 비운다.
func (e *slotEvents) MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]eventstore.MatchedGroup, error) {
	e.used = true
	return await(ctx, e.logger, func() { <-e.searching }, func() ([]eventstore.MatchedGroup, error) {
		return e.store.MatchGroups(ctx, filter, by, distinct, scope, threshold, limit)
	})
}

// release는 쿼리를 실행하지 않았을 때 자리를 비운다.
func (e *slotEvents) release() {
	if !e.used {
		<-e.searching
	}
}

// pathID는 경로의 id를 읽는다. 잘못됐으면 오류로 응답하고 false를 반환한다.
func pathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id := strings.ToLower(r.PathValue("id"))
	if !event.ValidID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_id", name+" id는 UUID여야 합니다.", nil)
		return "", false
	}
	return id, true
}

// respondFresh는 바뀔 수 있는 값을 브라우저가 다시 쓰지 않게 한다. body에는 인코딩에 실패하는 값이 없다.
func respondFresh(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	_ = writeJSON(w, status, body)
}

func writeInvalidRule(w http.ResponseWriter, r *http.Request, problems []detection.Problem) {
	writeError(w, r, http.StatusBadRequest, "invalid_rule", "규칙이 올바르지 않습니다.", map[string]any{"errors": problems})
}

func (h *ruler) writeRuleError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	switch {
	case errors.Is(err, metastore.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "rule_not_found", "규칙을 찾지 못했습니다.", nil)
		return
	case errors.Is(err, metastore.ErrRuleBusy):
		writeError(w, r, http.StatusConflict, "rule_running", "규칙이 이미 실행 중입니다. 잠시 뒤 다시 시도하세요.", nil)
		return
	case errors.Is(err, metastore.ErrLeaseLost):
		writeError(w, r, http.StatusConflict, "rule_changed", "실행하는 동안 규칙이 바뀌어 결과를 버렸습니다.", nil)
		return
	}
	// metastore와 eventstore의 오류에는 입력값, SQL, 주소가 없다.
	h.logger.Error("rule request failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
	status, code, message := http.StatusServiceUnavailable, "rule_store_failed",
		"규칙 저장소가 요청을 처리하지 못했습니다. 바꾸는 요청이었다면 반영됐는지 확인한 뒤 다시 시도하세요."
	var evaluation *detection.EvaluationError
	if errors.As(err, &evaluation) {
		code, message = "evaluation_failed", "규칙을 평가하지 못했습니다. 잠시 뒤 다시 시도하세요."
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout), errors.Is(err, eventstore.ErrPoolTimeout):
			code, message = "evaluation_timeout", "제한 시간 안에 평가를 끝내지 못했습니다. window를 줄이거나 조건을 더하세요."
		case errors.Is(err, eventstore.ErrMemoryLimit):
			code, message = "evaluation_memory_limit", "평가에 쓸 수 있는 메모리를 넘었습니다. window를 줄이거나 조건을 더하세요."
		case errors.Is(err, detection.ErrInvalidRule):
			status, code, message = http.StatusUnprocessableEntity, "stored_rule_invalid", "저장된 규칙을 해석할 수 없습니다. 규칙을 고쳐 다시 저장하세요."
		}
	}
	writeError(w, r, status, code, message, nil)
}
