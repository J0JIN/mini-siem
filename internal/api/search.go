package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/platform/httpserver"
	"minisiem/internal/search"
)

const (
	// 연결 풀은 10개다. 저장 4개와 health 1개가 쓸 자리를 남긴다. 메모리는 eventstore의 maxSearchMemory가 이 값을 전제한다.
	maxSearching = 3
	// 응답을 다 쓸 때까지 쥐는 자리다. 결과 32MiB와 인코딩한 본문 약 40MiB를 함께 들 수 있어 모두 약 430MiB이고,
	// 인코딩 중의 임시 사본까지 잰 최대치는 약 740MiB다.
	// maxSearching보다 커서 천천히 읽는 클라이언트가 있어도 다른 검색을 실행할 수 있다.
	maxResponding = 6
	// 제어 문자 하나는 JSON에서 6바이트가 된다. 이벤트의 크기만 제한하면 본문이 결과의 여섯 배까지 늘 수 있다.
	maxItemsBytes = 40 << 20

	maxJSONBody     = 64 << 10 // 검색과 규칙 요청
	defaultPageSize = 100
)

// EventSearcher는 검색 API가 쓰는 이벤트 저장소다. 계약은 eventstore.Store를 따른다.
type EventSearcher interface {
	Search(ctx context.Context, q search.Query, scope search.Scope, page search.Page) (eventstore.SearchResult, error)
	Event(ctx context.Context, id string, scope search.Scope) (event.Event, error)
	Events(ctx context.Context, ids []string, scope search.Scope) ([]event.Event, error)
	Dashboard(ctx context.Context, scope search.Scope, now time.Time) (eventstore.Dashboard, error)
	detection.EventStore // 규칙 평가도 검색과 같은 자리를 쓴다.
}

type searcher struct {
	logger     *slog.Logger
	metrics    *metrics
	store      EventSearcher
	searching  chan struct{}
	responding chan struct{}
}

func newSearcher(logger *slog.Logger, m *metrics, store EventSearcher) *searcher {
	return &searcher{logger: logger, metrics: m, store: store, searching: make(chan struct{}, maxSearching),
		responding: make(chan struct{}, maxResponding)}
}

type searchRequest struct {
	Query    string `json:"query"`
	From     string `json:"from"`
	To       string `json:"to"`
	PageSize *int   `json:"page_size"`
	Cursor   string `json:"cursor"`
}

// searchResponse의 Items는 이벤트, stats by의 그룹, by가 없는 stats의 수 하나 중 하나다.
type searchResponse struct {
	Items      any                  `json:"items"`
	Total      uint64               `json:"total"`
	TookMS     int64                `json:"took_ms"`
	NextCursor *string              `json:"next_cursor"`
	Histogram  eventstore.Histogram `json:"histogram"`
	Facets     eventstore.Facets    `json:"facets"`
}

// distinctGroup은 stats dc()의 그룹이다. Group과 이름만 다르다.
type distinctGroup struct {
	Key   any    `json:"key"`
	Count uint64 `json:"dc"`
}

