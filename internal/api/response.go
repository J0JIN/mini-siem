package api

import (
	"encoding/json"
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

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// writeError는 details가 nil이면 빈 객체로 응답한다.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details any) {
	if details == nil {
		details = struct{}{}
	}
	writeJSON(w, status, errorBody{code, message, details, httpserver.RequestIDFromContext(r.Context())})
}
