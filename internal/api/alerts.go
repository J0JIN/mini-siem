package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
	"minisiem/internal/search"
)

const (
	// Alert 하나는 근거 id까지 최대 약 14KiB다. 목록에는 동시 상한이 없어 응답 하나를 작게 유지한다.
	maxAlertPageSize = 200

	// 규칙의 window 상한과 같다. 근거는 모두 한 번의 평가 구간에서 나온다.
	evidenceSpan = 24 * time.Hour
)

var alertStatuses = []string{metastore.StatusOpen, metastore.StatusInvestigating, metastore.StatusClosed}

// AlertStore는 Alert API가 쓰는 저장소다. 계약은 metastore.Store를 따른다.
type AlertStore interface {
	ListAlerts(ctx context.Context, f metastore.AlertFilter) ([]metastore.Alert, error)
	GetAlert(ctx context.Context, id string) (metastore.Alert, error)
	SetAlertStatus(ctx context.Context, by metastore.Actor, id, status string) (metastore.Alert, error)
	SetGroupedAlertStatus(ctx context.Context, by metastore.Actor, id, status string, groupCount int32) (metastore.Alert, error)
	SetAlertAssignee(ctx context.Context, by metastore.Actor, id, assignee string) (metastore.Alert, error)
	AddAlertNote(ctx context.Context, by metastore.Actor, id, body string) (metastore.AlertNote, error)
	ListAlertNotes(ctx context.Context, id string) ([]metastore.AlertNote, error)
	ListAlertGroups(ctx context.Context, id string, limit int32) ([]metastore.AlertGroup, error)
	CountOpenAlerts(ctx context.Context) ([]metastore.SeverityCount, error)
	CountNewGroupAlerts(ctx context.Context) (int64, error)
}

type alerter struct {
	logger *slog.Logger
	store  AlertStore
	search *searcher
}

type alertResponse struct {
	ID               string    `json:"id"`
	RuleID           string    `json:"rule_id"`
	RuleName         string    `json:"rule_name"`
	Severity         int16     `json:"severity"`
	Status           string    `json:"status"`
	GroupKey         string    `json:"group_key"`
	Title            string    `json:"title"`
	Summary          string    `json:"summary"`
	FirstSeen        time.Time `json:"first_seen"`
	LastSeen         time.Time `json:"last_seen"`
	EventCount       int64     `json:"event_count"`
	EvidenceEventIDs []string  `json:"evidence_event_ids"`
	Assignee         string    `json:"assignee"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`

	GroupCount          int32 `json:"group_count"` // 0이면 보통 Alert다.
	ConfirmedGroupCount int32 `json:"confirmed_group_count"`
}

func newAlertResponse(a metastore.Alert) alertResponse {
	return alertResponse{
		ID: a.ID, RuleID: a.RuleID, RuleName: a.RuleName, Severity: a.Severity, Status: a.Status, GroupKey: a.GroupKey,
		Title: a.Title, Summary: a.Summary, FirstSeen: a.FirstSeen.UTC(), LastSeen: a.LastSeen.UTC(), EventCount: a.EventCount,
		EvidenceEventIDs: append([]string{}, a.EvidenceEventIDs...), Assignee: a.Assignee, CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC(),
		GroupCount: a.GroupCount, ConfirmedGroupCount: a.ConfirmedGroupCount,
	}
}

// newGroupsResponse는 groups의 시각을 UTC로 바꾼다. 없으면 빈 목록이다.
func newGroupsResponse(groups []metastore.AlertGroup) []metastore.AlertGroup {
	for i := range groups {
		g := &groups[i]
		g.FirstSeen, g.LastSeen, g.AddedAt = g.FirstSeen.UTC(), g.LastSeen.UTC(), g.AddedAt.UTC()
	}
	return append([]metastore.AlertGroup{}, groups...)
}

type alertDetailResponse struct {
	alertResponse
	Groups   []metastore.AlertGroup `json:"groups"` // 최근에 더해진 순. 보통 Alert면 비어 있다.
	Notes    []metastore.AlertNote  `json:"notes"`  // 오래된 것부터
	Evidence evidence               `json:"evidence"`
}

