// Package bulk는 수집 API의 bulk 엔드포인트로 NDJSON을 보내고 응답을 해석한다.
package bulk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"minisiem/internal/event"
)

// TokenEnv는 수집 토큰을 넘기는 환경변수다. 인자로 받으면 프로세스 목록과 셸 기록에 남는다.
const TokenEnv = "MINISIEM_INGEST_TOKEN"

const (
	// DefaultRetryAfter는 응답을 받지 못했을 때 다시 보내기까지 기다리는 시간이다.
	// DB가 아직 저장 중일 수 있어 API가 503에 주는 값과 같게 둔다.
	DefaultRetryAfter = 5 * time.Second
	// 다른 서버가 Retry-After에 0이나 아주 큰 값을 줘도 쉬지 않고 보내거나 멈춰 있지 않게 한다.
	minRetryAfter, maxRetryAfter = 1, 3600 // 초
	// API는 본문을 5초 안에 받고 10초 안에 응답한다.
	requestTimeout = 20 * time.Second
)

// Counts는 bulk 응답과 저장 실패의 details에 있는 건수다.
type Counts struct {
	Accepted   int               `json:"accepted"`
	Stored     int               `json:"stored"`
	Rejected   int               `json:"rejected"`
	Duplicates int               `json:"duplicates"`
	Errors     []event.Rejection `json:"errors"`
}

// Reply는 API의 응답 하나다. 성공하면 Counts에, 실패하면 Details에 건수가 있다.
type Reply struct {
	Status     int           `json:"-"`
	RetryAfter time.Duration `json:"-"`
	Counts
	Code    string `json:"code"`
	Details Counts `json:"details"`
}

// Complete는 이벤트 n건의 결과가 모두 확인됐는지 본다.
func (r Reply) Complete(n int) bool {
	return r.Status == http.StatusOK && r.Accepted+r.Rejected == n
}

// AllRejected는 API가 이벤트 n건을 모두 거부했는지 본다. 다시 보내도 결과가 같다.
func (r Reply) AllRejected(n int) bool {
	return r.Code == "all_events_rejected" && r.Details.Rejected == n
}

// Retryable은 같은 요청을 다시 보내면 성공할 수 있는 상태인지 본다.
func (r Reply) Retryable() bool {
	switch r.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	}
	return false
}

// Unauthorized는 토큰을 고쳐야 하는 상태인지 본다. 이벤트의 문제가 아니므로 버리지 않고 기다린다.
func (r Reply) Unauthorized() bool {
	return r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden
}

// Token은 환경변수에서 수집 토큰을 읽는다. 오류에는 값이 없다.
func Token() (string, error) {
	token := strings.TrimSpace(os.Getenv(TokenEnv))
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", errors.New("환경변수 " + TokenEnv + "에 수집 토큰이 필요합니다. 서버에서 admin token create로 만듭니다")
	}
	return token, nil
}

// URL은 API 주소를 확인하고 bulk 엔드포인트의 주소를 만든다.
func URL(base string) (string, error) {
	target, err := url.Parse(base)
	if err != nil || target.Scheme != "http" && target.Scheme != "https" || target.Host == "" {
		return "", errors.New("-url은 http:// 또는 https:// 주소여야 합니다")
	}
	// 연결 오류의 내용에 주소가 들어가므로 비밀이 있을 수 있는 부분은 받지 않는다.
	if target.User != nil || strings.ContainsAny(base, "?#") {
		return "", errors.New("-url에 계정, 쿼리, #을 넣을 수 없습니다")
	}
	return strings.TrimRight(base, "/") + "/api/v1/events/bulk", nil
}

// NewClient는 동시에 concurrency개까지 보내는 HTTP 클라이언트를 만든다.
func NewClient(concurrency int) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = concurrency // 기본값 2로는 요청마다 연결을 새로 맺는다.
	return &http.Client{Transport: transport, Timeout: requestTimeout}
}

// Post는 요청을 한 번 보낸다. 중단해도 저장 결과를 알 수 있게 ctx를 받지 않고 응답을 끝까지 기다린다.
func Post(client *http.Client, url, token, key string, body []byte) (Reply, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Reply{}, err
	}
	var rep Reply
	// 다른 서버의 응답이면 해석되지 않는다. 건수가 0으로 남아 실패로 처리된다.
	if json.Unmarshal(data, &rep) != nil {
		rep = Reply{}
	}
	rep.Status, rep.RetryAfter = resp.StatusCode, DefaultRetryAfter
	if sec, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && sec >= 0 {
		rep.RetryAfter = time.Duration(min(max(sec, minRetryAfter), maxRetryAfter)) * time.Second
	}
	return rep, nil
}

// Sleep은 d가 지나면 true, 그 전에 ctx가 끝나면 false를 반환한다.
func Sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
	return ctx.Err() == nil
}
