package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"minisiem/internal/metastore"
)

// 로그인한 사용자의 이름이 바꾸는 요청마다 기록까지 닿는다. 거부된 요청과 읽는 요청은 적지 않는다.
func TestAuditRequests(t *testing.T) {
	handler, store, pool, _ := openAccounts(t)
	ctx := t.Context()
	if err := store.CreateUser(ctx, metastore.AdminCommand, "kim", examplePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateUser(ctx, metastore.AdminCommand, "off", examplePassword); err != nil {
		t.Fatal(err)
	}
	if err := store.DisableUser(ctx, metastore.AdminCommand, "off"); err != nil {
		t.Fatal(err)
	}
	var alertID string
	if err := pool.QueryRow(ctx, `INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary, first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		VALUES (gen_random_uuid(), 'r', 1, '', 1, 't', '', now(), now(), 1, '{}', now(), now()) RETURNING id`).Scan(&alertID); err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		t.Helper()
		rows, _ := pool.Query(ctx, "DELETE FROM audit_log RETURNING coalesce(actor, '-') || ' ' || action")
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	read()

	login := func(addr, username, password string, headers ...string) *httptest.ResponseRecorder {
		req := loginRequestFrom(addr, username, password)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		return do(handler, req)
	}
	const here, right, wrong = "192.0.2.1:1", "example password 1", "wrong password 1"
	ok := login(here, "kim", right)
	if got := read(); ok.Code != 200 || !slices.Equal(got, []string{"kim login"}) {
		t.Fatalf("로그인 = %d, %v", ok.Code, got)
	}
	cookie := ok.Result().Cookies()[0]
	for username, want := range map[string]string{"kim": "kim login.failed", "off": "off login.failed", "nobody": "- login.failed", "\x00": "- login.failed"} {
		if rec, got := login(here, username, wrong), read(); rec.Code != 401 || !slices.Equal(got, []string{want}) {
			t.Errorf("틀린 로그인 %q = %d, %v", username, rec.Code, got)
		}
	}
	for range maxLoginFailures {
		login("192.0.2.9:1", "kim", wrong)
	}
	if got := read(); len(got) != maxLoginFailures {
		t.Errorf("틀린 로그인 %d번을 %v로 적었다", maxLoginFailures, got)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"막힌 시도": login("192.0.2.9:1", "kim", wrong), "다른 출처": login(here, "kim", wrong, "Origin", "http://evil.example"), "빈 비밀번호": login(here, "kim", ""),
	} {
		if got := read(); rec.Code < 400 || rec.Code == 401 || len(got) != 0 {
			t.Errorf("%s = %d, %v", name, rec.Code, got)
		}
	}

	send := func(method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		if change != nil {
			change(req)
		}
		return do(handler, req)
	}
	const rule = `{"name":"r","enabled":false,"query":"host=a","window_seconds":300,"threshold":1,"severity":1,"cooldown_seconds":600,"schedule_seconds":60}`
	created, err := store.CreateRule(ctx, "kim", metastore.RuleSpec{Name: "r", Query: "host=a", WindowSeconds: 300, Threshold: 1, Severity: 1, CooldownSeconds: 600, ScheduleSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	read()
	ruleID, alert := "rules/"+created.ID, "alerts/"+alertID
	steps := []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"POST", "rules", rule, 201, "kim rule.create"},
		{"PUT", ruleID, strings.Replace(rule, `"r"`, `"r2"`, 1), 200, "kim rule.update"},
		{"PUT", ruleID, strings.Replace(rule, `"r"`, `"r2"`, 1), 200, ""},
		{"PUT", ruleID, `{"name":""}`, 400, ""},
		{"POST", ruleID + "/preview", "", 200, ""},
		{"POST", ruleID + "/run", "", 200, "kim rule.run"},
		{"GET", ruleID, "", 200, ""},
		{"PATCH", alert + "/status", `{"status":"investigating"}`, 200, "kim alert.status"},
		{"PATCH", alert + "/status", `{"status":"open"}`, 409, ""},
		{"PATCH", alert + "/assignee", `{"assignee":"a"}`, 200, "kim alert.assignee"},
		{"POST", alert + "/notes", `{"body":"a"}`, 201, "kim alert.note"},
		{"DELETE", ruleID, "", 204, "kim rule.delete"},
		{"DELETE", ruleID, "", 404, ""},
		{"POST", "logout", "", 204, "kim logout"},
	}
	for name, change := range map[string]func(*http.Request){
		"다른 출처":  func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"세션 없음":  func(r *http.Request) { r.Header.Del("Cookie") },
		"없는 세션":  func(r *http.Request) { r.Header.Set("Cookie", sessionCookie+"=x") },
		"수집 토큰만": func(r *http.Request) { r.Header.Del("Cookie"); r.Header.Set("Authorization", "Bearer x") },
	} {
		for _, s := range steps {
			if s.want == "" {
				continue
			}
			if rec, got := send(s.method, s.path, s.body, change), read(); rec.Code != 401 && rec.Code != 403 || len(got) != 0 {
				t.Errorf("%s: %s %s = %d, %v", name, s.method, s.path, rec.Code, got)
			}
		}
	}
	for _, s := range steps {
		if rec, got := send(s.method, s.path, s.body, nil), read(); rec.Code != s.status || strings.Join(got, ",") != s.want {
			t.Errorf("%s %s = %d %s, 기록 %v; want %d, %q", s.method, s.path, rec.Code, rec.Body, got, s.status, s.want)
		}
	}
}

// requireSession을 거치지 않은 처리기는 이름이 없어 규칙을 바꾸지 못한다.
func TestChangeWithoutUser(t *testing.T) {
	_, store, pool, _ := openAccounts(t)
	h := &ruler{slog.New(slog.DiscardHandler), store, nil}
	req := newRequest("rules", "application/json", strings.NewReader(
		`{"name":"no user","enabled":false,"query":"host=a","window_seconds":300,"threshold":1,"severity":1,"cooldown_seconds":600,"schedule_seconds":60}`))
	rec := httptest.NewRecorder()
	h.collection(rec, req)
	var rules int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM rules WHERE name = 'no user'").Scan(&rules); err != nil || rules != 0 || rec.Code != 503 {
		t.Errorf("%d %s, 규칙 %d개, %v", rec.Code, rec.Body, rules, err)
	}
}
