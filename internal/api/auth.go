package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"minisiem/internal/auth"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/httpserver"
)

const (
	sessionCookie = "minisiem_session"
	// 하루의 근무 동안 다시 묻지 않고, 두고 간 브라우저는 다음 날 열리지 않는다. 쓰는 동안에도 늘리지 않는다.
	sessionTTL = 12 * time.Hour

	// 비밀번호 하나를 확인하는 데 CPU 하나를 0.1초 넘게 쓰기도 한다. 로그인이 몰려도 수집과 검색에 CPU를 남긴다.
	maxLogins = 2
	// 같은 곳에서 같은 아이디로 loginWindow 동안 이만큼 틀리면 그 시간이 끝날 때까지 받지 않는다.
	maxLoginFailures = 5
	loginWindow      = time.Minute
)

// AuthStore는 로그인과 수집 토큰의 저장소다. 계약은 metastore.Store를 따른다.
type AuthStore interface {
	UserPassword(ctx context.Context, username string) (auth.Password, error)
	CreateSession(ctx context.Context, username string, verified auth.Password, digest, previous []byte, ttl time.Duration) error
	SessionUser(ctx context.Context, digest []byte) (username string, err error)
	DeleteSession(ctx context.Context, digest []byte) error
	LoginFailed(ctx context.Context, username string) error
	CheckIngestToken(ctx context.Context, digest []byte) error
}

type userKey struct{}

// currentUser는 requireSession이 확인한 사용자다. 거치지 않은 요청이면 비어 있고, 저장소가 그 변경을 거부한다.
func currentUser(r *http.Request) metastore.Actor {
	username, _ := r.Context().Value(userKey{}).(string)
	return metastore.Actor(username)
}

// sameOrigin은 다른 사이트의 페이지가 브라우저의 쿠키로 바꾸는 요청을 보내지 못하게 한다. 본문이 없는 요청도 막는다.
func sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	var protection http.CrossOriginProtection
	return func(w http.ResponseWriter, r *http.Request) {
		if protection.Check(r) != nil {
			writeError(w, r, http.StatusForbidden, "cross_origin", "다른 사이트에서 보낸 요청은 받지 않습니다.", nil)
			return
		}
		next(w, r)
	}
}

func requireSession(logger *slog.Logger, store AuthStore, next http.HandlerFunc) http.HandlerFunc {
	return sameOrigin(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store") // 로그아웃한 뒤 브라우저가 응답을 다시 보여 주지 않게 한다.
		digest := sessionDigest(r)
		if digest == nil {
			writeUnauthenticated(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
		defer cancel()
		username, err := store.SessionUser(ctx, digest)
		switch {
		case errors.Is(err, metastore.ErrNotFound):
			writeUnauthenticated(w, r)
		case err != nil:
			writeAuthStoreError(w, r, logger, err, nil)
		default:
			next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, username)))
		}
	})
}

// sessionDigest는 쿠키가 없으면 nil이다.
func sessionDigest(r *http.Request) []byte {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	return auth.Digest(cookie.Value)
}

func writeUnauthenticated(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusUnauthorized, "unauthenticated", "로그인해야 합니다.", nil)
}

// requireToken은 본문을 읽기 전에 수집 토큰을 확인한다. 요청마다 DB에서 읽으므로 끈 토큰은 바로 막힌다.
func requireToken(logger *slog.Logger, store AuthStore, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := metastore.ErrNotFound
		if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
			ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
			err = store.CheckIngestToken(ctx, auth.Digest(token))
			cancel()
		}
		switch {
		case errors.Is(err, metastore.ErrNotFound):
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, r, http.StatusUnauthorized, "invalid_token", "수집 토큰이 없거나 쓸 수 없는 토큰입니다.", nil)
		case err != nil:
			w.Header().Set("Retry-After", "5")
			writeAuthStoreError(w, r, logger, err, storeFailure{Retry: "yes"}) // 본문을 읽지 않아 저장된 것이 없다.
		default:
			next(w, r)
		}
	}
}

// writeAuthStoreError는 확인하지 못한 것을 401로 답하지 않는다. 401이면 로그인이나 토큰이 틀린 것으로 보인다.
func writeAuthStoreError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error, details any) {
	if r.Context().Err() != nil {
		w.WriteHeader(statusClientClosed)
		return
	}
	// metastore의 오류에는 입력값, SQL, 주소가 없다.
	logger.Error("auth store failed", "request_id", httpserver.RequestIDFromContext(r.Context()), "cause", err.Error())
	writeError(w, r, http.StatusServiceUnavailable, "auth_store_failed",
		"계정 저장소가 응답하지 않아 확인하지 못했습니다. PostgreSQL의 상태를 확인하고 잠시 뒤 다시 시도하세요.", details)
}

type login struct {
	logger   *slog.Logger
	store    AuthStore
	running  chan struct{}
	failures failures
}

