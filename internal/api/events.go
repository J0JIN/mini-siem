package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"slices"
	"time"

	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/platform/httpserver"
)

const (
	// 요청 하나의 전체 시간이다. HTTP 쓰기 제한의 기본값 10초 안에 오류 응답까지 보내야 한다.
	// 본문을 읽는 데 HTTP 읽기 제한의 기본값 5초를 다 써도 저장에 4초가 남는다.
	ingestTimeout = 9 * time.Second
	// 드라이버는 handshake 중에 기한을 무시한다. 기한이 지나면 이만큼만 더 기다리고 응답한다.
	storeGrace    = 500 * time.Millisecond
	responseLimit = ingestTimeout + time.Second

	// ClickHouse가 insert 하나에 최대 1GiB를 쓰므로 약 4.8GiB인 서버에서 4개까지만 함께 저장한다.
	maxStoring = 4
	// 짧은 요청이 몰렸을 때 바로 거절하지 않으려고 잠깐만 기다린다.
	storingWait = time.Second

	maxIdempotencyKeyBytes = 255
	// 거부된 이벤트가 많아도 응답이 커지지 않게 앞쪽의 오류만 알린다.
	maxReportedRejections = 100

	// 클라이언트가 응답 전에 끊었다. 받을 상대가 없어 로그에서만 쓰인다.
	statusClientClosed = 499
)

// EventStore는 수집 API가 쓰는 이벤트 저장소다. 계약은 eventstore.Store를 따른다.
type EventStore interface {
	WithoutDuplicates(ctx context.Context, events []event.Event) ([]event.Event, error)
	Insert(ctx context.Context, events []event.Event) (stored int, err error)
}

// ingestRoute는 수집 엔드포인트마다 다른 부분이다.
// maxReading*maxBody가 저장 순서를 기다리는 요청까지 포함해 본문이 차지하는 메모리의 한도다.
type ingestRoute struct {
	bulk         bool
	contentTypes []string
	maxBody      int64
	maxReading   int
}

var (
	singleRoute = ingestRoute{false, []string{"application/json"}, event.MaxEventBytes, 32}
	bulkRoute   = ingestRoute{true, []string{"application/json", "application/x-ndjson"}, 16 << 20, 8}
)

type ingester struct {
	logger  *slog.Logger
	store   EventStore
	storing chan struct{} // 모든 엔드포인트가 함께 쓴다.
}

func newIngester(logger *slog.Logger, store EventStore) *ingester {
	return &ingester{logger: logger, store: store, storing: make(chan struct{}, maxStoring)}
}

type singleResponse struct {
	ID        string `json:"id"`
	Duplicate bool   `json:"duplicate"`
}

// bulkResponse에서 accepted와 rejected의 합은 요청의 이벤트 수다. duplicates는 accepted 가운데 이미 저장돼 있던 수다.
type bulkResponse struct {
	Accepted   int               `json:"accepted"`
	Rejected   int               `json:"rejected"`
	Duplicates int               `json:"duplicates"`
	Errors     []event.Rejection `json:"errors"`
}

// storeFailure는 저장 실패의 details다. Stored는 확인된 건수라 실제로는 더 저장됐을 수 있다.
type storeFailure struct {
	Stored     int    `json:"stored"`
	Duplicates int    `json:"duplicates"`
	Rejected   int    `json:"rejected"`
	Retry      string `json:"retry"` // yes, no, unknown
}

// handler는 본문을 읽는 자리와 저장하는 자리를 따로 센다. 하나로 합치면 본문을 천천히 보내는 클라이언트가
// 저장을 막고, 저장만 세면 기다리는 요청의 본문이 메모리를 채운다.
func (g *ingester) handler(route ingestRoute) http.HandlerFunc {
	reading := make(chan struct{}, route.maxReading)
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		// 다른 사이트의 페이지는 이 Content-Type을 CORS 허용 없이 보낼 수 없다. 비어 있는 값도 거부해야 한다.
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !slices.Contains(route.contentTypes, mediaType) {
			writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "지원하지 않는 Content-Type입니다.",
				map[string]any{"supported": route.contentTypes})
			return
		}
		// 빈 키를 없는 것으로 보면 클라이언트는 중복이 막힌다고 잘못 믿는다.
		var key string
		if keys := r.Header.Values("Idempotency-Key"); len(keys) > 0 {
			if key = keys[0]; len(keys) > 1 || key == "" || len(key) > maxIdempotencyKeyBytes {
				writeError(w, r, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key는 1~255바이트 값 하나여야 합니다.", nil)
				return
			}
		}

		select {
		case reading <- struct{}{}:
			defer func() { <-reading }()
		default:
			writeBusy(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, route.maxBody))
		if err != nil {
			writeBodyError(w, r, err)
			return
		}
		// 쓰기 제한의 설정값이 더 짧아도 저장 결과를 보낼 수 있게 맞춘다.
		_ = http.NewResponseController(w).SetWriteDeadline(start.Add(responseLimit))

		// 클라이언트가 끊으면 저장을 취소한다. 계속하면 그사이 온 재시도가 중복으로 저장되기 쉽다.
		// 취소해도 DB가 이미 받은 이벤트는 저장될 수 있다.
		ctx, cancel := context.WithDeadline(r.Context(), start.Add(ingestTimeout))
		defer cancel()
		select {
		case g.storing <- struct{}{}:
		case <-time.After(storingWait):
			writeBusy(w, r)
			return
		case <-ctx.Done():
			g.writeStoreError(w, r, storeFailure{}, ctx.Err())
			return
		}
		saving := false
		defer func() {
			if !saving {
				<-g.storing
			}
		}()

		// 파싱하면 메모리를 본문의 몇 배로 쓰므로 저장할 자리를 얻은 뒤에 한다.
		var events []event.Event
		var rejected []event.Rejection
		if route.bulk {
			events, rejected, err = event.ParseBulk(body, start, key)
		} else {
			events = make([]event.Event, 1)
			events[0], err = event.ParseKeyed(body, start, key, 0)
		}
		if err != nil {
			writeParseError(w, r, err)
			return
		}
		if len(rejected) > 0 {
			g.logger.Warn("events rejected",
				"request_id", httpserver.RequestIDFromContext(r.Context()),
				"rejected", len(rejected),
				"accepted", len(events),
			)
		}
		reported := rejected[:min(len(rejected), maxReportedRejections)]
		if len(events) == 0 {
			writeError(w, r, http.StatusBadRequest, "all_events_rejected", "저장할 수 있는 이벤트가 없습니다.",
				bulkResponse{Rejected: len(rejected), Errors: reported})
			return
		}

		saving = true
		stored, duplicates, err := g.save(ctx, events)
		if err != nil {
			g.writeStoreError(w, r, storeFailure{Stored: stored, Duplicates: duplicates, Rejected: len(rejected)}, err)
			return
		}
		if !route.bulk {
			writeJSON(w, http.StatusOK, singleResponse{events[0].ID, duplicates == 1})
			return
		}
		writeJSON(w, http.StatusOK, bulkResponse{len(events), len(rejected), duplicates, append([]event.Rejection{}, reported...)})
	}
}