// evidence는 근거 이벤트를 읽은 결과다. 읽지 못했으면 Error만 있고 나머지는 null이다. 없는 것과 모르는 것을 구분하기 위해서다.
type evidence struct {
	Events          []event.Event `json:"events"`            // 최신순
	MissingEventIDs []string      `json:"missing_event_ids"` // 저장소에 없는 이벤트
	Error           *partError    `json:"error"`
}

// partError는 응답의 한 부분만 읽지 못한 이유다.
type partError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (h *alerter) list(w http.ResponseWriter, r *http.Request) {
	filter, cursor, problems := parseAlertFilter(r.URL.RawQuery)
	if len(problems) > 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_filter", "목록 조건이 올바르지 않습니다.", map[string]any{"errors": problems})
		return
	}
	key := alertCursorKey(filter)
	if cursor != nil {
		before, ok := decodeAlertCursor(*cursor, key)
		if !ok {
			writeError(w, r, http.StatusBadRequest, "invalid_cursor", "커서가 올바르지 않거나 다른 조건의 목록에서 받은 것입니다.", nil)
			return
		}
		filter.Before = &before
	}
	size := filter.Limit
	filter.Limit++ // 다음 페이지가 있는지 확인한다.
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	alerts, err := h.store.ListAlerts(ctx, filter)
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	var next *string
	if len(alerts) > size {
		alerts = alerts[:size]
		encoded := encodeAlertCursor(alerts[size-1], key)
		next = &encoded
	}
	items := make([]alertResponse, len(alerts))
	for i, a := range alerts {
		items[i] = newAlertResponse(a)
	}
	page := map[string]any{"items": items, "next_cursor": next}
	if filter.GroupKey != "" {
		page["group"] = filter.GroupKey
	}
	respondFresh(w, http.StatusOK, page)
}

// parseAlertFilter는 문제를 필드마다 하나씩 모은다. 잘못 적은 조건을 무시하면 전체 목록이 결과처럼 보이므로,
// 모르는 이름과 빈 값, 되풀이한 이름도 거부한다.
func parseAlertFilter(rawQuery string) (filter metastore.AlertFilter, cursor *string, problems event.ValidationError) {
	filter.Limit = defaultPageSize
	bad := func(field, message string) {
		problems = append(problems, event.FieldError{Field: field, Message: message})
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		bad("", "query string is malformed")
		return filter, nil, problems
	}
	unknown := false
	for name, values := range query {
		value := values[0]
		switch name {
		case "status":
			filter.Status = value
			if !slices.Contains(alertStatuses, value) {
				bad(name, "must be open, investigating or closed")
			}
		case "severity":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 5 {
				bad(name, "must be between 1 and 5")
				break
			}
			filter.Severity = int16(n)
		case "rule_id":
			filter.RuleID = strings.ToLower(value)
			if !event.ValidID(filter.RuleID) {
				bad(name, "must be a UUID")
			}
		case "group":
			if filter.GroupKey, err = detection.ParseGroupKey(value); err != nil {
				bad(name, err.Error())
			}
		case "from", "to":
			at, err := time.Parse(time.RFC3339, value)
			if err != nil {
				bad(name, "must be an RFC 3339 time")
				break
			}
			at = at.Truncate(time.Microsecond) // 저장하는 정밀도
			if name == "from" {
				filter.From = &at
			} else {
				filter.To = &at
			}
		case "page_size":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > maxAlertPageSize {
				bad(name, fmt.Sprintf("must be between 1 and %d", maxAlertPageSize))
				break
			}
			filter.Limit = n
		case "cursor":
			cursor = &value
		default:
			unknown = true // 이름은 입력값이라 응답에 넣지 않는다.
			continue
		}
		if len(values) > 1 {
			bad(name, "must be given once")
		}
	}
	if unknown {
		bad("", "allowed parameters are status, severity, rule_id, group, from, to, page_size and cursor")
	}
	if filter.From != nil && filter.To != nil && !filter.From.Before(*filter.To) {
		bad("to", "must be after from")
	}
	slices.SortStableFunc(problems, func(a, b event.FieldError) int { return strings.Compare(a.Field, b.Field) })
	return filter, cursor, problems
}