func (s *searcher) search(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req searchRequest
	if decodeStrict(body, &req) != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"요청은 query, from, to, page_size, cursor만 있는 JSON 객체여야 합니다.", nil)
		return
	}
	scope, ok := parseScope(w, r, req.From, req.To)
	if !ok {
		return
	}
	page := search.Page{Size: defaultPageSize}
	if req.PageSize != nil {
		page.Size = *req.PageSize
	}
	if page.Size < 1 || page.Size > search.MaxLimit {
		writeError(w, r, http.StatusBadRequest, "invalid_page_size", "page_size가 범위를 벗어났습니다.",
			map[string]any{"min": 1, "max": search.MaxLimit})
		return
	}
	q, err := search.Parse(req.Query)
	if err != nil {
		writeQueryError(w, r, err)
		return
	}
	key := cursorKey(scope, req.Query)
	if req.Cursor != "" {
		after, ok := decodeCursor(req.Cursor, key)
		if !ok || !q.Paged() || after.Time.Before(scope.From) || !after.Time.Before(scope.To) {
			writeError(w, r, http.StatusBadRequest, "invalid_cursor", "커서가 올바르지 않거나 다른 검색에서 받은 것입니다.", nil)
			return
		}
		page.After = &after
	}

	if !s.reserve(w, r) {
		return
	}
	defer func() { <-s.responding }()
	began := time.Now()
	res, err := runSearch(s, w, r, start, func(ctx context.Context) (eventstore.SearchResult, error) {
		return s.store.Search(ctx, q, scope, page)
	})
	if !errors.Is(err, errBusy) && !errors.Is(err, search.ErrTimeRange) { // 둘 다 쿼리를 실행하지 않았다.
		s.metrics.observeSearch(time.Since(began))
	}
	if err != nil {
		s.writeSearchError(w, r, err)
		return
	}
	// 인코딩할 수 없는 값이 있으면 respond도 실패해 오류로 응답한다.
	eventBytes, _ := encodedSize(res.Events)
	groupBytes, _ := encodedSize(res.Groups)
	if eventBytes+groupBytes > maxItemsBytes {
		s.writeSearchError(w, r, eventstore.ErrResultTooLarge)
		return
	}
	resp := searchResponse{Total: res.Total, Histogram: res.Histogram, Facets: res.Facets}
	switch {
	case q.Stats == nil:
		resp.Items = append([]event.Event{}, res.Events...)
	case q.Stats.By == nil && q.Stats.Distinct != nil:
		resp.Items = []map[string]uint64{{"dc": res.Distinct}}
	case q.Stats.By == nil:
		resp.Items = []map[string]uint64{{"count": res.Total}}
	case q.Stats.Distinct != nil:
		groups := make([]distinctGroup, len(res.Groups))
		for i, g := range res.Groups {
			groups[i] = distinctGroup(g)
		}
		resp.Items = groups
	default:
		resp.Items = append([]eventstore.Group{}, res.Groups...)
	}
	if res.Next != nil {
		cursor := encodeCursor(*res.Next, key)
		resp.NextCursor = &cursor
	}
	resp.TookMS = time.Since(start).Milliseconds()
	s.respond(w, r, resp)
}

// parseScope는 요청의 기간을 읽는다. 실패하면 오류로 응답하고 false를 반환한다.
func parseScope(w http.ResponseWriter, r *http.Request, from, to string) (search.Scope, bool) {
	scope := search.Scope{TenantID: event.DefaultTenant}
	for _, bound := range []struct {
		name, value string
		target      *time.Time
	}{{"from", from, &scope.From}, {"to", to, &scope.To}} {
		at, err := time.Parse(time.RFC3339, bound.value)
		if err != nil {
			writeTimeError(w, r, bound.name)
			return scope, false
		}
		*bound.target = at.Truncate(time.Millisecond) // 저장하는 정밀도
	}
	if !scope.From.Before(scope.To) || scope.To.Sub(scope.From) > event.Retention {
		writeRangeError(w, r)
		return scope, false
	}
	return scope, true
}

// readJSONBody는 JSON 요청의 본문을 읽는다. 실패하면 오류로 응답하고 false를 반환한다.
func readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "지원하지 않는 Content-Type입니다.",
			map[string]any{"supported": []string{"application/json"}})
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBody))
	if err != nil {
		writeBodyError(w, r, err)
		return nil, false
	}
	return body, true
}

// detail은 이벤트 하나를 읽는다. timestamp를 넘기면 그 밀리초만 읽고, 없으면 보관 중인 기간 전체에서 찾는다.
func (s *searcher) detail(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := strings.ToLower(r.PathValue("id"))
	if !event.ValidID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "이벤트 id는 UUID여야 합니다.", nil)
		return
	}
	scope := search.Scope{TenantID: event.DefaultTenant, From: start.Add(-event.Retention), To: start.Add(event.MaxFutureSkew)}
	if query := r.URL.Query(); query.Has("timestamp") {
		at, err := time.Parse(time.RFC3339, query.Get("timestamp"))
		if err != nil {
			writeTimeError(w, r, "timestamp")
			return
		}
		scope.From = at.Truncate(time.Millisecond)
		scope.To = scope.From.Add(time.Millisecond)
	}
	if !s.reserve(w, r) {
		return
	}
	defer func() { <-s.responding }()
	ev, err := runSearch(s, w, r, start, func(ctx context.Context) (event.Event, error) {
		return s.store.Event(ctx, id, scope)
	})
	if err != nil {
		s.writeSearchError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.respond(w, r, ev)
}

