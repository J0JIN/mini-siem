package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/auth"
	"minisiem/internal/event"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
	"minisiem/internal/postgrestest"
	pgschema "minisiem/migrations/postgres"
)

// 아래는 로그인이 아닌 것을 보는 테스트가 쓴다. New를 그대로 지나되 세션과 토큰은 언제나 유효하다.

type signedIn struct{ MetaStore }

func (signedIn) SessionUser(context.Context, []byte) (string, error) { return "tester", nil }
func (signedIn) CheckIngestToken(context.Context, []byte) error      { return nil }

func newHandler(logger *slog.Logger, clickhouse, postgres Pinger, store EventStore, events EventSearcher, meta MetaStore) http.Handler {
	return withCredentials(New(logger, clickhouse, postgres, store, events, signedIn{meta}))
}

// withCredentials는 요청에 쿠키와 토큰을 붙인다.
func withCredentials(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session"})
		r.Header.Set("Authorization", "Bearer token")
		next.ServeHTTP(w, r)
	})
}

// 모든 경로를 쿠키와 토큰 없이, 그리고 서로 바꿔 보내 본다. 새로 더한 경로도 여기에 적지 않으면 로그인이 필요해야 한다.
func TestRoutesRequireCredentials(t *testing.T) {
	open := []string{"/api/v1/health", "/metrics", "/api/v1/login"}
	ingest := []string{"/api/v1/events", "/api/v1/events/bulk"}
	store := docStore{stubRules: okRules(), query: "host=a"}
	handler := New(slog.New(slog.DiscardHandler), store, store, store, store, store)
	list := append(routes(slog.New(slog.DiscardHandler), store, store, store, store, store),
		route{path: "/api/v1/nothing", methods: []string{"GET", "POST"}}, route{path: "/api/v1/", methods: []string{"GET"}})
	for _, r := range list {
		for _, method := range r.methods {
			for name, credentials := range map[string]func(*http.Request){
				"없음": func(*http.Request) {},
				"쿠키": func(req *http.Request) { req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "x"}) },
				"토큰": func(req *http.Request) { req.Header.Set("Authorization", "Bearer x") },
				"빈 값": func(req *http.Request) {
					req.Header.Set("Authorization", "Basic eDp4")
					req.Header.Set("Cookie", "other=x")
				},
			} {
				req := httptest.NewRequest(method, strings.Replace(r.path, "{id}", testID, 1), nil)
				credentials(req)
				rec := do(handler, req)
				want := slices.Contains(open, r.path) || name == "쿠키" && !slices.Contains(ingest, r.path) || name == "토큰" && slices.Contains(ingest, r.path)
				if (rec.Code != 401) != want {
					t.Errorf("%s %s, %s: %d %s", method, r.path, name, rec.Code, rec.Body)
				}
				if rec.Code == 401 && (rec.Header().Get("WWW-Authenticate") != "") != slices.Contains(ingest, r.path) {
					t.Errorf("%s: WWW-Authenticate = %q", r.path, rec.Header().Get("WWW-Authenticate"))
				}
			}
		}
	}
	// 화면의 파일은 누구나 받는다.
	for _, path := range []string{"/", "/assets/js/app.js"} {
		if rec := do(handler, httptest.NewRequest("GET", path, nil)); rec.Code != 200 {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
}

// 브라우저가 다른 출처에서 보낸 바꾸는 요청은 쿠키가 있어도, 본문이 없어도 거부한다. 읽는 요청은 응답을 볼 수 없으므로 막지 않는다.
func TestCrossOrigin(t *testing.T) {
	store := docStore{stubRules: okRules(), query: "host=a"}
	handler := withCredentials(New(slog.New(slog.DiscardHandler), store, store, store, store, store))
	for _, r := range routes(slog.New(slog.DiscardHandler), store, store, store, store, store) {
		if r.path == "/api/v1/events" || r.path == "/api/v1/events/bulk" {
			continue // 쿠키를 쓰지 않는다.
		}
		for _, method := range r.methods {
			for headers, denied := range map[[2]string]bool{
				{"Sec-Fetch-Site", "cross-site"}:  true,
				{"Sec-Fetch-Site", "same-site"}:   true, // 같은 호스트의 다른 포트
				{"Origin", "http://evil.example"}: true, // Sec-Fetch-Site가 없는 브라우저
				{"Origin", "null"}:                true,
				{"Sec-Fetch-Site", "same-origin"}: false,
				{"Origin", "http://example.com"}:  false, // httptest의 Host와 같다.
				{"User-Agent", "브라우저가 아닌 프로그램"}:   false,
			} {
				req := httptest.NewRequest(method, strings.Replace(r.path, "{id}", testID, 1), nil)
				req.Header.Set(headers[0], headers[1])
				rec := do(handler, req)
				if want := denied && method != "GET" && method != "HEAD"; (rec.Code == 403 && strings.Contains(rec.Body.String(), "cross_origin")) != want {
					t.Errorf("%s %s, %v: %d %s", method, r.path, headers, rec.Code, rec.Body)
				}
			}
		}
	}
}

func loginRequestFrom(addr, username, password string) *http.Request {
	body, _ := json.Marshal(loginRequest{username, password})
	req := newRequest("login", "application/json", bytes.NewReader(body))
	req.RemoteAddr = addr
	return req
}

func TestLoginLimits(t *testing.T) {
	const right, wrong, here = "example password 1", "wrong password", "192.0.2.1:1000"
	setup := func(call func(context.Context, string) error) http.Handler {
		return New(slog.New(slog.DiscardHandler), nil, nil, nil, nil, stubRules{call: call})
	}
	ok := func(context.Context, string) error { return nil }
	expect := func(t *testing.T, step string, rec *httptest.ResponseRecorder, status int, code, retry string) {
		t.Helper()
		if rec.Code != status || !strings.Contains(rec.Body.String(), code) || rec.Header().Get("Retry-After") != retry {
			t.Errorf("%s: %d %s, Retry-After %q", step, rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
	}
	t.Run("실패가 쌓임", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler := setup(ok)
			fail := func(addr string) *httptest.ResponseRecorder { return do(handler, loginRequestFrom(addr, "a", wrong)) }
			for range 3 { // 성공하면 다시 센다.
				for range maxLoginFailures - 1 {
					expect(t, "틀림", fail(here), 401, "invalid_credentials", "")
				}
				expect(t, "성공", do(handler, loginRequestFrom(here, "a", right)), 200, `{"username":"a"}`, "")
			}
			for range maxLoginFailures {
				expect(t, "틀림", fail(here), 401, "invalid_credentials", "")
				time.Sleep(20 * time.Second / maxLoginFailures)
			}
			// 기간은 첫 실패부터 재고 뒤의 시도가 늘리지 않는다. 포트가 달라도 같은 곳이다.
			for range 100 {
				expect(t, "막힘", fail("192.0.2.1:2000"), 429, "too_many_attempts", "40")
			}
			expect(t, "막힌 동안 맞는 비밀번호", do(handler, loginRequestFrom(here, "a", right)), 429, "too_many_attempts", "40")
			expect(t, "다른 아이디", do(handler, loginRequestFrom(here, "b", right)), 200, "", "")
			expect(t, "다른 곳", do(handler, loginRequestFrom("192.0.2.2:1000", "a", right)), 200, "", "")
			time.Sleep(40 * time.Second)
			expect(t, "기간이 지남", do(handler, loginRequestFrom(here, "a", right)), 200, "", "")
		})
	})
	t.Run("한꺼번에", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler := setup(ok)
			var checked atomic.Int32
			var wg sync.WaitGroup
			for range 50 {
				wg.Go(func() {
					if do(handler, loginRequestFrom(here, "a", wrong)).Code == 401 {
						checked.Add(1)
					}
				})
			}
			wg.Wait()
			if checked.Load() != maxLoginFailures {
				t.Errorf("비밀번호 %d개를 확인했다", checked.Load())
			}
		})
	})
	t.Run("DB 장애는 실패로 세지 않음", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			for _, broken := range []string{"user password", "create session"} {
				down := true
				handler := setup(func(_ context.Context, name string) error {
					if down && name == broken {
						return errors.New("connect")
					}
					return nil
				})
				for range 3 * maxLoginFailures {
					expect(t, broken, do(handler, loginRequestFrom(here, "a", right)), 503, "auth_store_failed", "")
				}
				down = false
				expect(t, "복구", do(handler, loginRequestFrom(here, "a", right)), 200, "", "")
			}
		})
	})
	// 맞는 비밀번호로 세션을 만들지 못할 때와 같은 응답이어야 기록 없이 비밀번호를 알아볼 수 없다. 비밀번호는 확인했으므로 센다.
	t.Run("실패를 적지 못함", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler := setup(func(_ context.Context, name string) error {
				if name == "login failed" || name == "create session" {
					return errors.New("connect")
				}
				return nil
			})
			expect(t, "맞음", do(handler, loginRequestFrom(here, "a", right)), 503, "auth_store_failed", "")
			for range maxLoginFailures {
				expect(t, "틀림", do(handler, loginRequestFrom(here, "a", wrong)), 503, "auth_store_failed", "")
			}
			expect(t, "막힘", do(handler, loginRequestFrom(here, "a", wrong)), 429, "too_many_attempts", "60")
		})
	})
	t.Run("응답을 기다리지 않고 끊음", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		recorded := errors.New("적지 않음")
		handler := setup(func(ctx context.Context, name string) error {
			switch name {
			case "user password":
				cancel()
			case "login failed":
				recorded = ctx.Err()
			}
			return nil
		})
		do(handler, loginRequestFrom(here, "a", wrong).WithContext(ctx))
		if recorded != nil {
			t.Error(recorded)
		}
	})
	// 자리가 찼으면 조금 기다리고 거절한다. 거절은 실패로 세지 않는다.
	t.Run("자리", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hang := make(chan struct{})
			handler := setup(func(_ context.Context, name string) error {
				if name == "user password" {
					<-hang
				}
				return nil
			})
			var wg sync.WaitGroup
			for i := range maxLogins {
				wg.Go(func() { do(handler, loginRequestFrom(here, "a"+string(rune('0'+i)), right)) })
			}
			synctest.Wait()
			for range 2 * maxLoginFailures {
				expect(t, "자리 없음", do(handler, loginRequestFrom(here, "b", right)), 429, "too_many_requests", "1")
			}
			close(hang)
			wg.Wait()
			expect(t, "자리가 남", do(handler, loginRequestFrom(here, "b", right)), 200, "", "")
		})
	})
}