func (h *alerter) detail(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id, ok := pathID(w, r, "Alert")
	if !ok {
		return
	}
	// 검색과 함께 쓰는 자리는 PostgreSQL이 응답한 뒤에 얻는다. 자리를 얻고 기다리면 검색이 막힌다.
	storeCtx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	alert, err := h.store.GetAlert(storeCtx, id)
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	notes, err := h.store.ListAlertNotes(storeCtx, id)
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	var groups []metastore.AlertGroup
	if alert.GroupCount > 0 {
		if groups, err = h.store.ListAlertGroups(storeCtx, id, alert.GroupCount); err != nil {
			h.writeAlertError(w, r, err)
			return
		}
	}
	for i := range notes {
		notes[i].CreatedAt = notes[i].CreatedAt.UTC()
	}
	resp := alertDetailResponse{alertResponse: newAlertResponse(alert), Groups: newGroupsResponse(groups), Notes: append([]metastore.AlertNote{}, notes...)}
	_ = http.NewResponseController(w).SetWriteDeadline(start.Add(responseLimit))
	if h.search.tryReserve() {
		defer func() { <-h.search.responding }()
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(requestTimeout))
		defer cancel()
		resp.Evidence, err = h.readEvidence(ctx, alert)
	} else {
		err = errBusy
	}
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	if err != nil {
		if !errors.Is(err, errBusy) { // 검색의 429처럼 장애로 남기지 않는다.
			// eventstore의 오류에는 SQL, 주소, 이벤트의 값이 없다.
			h.logger.Error("alert evidence failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
		}
		resp.Evidence = evidence{Error: newEvidenceError(err)}
	}
	respondFresh(w, http.StatusOK, resp)
}

var errEvidenceEncoding = errors.New("evidence encoding failed")

// readEvidence는 Alert의 근거 이벤트를 읽는다. 반환한 이벤트는 인코딩할 수 있고 maxItemsBytes를 넘지 않는다.
func (h *alerter) readEvidence(ctx context.Context, alert metastore.Alert) (evidence, error) {
	res := evidence{Events: []event.Event{}, MissingEventIDs: []string{}}
	ids := alert.EvidenceEventIDs
	if len(ids) == 0 {
		return res, nil
	}
	// 근거는 마지막으로 갱신한 평가의 구간 [기준 시각 - window, 기준 시각)에 있다. last_seen은 그때까지의 평가에서 본 가장 늦은
	// 시각이라, 근거보다 이르지 않고 기준 시각보다는 이르다. 그래서 더 이른 이벤트로 갱신됐어도 모든 근거가
	// last_seen 전의 window 하나 안에 있다. first_seen은 갱신되지 않아 쓸 수 없다.
	scope := search.Scope{TenantID: event.DefaultTenant, From: alert.LastSeen.Add(-evidenceSpan), To: alert.LastSeen.Add(time.Millisecond)}
	events, err := readSlot(ctx, h.search, func(ctx context.Context) ([]event.Event, error) {
		return h.search.store.Events(ctx, ids, scope)
	})
	if err != nil {
		return evidence{}, err
	}
	// 저장된 JSON이 잘못돼 응답 전체가 실패하면 Alert도 볼 수 없으므로 미리 확인한다. 원래 오류에는 이벤트의 값이 들어갈 수 있다.
	size, err := encodedSize(events)
	if err != nil {
		return evidence{}, errEvidenceEncoding
	}
	if size > maxItemsBytes {
		return evidence{}, eventstore.ErrResultTooLarge
	}
	res.Events = append(res.Events, events...)
	seen := make(map[string]bool, len(ids))
	for _, ev := range events {
		seen[ev.ID] = true
	}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			res.MissingEventIDs = append(res.MissingEventIDs, id)
		}
	}
	return res, nil
}