func newLogin(logger *slog.Logger, store AuthStore) *login {
	return &login{logger: logger, store: store, running: make(chan struct{}, maxLogins), failures: failures{byKey: map[loginKey]failure{}}}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type userResponse struct {
	Username string `json:"username"`
}

// create는 없는 계정, 끈 계정, 틀린 비밀번호를 응답과 시간으로 구분하지 못하게 답한다.
func (h *login) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	var req loginRequest
	if decodeStrict(body, &req) != nil || req.Username == "" || req.Password == "" {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "요청은 username과 password가 있는 JSON 객체여야 합니다.", nil)
		return
	}
	key := newLoginKey(r, req.Username)
	if wait := h.failures.begin(key); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
		writeError(w, r, http.StatusTooManyRequests, "too_many_attempts", "로그인에 여러 번 실패했습니다. 잠시 뒤 다시 시도하세요.", nil)
		return
	}
	select {
	case h.running <- struct{}{}:
		defer func() { <-h.running }()
	case <-time.After(slotWait):
		h.failures.undo(key)
		writeBusy(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	password, err := h.store.UserPassword(ctx, req.Username)
	if errors.Is(err, metastore.ErrNotFound) {
		password, err = auth.NoPassword(), nil
	}
	if err != nil {
		h.failures.undo(key)
		writeAuthStoreError(w, r, h.logger, err, nil)
		return
	}
	if !password.Matches(req.Password) {
		h.reject(w, r, req.Username)
		return
	}
	secret := auth.NewSecret()
	ctx, cancel = context.WithTimeout(r.Context(), ruleStoreTimeout) // 해시를 계산한 시간은 뺀다.
	defer cancel()
	err = h.store.CreateSession(ctx, req.Username, password, auth.Digest(secret), sessionDigest(r), sessionTTL)
	if errors.Is(err, metastore.ErrNotFound) { // 확인하는 사이 비밀번호를 바꿨거나 계정을 껐다.
		h.reject(w, r, req.Username)
		return
	}
	if err != nil {
		h.failures.undo(key)
		writeAuthStoreError(w, r, h.logger, err, nil)
		return
	}
	h.failures.reset(key)
	setSessionCookie(w, secret, int(sessionTTL/time.Second))
	respondFresh(w, http.StatusOK, userResponse{req.Username})
}

// reject는 틀린 로그인을 적고 거절한다. 적지 못하면 맞는 비밀번호로 세션을 만들지 못할 때와 같은 503이다. 401로 답하면 그동안
// 기록을 남기지 않고 비밀번호가 맞는지 알아볼 수 있다. 비밀번호는 확인했으므로 실패로 센 것은 빼지 않는다.
func (h *login) reject(w http.ResponseWriter, r *http.Request, username string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), ruleStoreTimeout) // 응답을 기다리지 않고 끊어도 적는다.
	defer cancel()
	if err := h.store.LoginFailed(ctx, username); err != nil {
		writeAuthStoreError(w, r, h.logger, err, nil)
		return
	}
	writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "아이디 또는 비밀번호가 맞지 않습니다.", nil)
}

// setSessionCookie는 Secure를 붙이지 않는다. API는 http로만 받고, http://127.0.0.1에서 Secure 쿠키를 저장하지 않는 브라우저가 있다.
func setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (h *login) remove(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), ruleStoreTimeout)
	defer cancel()
	if err := h.store.DeleteSession(ctx, sessionDigest(r)); err != nil {
		writeAuthStoreError(w, r, h.logger, err, nil)
		return
	}
	setSessionCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (h *login) show(w http.ResponseWriter, r *http.Request) {
	respondFresh(w, http.StatusOK, userResponse{string(currentUser(r))})
}

// loginKey는 보낸 곳과 아이디의 해시다. 다른 곳에서 틀린 것이 이 사용자를 막지 않게 보낸 곳을 넣고,
// 아이디 칸에 잘못 넣은 비밀번호가 메모리에 남지 않게 해시만 둔다.
type loginKey [sha256.Size]byte

func newLoginKey(r *http.Request, username string) loginKey {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return sha256.Sum256([]byte(host + "\x00" + username))
}

type failure struct {
	count int
	until time.Time // 첫 실패에서 정해지고 뒤의 시도가 늘리지 않는다.
}

// failures는 로그인 실패를 메모리에 센다. 없는 계정도 똑같이 센다. API를 다시 시작하면 지워진다.
type failures struct {
	mu    sync.Mutex
	byKey map[loginKey]failure
}

// begin은 결과를 모르는 시도를 먼저 실패로 센다. 나중에 세면 한꺼번에 보낸 시도가 모두 통과한다. 막혔으면 기다릴 시간을 반환한다.
func (f *failures) begin(key loginKey) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(f.byKey, func(_ loginKey, v failure) bool { return !now.Before(v.until) })
	v := f.byKey[key]
	if v.count >= maxLoginFailures {
		return v.until.Sub(now)
	}
	if v.count == 0 {
		v.until = now.Add(loginWindow)
	}
	v.count++
	f.byKey[key] = v
	return 0
}

// undo는 비밀번호를 확인하지 못한 시도를 뺀다.
func (f *failures) undo(key loginKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v := f.byKey[key]; v.count > 1 {
		v.count--
		f.byKey[key] = v
	} else {
		delete(f.byKey, key)
	}
}

func (f *failures) reset(key loginKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byKey, key)
}