// tryReserve는 응답 하나를 메모리에 둘 자리를 얻는다. 얻으면 호출자가 응답을 다 쓴 뒤 responding에서 비운다.
func (s *searcher) tryReserve() bool {
	select {
	case s.responding <- struct{}{}:
		return true
	default:
		s.metrics.slotRejections.add(slotResponse, 1)
		return false
	}
}

// reserve는 자리가 없으면 429로 응답하는 tryReserve다.
func (s *searcher) reserve(w http.ResponseWriter, r *http.Request) bool {
	ok := s.tryReserve()
	if !ok {
		writeBusy(w, r)
	}
	return ok
}

// encodedSize는 items가 JSON에서 차지하는 크기다. 하나씩 인코딩하고 버려 메모리를 거의 쓰지 않는다.
func encodedSize[T any](items []T) (int, error) {
	var size byteCounter
	enc := newEncoder(&size)
	for i := range items {
		if err := enc.Encode(&items[i]); err != nil {
			return 0, err
		}
	}
	return int(size), nil
}

type byteCounter int

func (n *byteCounter) Write(data []byte) (int, error) {
	*n += byteCounter(len(data))
	return len(data), nil
}

func (s *searcher) respond(w http.ResponseWriter, r *http.Request, body any) {
	if writeJSON(w, http.StatusOK, body) != nil {
		// 인코딩 오류에는 이벤트의 값이 들어갈 수 있어 남기지 않는다.
		s.logger.Error("search response encoding failed", "request_id", httpserver.RequestIDFromContext(r.Context()))
		writeError(w, r, http.StatusInternalServerError, "internal_error", "응답을 만들지 못했습니다.", nil)
	}
}

// errBusy는 동시 실행 상한에 걸려 쿼리를 실행하지 않았다는 뜻이다.
var errBusy = errors.New("too_many_requests")

// slot은 DB에서 쿼리를 실행할 자리를 얻는다. 얻으면 호출자가 쿼리가 끝난 뒤 searching에서 비운다.
func (s *searcher) slot(ctx context.Context) error {
	select {
	case s.searching <- struct{}{}:
		return nil
	case <-time.After(slotWait):
		s.metrics.slotRejections.add(slotSearch, 1)
		return errBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

// acquire는 자리를 얻지 못하면 오류로 응답하는 slot이다.
func (s *searcher) acquire(ctx context.Context, w http.ResponseWriter, r *http.Request) bool {
	err := s.slot(ctx)
	if err != nil {
		s.writeSearchError(w, r, err)
	}
	return err == nil
}

// readSlot은 자리를 얻어 read를 실행한다. 자리는 read가 실제로 끝나야 비운다.
func readSlot[T any](ctx context.Context, s *searcher, read func(context.Context) (T, error)) (T, error) {
	if err := s.slot(ctx); err != nil {
		var zero T
		return zero, err
	}
	return await(ctx, s.logger, func() { <-s.searching }, func() (T, error) { return read(ctx) })
}

// runSearch는 요청의 제한 시간 안에서 readSlot을 실행한다.
func runSearch[T any](s *searcher, w http.ResponseWriter, r *http.Request, start time.Time, read func(context.Context) (T, error)) (T, error) {
	_ = http.NewResponseController(w).SetWriteDeadline(start.Add(responseLimit))
	ctx, cancel := context.WithDeadline(r.Context(), start.Add(requestTimeout))
	defer cancel()
	return readSlot(ctx, s, read)
}

func (s *searcher) writeSearchError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	switch {
	case errors.Is(err, errBusy):
		writeBusy(w, r)
		return
	case errors.Is(err, eventstore.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "event_not_found", "보관 중인 이벤트에서 찾지 못했습니다.", nil)
		return
	case errors.Is(err, search.ErrTimeRange):
		writeRangeError(w, r)
		return
	}
	// eventstore의 오류에는 검색어, SQL, 주소가 없다.
	s.logger.Error("event search failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
	status, code, message := http.StatusServiceUnavailable, "search_failed", "이벤트를 검색하지 못했습니다. 잠시 뒤 다시 시도하세요."
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout), errors.Is(err, eventstore.ErrPoolTimeout):
		code, message = "search_timeout", "제한 시간 안에 검색을 끝내지 못했습니다. 기간을 좁히거나 조건을 더하세요."
	case errors.Is(err, eventstore.ErrMemoryLimit):
		code, message = "search_memory_limit", "검색에 쓸 수 있는 메모리를 넘었습니다. 기간이나 page_size를 줄이세요."
	case errors.Is(err, eventstore.ErrResultTooLarge):
		status, code, message = http.StatusUnprocessableEntity, "result_too_large", "결과가 너무 큽니다. page_size나 limit을 줄이세요."
	}
	writeError(w, r, status, code, message, nil)
}