// save는 중복을 빼고 저장한다. 저장하는 자리는 저장소 호출이 실제로 끝나야 비운다.
// 저장소가 기한을 무시하면 결과를 기다리지 않고 저장이 확인된 건수를 0으로 반환한다.
func (g *ingester) save(ctx context.Context, events []event.Event) (stored, duplicates int, err error) {
	type result struct {
		stored, duplicates int
		err                error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-g.storing }()
		var res result
		// net/http는 이 고루틴의 panic을 막아 주지 않아 프로세스 전체가 끝난다. panic 값에는 입력이 들어갈 수 있어 버린다.
		defer func() {
			if recover() != nil {
				res.err = errors.New("panic")
			}
			done <- res
		}()
		fresh, err := g.store.WithoutDuplicates(ctx, events)
		if res.err = err; err == nil {
			res.duplicates = len(events) - len(fresh)
			res.stored, res.err = g.store.Insert(ctx, fresh)
		}
	}()

	select {
	case res := <-done:
		return res.stored, res.duplicates, res.err
	case <-ctx.Done():
	}
	select {
	case res := <-done:
		return res.stored, res.duplicates, res.err
	case <-time.After(storeGrace):
		return 0, 0, ctx.Err()
	}
}

func writeBusy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "1")
	writeError(w, r, http.StatusTooManyRequests, "too_many_requests", "처리 중인 수집 요청이 많습니다. 잠시 뒤 다시 보내세요.", nil)
}

func writeBodyError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeError(w, r, http.StatusRequestEntityTooLarge, "body_too_large", "요청 본문이 너무 큽니다.",
			map[string]any{"max_bytes": tooLarge.Limit})
	case errors.Is(err, os.ErrDeadlineExceeded):
		writeError(w, r, http.StatusRequestTimeout, "body_timeout", "제한 시간 안에 요청 본문을 받지 못했습니다.", nil)
	default:
		writeError(w, r, http.StatusBadRequest, "incomplete_body", "요청 본문을 끝까지 받지 못했습니다.", nil)
	}
}

func writeParseError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid event.ValidationError
	switch {
	case errors.As(err, &invalid):
		writeError(w, r, http.StatusBadRequest, "invalid_event", "이벤트가 올바르지 않습니다.", map[string]any{"errors": invalid})
	case errors.Is(err, event.ErrTooManyEvents):
		writeError(w, r, http.StatusRequestEntityTooLarge, "too_many_events", "요청의 이벤트가 너무 많습니다.",
			map[string]any{"max_events": event.MaxBulkEvents})
	case errors.Is(err, event.ErrEmptyBulk):
		writeError(w, r, http.StatusBadRequest, "empty_request", "요청에 이벤트가 없습니다.", nil)
	default:
		writeError(w, r, http.StatusBadRequest, "malformed_request", "올바른 JSON 배열이 아닙니다.", nil)
	}
}

func (g *ingester) writeStoreError(w http.ResponseWriter, r *http.Request, details storeFailure, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	// eventstore의 오류에는 입력값과 주소가 없다.
	g.logger.Error("event store failed",
		"request_id", httpserver.RequestIDFromContext(r.Context()),
		"cause", err.Error(),
		"stored", details.Stored,
	)
	status, code, message := http.StatusServiceUnavailable, "storage_failed", "이벤트를 저장하지 못했습니다. 다시 보내도 실패할 수 있습니다."
	details.Retry = "unknown"
	switch {
	case errors.Is(err, eventstore.ErrRejected):
		status, code, message = http.StatusUnprocessableEntity, "storage_rejected", "저장소가 이벤트의 값을 받아들이지 않았습니다."
		details.Retry = "no"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, eventstore.ErrTimeout), errors.Is(err, eventstore.ErrPoolTimeout):
		code, message = "storage_timeout", "저장소가 제때 응답하지 않았습니다."
		details.Retry = "yes"
	}
	if details.Retry != "no" {
		w.Header().Set("Retry-After", "5")
	}
	writeError(w, r, status, code, message, details)
}