func newEvidenceError(err error) *partError {
	switch {
	case errors.Is(err, errBusy):
		return &partError{"too_many_requests", "처리 중인 검색이 많아 근거 이벤트를 읽지 않았습니다. 잠시 뒤 다시 시도하세요."}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout), errors.Is(err, eventstore.ErrPoolTimeout):
		return &partError{"evidence_timeout", "제한 시간 안에 근거 이벤트를 읽지 못했습니다. 잠시 뒤 다시 시도하세요."}
	case errors.Is(err, eventstore.ErrMemoryLimit):
		return &partError{"evidence_memory_limit", "근거 이벤트를 읽는 데 쓸 수 있는 메모리를 넘었습니다. 이벤트를 하나씩 조회하세요."}
	case errors.Is(err, eventstore.ErrResultTooLarge):
		return &partError{"evidence_too_large", "근거 이벤트가 너무 커서 함께 보낼 수 없습니다. 이벤트를 하나씩 조회하세요."}
	}
	return &partError{"evidence_failed", "근거 이벤트를 읽지 못했습니다. 계속되면 API 로그를 확인하세요."}
}

func (h *alerter) setStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "Alert")
	if !ok {
		return
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req struct {
		Status     string          `json:"status"`
		GroupCount json.RawMessage `json:"group_count"` // 묶음 Alert에서만 받는다. null도 보낸 것으로 본다.
	}
	var wrongType *json.UnmarshalTypeError
	err := decodeStrict(body, &req)
	badStatus := errors.As(err, &wrongType) && wrongType.Field == "status"
	if err != nil && !badStatus {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "요청은 status와 group_count만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	// status가 되풀이되면 타입 오류가 있어도 다른 값이 채워질 수 있다.
	if badStatus || !slices.Contains(alertStatuses, req.Status) {
		writeError(w, r, http.StatusBadRequest, "invalid_status", "상태가 올바르지 않습니다.", map[string]any{
			"errors": event.ValidationError{{Field: "status", Message: "must be open, investigating or closed"}}})
		return
	}
	badCount := func(errs event.ValidationError) {
		writeError(w, r, http.StatusBadRequest, "invalid_group_count", "그룹 수가 올바르지 않습니다. Alert를 다시 읽으세요.", map[string]any{"errors": errs})
	}
	groupCount, err := int64(0), error(nil)
	if req.GroupCount != nil {
		if groupCount, err = strconv.ParseInt(string(req.GroupCount), 10, 32); err != nil || groupCount < 1 {
			badCount(event.ValidationError{{Field: "group_count", Message: "must be a positive integer"}})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	var alert metastore.Alert
	if req.GroupCount == nil {
		alert, err = h.store.SetAlertStatus(ctx, currentUser(r), id, req.Status)
	} else {
		alert, err = h.store.SetGroupedAlertStatus(ctx, currentUser(r), id, req.Status, int32(groupCount))
	}
	if invalid := (event.ValidationError)(nil); errors.As(err, &invalid) {
		badCount(invalid)
		return
	}
	if changed := (*metastore.GroupsChangedError)(nil); errors.As(err, &changed) {
		writeError(w, r, http.StatusConflict, "groups_changed", "본 뒤에 그룹이 더해져 닫지 않았습니다. 더해진 그룹을 확인한 뒤 다시 닫으세요.",
			map[string]any{"alert": newAlertResponse(changed.Alert), "groups": newGroupsResponse(changed.Groups)})
		return
	}
	if errors.Is(err, metastore.ErrNotGrouped) {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "이 Alert의 요청은 status만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	respondFresh(w, http.StatusOK, newAlertResponse(alert))
}

func (h *alerter) setAssignee(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "Alert")
	if !ok {
		return
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req struct {
		Assignee *string `json:"assignee"`
	}
	// 빈 문자열은 담당자를 비운다. 빠뜨린 것을 비우라는 뜻으로 읽지 않는다.
	if decodeStrict(body, &req) != nil || req.Assignee == nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "요청은 문자열 assignee만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	alert, err := h.store.SetAlertAssignee(ctx, currentUser(r), id, strings.TrimSpace(*req.Assignee))
	if invalid := (event.ValidationError)(nil); errors.As(err, &invalid) {
		writeError(w, r, http.StatusBadRequest, "invalid_assignee", "담당자가 올바르지 않습니다.", map[string]any{"errors": invalid})
		return
	}
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	respondFresh(w, http.StatusOK, newAlertResponse(alert))
}

func (h *alerter) addNote(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "Alert")
	if !ok {
		return
	}
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if decodeStrict(body, &req) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "요청은 문자열 body만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	note, err := h.store.AddAlertNote(ctx, currentUser(r), id, req.Body)
	if invalid := (event.ValidationError)(nil); errors.As(err, &invalid) {
		writeError(w, r, http.StatusBadRequest, "invalid_note", "메모가 올바르지 않습니다.", map[string]any{"errors": invalid})
		return
	}
	if err != nil {
		h.writeAlertError(w, r, err)
		return
	}
	note.CreatedAt = note.CreatedAt.UTC()
	respondFresh(w, http.StatusCreated, note)
}

func (h *alerter) writeAlertError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	switch {
	case errors.Is(err, metastore.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "alert_not_found", "Alert를 찾지 못했습니다.", nil)
		return
	case errors.Is(err, metastore.ErrTransition):
		writeError(w, r, http.StatusConflict, "invalid_transition", "지금 상태에서 바꿀 수 없는 상태입니다. Alert를 다시 읽어 상태를 확인하세요.", nil)
		return
	case errors.Is(err, metastore.ErrNoteLimit):
		writeError(w, r, http.StatusConflict, "alert_note_limit", "이 Alert에 남길 수 있는 메모의 수를 넘었습니다.",
			map[string]any{"max": metastore.MaxAlertNotes})
		return
	}
	// metastore의 오류에는 입력값, SQL, 주소가 없다.
	h.logger.Error("alert request failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
	writeError(w, r, http.StatusServiceUnavailable, "alert_store_failed",
		"Alert 저장소가 요청을 처리하지 못했습니다. 바꾸는 요청이었다면 반영됐는지 확인한 뒤 다시 시도하세요.", nil)
}

// alertCursorData의 시각은 PostgreSQL의 정밀도인 마이크로초다. 검색의 커서와는 길이가 다르다.
type alertCursorData struct {
	Version byte
	Key     [8]byte
	Micro   int64
	ID      [16]byte
}

// alertCursorKey는 커서를 받은 목록과 쓰는 목록의 조건이 같은지 확인하는 값이다.
func alertCursorKey(f metastore.AlertFilter) [8]byte {
	micro := func(at *time.Time) string {
		if at == nil {
			return "-"
		}
		return strconv.FormatInt(at.UnixMicro(), 10)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %d %s %s %s%s", f.Status, f.Severity, f.RuleID, micro(f.From), micro(f.To), f.GroupKey))
	return [8]byte(sum[:8])
}

func encodeAlertCursor(last metastore.Alert, key [8]byte) string {
	return packCursor(alertCursorData{cursorVersion, key, last.CreatedAt.UnixMicro(), packID(last.ID)})
}

func decodeAlertCursor(s string, key [8]byte) (metastore.AlertCursor, bool) {
	var c alertCursorData
	if !unpackCursor(s, &c) || c.Version != cursorVersion || c.Key != key {
		return metastore.AlertCursor{}, false
	}
	at := time.UnixMicro(c.Micro).UTC()
	if at.Year() < 1 || at.Year() > 9999 { // PostgreSQL이 받지 않는 시각이면 저장소 오류가 된다.
		return metastore.AlertCursor{}, false
	}
	return metastore.AlertCursor{CreatedAt: at, ID: unpackID(c.ID)}, true
}
