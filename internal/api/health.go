package api

import (
	"encoding/json"
	"net/http"
)

// healthHandler는 API 프로세스가 실행 중인지 확인한다.
func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// JSON 상태를 응답한다.
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}