// 아래부터는 실제 PostgreSQL에서 확인한다.

func openAccounts(t *testing.T) (http.Handler, *metastore.Store, *pgxpool.Pool, *bytes.Buffer) {
	t.Helper()
	pool := postgrestest.Open(t)
	if _, err := pgschema.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	logs, store := &bytes.Buffer{}, metastore.New(pool)
	return New(slog.New(slog.NewJSONHandler(logs, nil)), up, up, insertFunc(saveAll), searchFunc(func(context.Context) error { return nil }), store), store, pool, logs
}

func TestLoginDatabase(t *testing.T) {
	handler, store, pool, logs := openAccounts(t)
	ctx, must := t.Context(), func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const secret, password = "secret-value-typed", "example password 1"
	must(errors.Join(store.CreateUser(ctx, metastore.AdminCommand, "a", examplePassword), store.CreateUser(ctx, metastore.AdminCommand, "b", examplePassword), store.CreateUser(ctx, metastore.AdminCommand, "off", examplePassword),
		store.DisableUser(ctx, metastore.AdminCommand, "off")))
	token := auth.NewSecret()
	must(store.CreateIngestToken(ctx, metastore.AdminCommand, "web", auth.Digest(token)))

	login := func(username string, cookies ...*http.Cookie) *http.Cookie {
		t.Helper()
		req := loginRequestFrom("192.0.2.1:1", username, password)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := do(handler, req)
		got := rec.Result().Cookies()
		if rec.Code != 200 || rec.Body.String() != `{"username":"`+username+`"}`+"\n" || len(got) != 1 {
			t.Fatalf("%d %s %v", rec.Code, rec.Body, got)
		}
		if c := got[0]; !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 12*3600 || len(c.Value) < 26 {
			t.Errorf("쿠키 = %s", c)
		}
		return got[0]
	}
	// me는 쿠키의 사용자다. 로그인돼 있지 않으면 빈 값이다.
	me := func(c *http.Cookie) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/me", nil)
		req.AddCookie(c)
		rec := do(handler, req)
		var got userResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 && rec.Code != 401 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return got.Username
	}
	expect := func(step string, c *http.Cookie, want string) {
		t.Helper()
		if got := me(c); got != want {
			t.Errorf("%s: %q, want %q", step, got, want)
		}
	}

	a1, a2, b := login("a"), login("a"), login("b")
	expect("a", a1, "a")
	expect("b", b, "b")
	logout := httptest.NewRequest("POST", "/api/v1/logout", nil)
	logout.AddCookie(a1)
	if rec := do(handler, logout); rec.Code != 204 || rec.Result().Cookies()[0].MaxAge >= 0 {
		t.Errorf("로그아웃 = %d %v", rec.Code, rec.Header())
	}
	expect("로그아웃한 쿠키", a1, "")
	expect("다른 브라우저", a2, "a")
	a3 := login("a", a2)
	expect("다시 로그인하기 전의 쿠키", a2, "")
	must(store.SetPassword(ctx, metastore.AdminCommand, "a", examplePassword))
	expect("비밀번호를 바꾼 뒤", a3, "")
	expect("다른 계정", b, "b")
	must(store.DisableUser(ctx, metastore.AdminCommand, "b"))
	expect("끈 계정", b, "")
	expect("만든 적 없는 값", &http.Cookie{Name: sessionCookie, Value: "x"}, "")
	a4 := login("a")
	if _, err := pool.Exec(ctx, "UPDATE sessions SET expires_at = now()"); err != nil {
		t.Fatal(err)
	}
	expect("만료", a4, "")

	// 없는 계정, 끈 계정, 틀린 비밀번호의 응답은 같다. 아이디 칸에 넣은 비밀번호도 남지 않는다.
	var replies []string
	for _, name := range []string{"a", "off", "nobody", secret, "Not Valid", "\x00"} {
		rec := do(handler, loginRequestFrom("192.0.2.1:1", name, secret))
		rec.Header().Del("Date")
		replies = append(replies, fmt.Sprint(rec.Code, rec.Header(), rec.Body))
	}
	if len(slices.Compact(replies)) != 1 || !strings.HasPrefix(replies[0], "401") {
		t.Errorf("응답이 다르다: %q", replies)
	}

	// 수집 토큰
	ingest := func(path, token string) *httptest.ResponseRecorder {
		req := newRequest(path, "application/json", strings.NewReader(eventJSON("")))
		req.Header.Set("Authorization", "Bearer "+token)
		req.AddCookie(login("a"))
		return do(handler, req)
	}
	for _, path := range []string{"events", "events/bulk"} {
		body := ingest(path, token)
		if path == "events" && body.Code != 200 || body.Code == 401 {
			t.Errorf("%s = %d %s", path, body.Code, body.Body)
		}
		if rec := ingest(path, secret); rec.Code != 401 || !strings.Contains(rec.Body.String(), "invalid_token") {
			t.Errorf("틀린 토큰 = %d %s", rec.Code, rec.Body)
		}
	}
	must(store.DisableIngestToken(ctx, metastore.AdminCommand, "web"))
	if rec := ingest("events", token); rec.Code != 401 {
		t.Errorf("끈 토큰 = %d", rec.Code)
	}

	metrics := do(handler, httptest.NewRequest("GET", "/metrics", nil)).Body.String()
	var stored string
	if err := pool.QueryRow(ctx, "SELECT (SELECT string_agg(u::text, ' ') FROM users u) || (SELECT string_agg(s::text, ' ') FROM sessions s) || (SELECT string_agg(i::text, ' ') FROM ingest_tokens i) || (SELECT string_agg(a::text, ' ') FROM audit_log a)").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"비밀번호": password, "입력": secret, "세션": a4.Value, "토큰": token, "해시": fmt.Sprintf("%x", auth.Digest(token)), "없는 아이디": "nobody"} {
		if strings.Contains(logs.String()+metrics+strings.Join(replies, ""), value) || name != "해시" && strings.Contains(stored, value) {
			t.Errorf("%s가 남았다", name)
		}
	}
	if !strings.Contains(logs.String(), `"path":"/api/v1/login"`) {
		t.Error("요청 로그가 없다")
	}
}

