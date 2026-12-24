package api

import (
	"encoding/json"
	"io"
	"net/http"

	"minisiem/internal/platform/httpserver"
)

// errorBody는 모든 API 오류의 공통 형식이다. 입력값, DB 오류 원문, 주소를 넣지 않는다.
type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Details   any    `json:"details"`
	RequestID string `json:"request_id"`
}

// writeJSON은 인코딩에 실패하면 아무것도 쓰지 않고 오류를 반환한다. 저장된 JSON을 그대로 담는 응답에서만 실패할 수 있다.
func writeJSON(w http.ResponseWriter, status int, body any) error {
	out := &jsonWriter{ResponseWriter: w, status: status}
	if err := newEncoder(out).Encode(body); err != nil && !out.started {
		return err
	}
	return nil
}

// newEncoder는 HTML 이스케이프를 끈다. 응답을 HTML에 직접 넣지 않으며, 켜면 <, >, & 하나가 6바이트가 된다.
func newEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc
}

// jsonWriter는 처음 쓸 때 상태 코드를 보낸다. Encoder는 인코딩을 모두 마친 뒤에 쓴다.
type jsonWriter struct {
	http.ResponseWriter
	status  int
	started bool
}

func (w *jsonWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.started = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(w.status)
	}
	return w.ResponseWriter.Write(data)
}

// writeError는 details가 nil이면 빈 객체로 응답한다.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details any) {
	if details == nil {
		details = struct{}{}
	}
	if rw, ok := w.(*resultWriter); ok {
		rw.result = code
	}
	writeJSON(w, status, errorBody{code, message, details, httpserver.RequestIDFromContext(r.Context())})
}
