package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"minisiem/internal/event"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
	"minisiem/internal/search"
)

// SavedSearchStore는 저장된 검색 API가 쓰는 저장소다. 계약은 metastore.Store를 따른다.
type SavedSearchStore interface {
	ListSavedSearches(ctx context.Context) ([]metastore.SavedSearch, error)
	CreateSavedSearch(ctx context.Context, spec metastore.SearchSpec) (metastore.SavedSearch, error)
	DeleteSavedSearch(ctx context.Context, id string) error
}

type saver struct {
	logger *slog.Logger
	store  SavedSearchStore
}

type savedSearchRequest struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	Range string `json:"range"`
	From  string `json:"from"`
	To    string `json:"to"`
}

type savedSearchResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Query     string     `json:"query"`
	Range     string     `json:"range"`
	From      *time.Time `json:"from,omitempty"` // from과 to는 range가 custom일 때만 있다.
	To        *time.Time `json:"to,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

func newSavedSearchResponse(s metastore.SavedSearch) savedSearchResponse {
	resp := savedSearchResponse{ID: s.ID, Name: s.Name, Query: s.Query, Range: s.Range, CreatedAt: s.CreatedAt.UTC()}
	if s.From != nil && s.To != nil {
		from, to := s.From.UTC(), s.To.UTC()
		resp.From, resp.To = &from, &to
	}
	return resp
}

func (h *saver) collection(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		h.create(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	searches, err := h.store.ListSavedSearches(ctx)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	// 검색식은 다시 검증하지 않는다. 문법이 바뀌어 틀린 식이 됐어도 목록에는 보이고, 실행하면 검색 API가 알린다.
	items := make([]savedSearchResponse, len(searches))
	for i, s := range searches {
		items[i] = newSavedSearchResponse(s)
	}
	respondFresh(w, http.StatusOK, map[string]any{"items": items})
}

func (h *saver) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req savedSearchRequest
	if decodeStrict(body, &req) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"요청은 name, query, range, from, to만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	// 앞뒤 공백만 다른 이름은 화면에서 구별되지 않는다.
	spec := metastore.SearchSpec{Name: strings.TrimSpace(req.Name), Query: req.Query, Range: req.Range}
	if req.Range == metastore.RangeCustom {
		scope, ok := parseScope(w, r, req.From, req.To)
		if !ok {
			return
		}
		// 검색할 수 없는 연도도 거부한다. JSON에 쓸 수 없는 연도가 하나라도 저장되면 목록 전체를 응답하지 못한다.
		if _, err := search.CompileFilter(nil, scope); err != nil {
			writeRangeError(w, r)
			return
		}
		spec.From, spec.To = &scope.From, &scope.To
	} else if req.From != "" || req.To != "" {
		writeInvalidSavedSearch(w, r, event.ValidationError{{Field: "range", Message: "must be custom when from or to is given"}})
		return
	}
	if _, err := search.Parse(req.Query); err != nil {
		writeQueryError(w, r, err)
		return
	}
	if err := spec.Validate(); err != nil {
		writeInvalidSavedSearch(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	saved, err := h.store.CreateSavedSearch(ctx, spec)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	respondFresh(w, http.StatusCreated, newSavedSearchResponse(saved))
}

func (h *saver) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "저장된 검색")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	if err := h.store.DeleteSavedSearch(ctx, id); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// problems는 입력값이 없는 event.ValidationError다.
func writeInvalidSavedSearch(w http.ResponseWriter, r *http.Request, problems error) {
	writeError(w, r, http.StatusBadRequest, "invalid_saved_search", "저장할 검색이 올바르지 않습니다.", map[string]any{"errors": problems})
}

func (h *saver) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	switch {
	case errors.Is(err, metastore.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "saved_search_not_found", "저장된 검색을 찾지 못했습니다.", nil)
	case errors.Is(err, metastore.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "saved_search_exists", "같은 이름의 저장된 검색이 있습니다. 다른 이름을 쓰거나 있는 것을 먼저 지우세요.", nil)
	case errors.Is(err, metastore.ErrSearchLimit):
		writeError(w, r, http.StatusConflict, "saved_search_limit", "저장할 수 있는 검색의 수를 넘었습니다. 쓰지 않는 것을 지우고 다시 저장하세요.",
			map[string]any{"max": metastore.MaxSavedSearches})
	default:
		// metastore의 오류에는 입력값, SQL, 주소가 없다.
		h.logger.Error("saved search request failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
		writeError(w, r, http.StatusServiceUnavailable, "saved_search_store_failed",
			"저장된 검색을 처리하지 못했습니다. 바꾸는 요청이었다면 반영됐는지 확인한 뒤 다시 시도하세요.", nil)
	}
}