// 없는 계정도 있는 계정만큼 계산한다. 계산을 건너뛰면 수십 배 빠르므로, 흔들려도 틀리지 않게 네 배만 넘지 않는지 본다.
func TestLoginTiming(t *testing.T) {
	handler, store, _, _ := openAccounts(t)
	password, err := auth.NewPassword("a long enough password")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateUser(t.Context(), metastore.AdminCommand, "a", password); err != nil {
		t.Fatal(err)
	}
	fastest := func(username string) time.Duration {
		best := time.Hour
		for i := range 4 {
			start := time.Now()
			do(handler, loginRequestFrom(fmt.Sprintf("192.0.2.%d:1", i), username, "wrong"))
			best = min(best, time.Since(start))
		}
		return best
	}
	known, unknown := fastest("a"), fastest("nobody")
	if t.Logf("있는 계정 %s, 없는 계정 %s", known, unknown); unknown < known/4 || known < unknown/4 {
		t.Error("시간으로 구분된다")
	}
}

// PostgreSQL이 꺼지면 통과시키지도, 로그인이 틀렸다고 하지도 않는다.
func TestAuthStoreDown(t *testing.T) {
	pool, err := database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	handler := withCredentials(New(slog.New(slog.NewTextHandler(&logs, nil)), up, up, insertFunc(func(context.Context, []event.Event) (int, error) {
		t.Error("저장했다")
		return 0, nil
	}), nil, metastore.New(pool)))
	for _, r := range routes(slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil) {
		if r.path == "/api/v1/health" || r.path == "/metrics" {
			continue
		}
		for _, method := range r.methods {
			body, _ := json.Marshal(loginRequest{"a", "secret-value"})
			req := httptest.NewRequest(method, strings.Replace(r.path, "{id}", testID, 1), bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := do(handler, req)
			ingest := strings.HasPrefix(r.path, "/api/v1/events") && method == "POST" && !strings.HasSuffix(r.path, "search")
			if rec.Code != 503 || !strings.Contains(rec.Body.String(), "auth_store_failed") || (rec.Header().Get("Retry-After") == "5") != ingest {
				t.Errorf("%s %s: %d %v %s", method, r.path, rec.Code, rec.Header(), rec.Body)
			}
		}
	}
	if !strings.Contains(logs.String(), "cause=") || strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "127.0.0.1") {
		t.Errorf("로그: %s", logs.String())
	}
}