func writeTimeError(w http.ResponseWriter, r *http.Request, field string) {
	writeError(w, r, http.StatusBadRequest, "invalid_time", "시각은 RFC 3339 형식이어야 합니다.", map[string]any{"field": field})
}

func writeRangeError(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusBadRequest, "invalid_time_range", "기간의 시작은 끝보다 앞서야 하고, 최대 기간을 넘을 수 없습니다.",
		map[string]any{"max_days": int(event.Retention / (24 * time.Hour))})
}

func writeQueryError(w http.ResponseWriter, r *http.Request, err error) {
	var details any
	var syntax *search.SyntaxError
	if errors.As(err, &syntax) {
		details = map[string]any{"position": syntax.Position, "reason": syntax.Message}
	}
	writeError(w, r, http.StatusBadRequest, "invalid_query", "검색식이 올바르지 않습니다.", details)
}

// decodeStrict는 target에 없는 필드와 객체 뒤의 다른 내용을 거부한다.
// 오류에는 입력값이 들어갈 수 있다.
func decodeStrict(body []byte, target any) error {
	if !utf8.Valid(body) { // encoding/json은 오류 없이 U+FFFD로 바꿔 다른 검색어가 된다.
		return errors.New("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

const cursorVersion = 1

// cursorKey는 커서를 받은 검색과 쓰는 검색이 같은지 확인하는 값이다. 정렬은 검색식에 들어 있다.
func cursorKey(scope search.Scope, query string) [8]byte {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %d %d %s", scope.TenantID, scope.From.UnixMilli(), scope.To.UnixMilli(), query))
	return [8]byte(sum[:8])
}

type cursorData struct {
	Version byte
	Key     [8]byte
	Milli   int64
	ID      [16]byte
	Skip    uint32
}

// 커서는 서명하지 않는다. 고치면 같은 검색의 다른 위치를 읽을 뿐이며, 값은 바인드되고 tenant와 기간 조건은 그대로 붙는다.
func encodeCursor(p search.Position, key [8]byte) string {
	return packCursor(cursorData{cursorVersion, key, p.Time.UnixMilli(), packID(p.ID), p.Skip})
}

func decodeCursor(s string, key [8]byte) (search.Position, bool) {
	var c cursorData
	if !unpackCursor(s, &c) || c.Version != cursorVersion || c.Key != key || c.Skip == 0 {
		return search.Position{}, false
	}
	return search.Position{Time: time.UnixMilli(c.Milli).UTC(), ID: unpackID(c.ID), Skip: c.Skip}, true
}

// packCursor의 c는 크기가 고정된 구조체여야 한다.
func packCursor(c any) string {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, c)
	return base64.RawURLEncoding.EncodeToString(b.Bytes())
}

func unpackCursor(s string, c any) bool {
	data, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(data) != binary.Size(c) {
		return false
	}
	_, err = binary.Decode(data, binary.BigEndian, c)
	return err == nil
}

func packID(id string) (packed [16]byte) {
	_, _ = hex.Decode(packed[:], []byte(strings.ReplaceAll(id, "-", "")))
	return packed
}

func unpackID(id [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
