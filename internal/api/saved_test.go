package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
)

// savedBody는 저장할 수 있는 검색에서 change만 바꾼 요청이다. 값이 nil이면 필드를 뺀다.
func savedBody(change fields) string {
	body := fields{"name": "로그인 실패", "query": "category=authentication action=failure", "range": "24h"}
	for name, value := range change {
		if body[name] = value; value == nil {
			delete(body, name)
		}
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func callSaved(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := newRequest("saved-searches"+path, "application/json", strings.NewReader(body))
	req.Method = method
	return do(handler, req)
}

// 실제 PostgreSQL에서 저장, 목록, 삭제와 거부하는 요청을 확인한다.
func TestSavedSearchAPI(t *testing.T) {
	env := openRulesAPI(t)
	expect := func(name string, rec *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if body := rec.Body.String(); rec.Code != status || !strings.Contains(body, want) || status >= 400 && strings.Contains(body, "secret-value") {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, body, status, want)
		}
	}
	list := func() (items []savedSearchResponse) {
		t.Helper()
		rec := callSaved(env, "GET", "", "")
		var got struct{ Items []savedSearchResponse }
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || got.Items == nil || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("목록 = %d %s", rec.Code, rec.Body)
		}
		return got.Items
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("처음 목록 = %+v", got)
	}

	const html = `<img src=x onerror="alert(1)">`
	custom := fields{"range": "custom", "from": "2026-12-24T09:00:00.1239+09:00", "to": "2026-12-24T01:00:00Z"}
	with := func(change fields) string {
		all := fields{"name": "secret-value"}
		for k, v := range custom {
			all[k] = v
		}
		for k, v := range change {
			all[k] = v
		}
		return savedBody(all)
	}
	expect("상대 기간", callSaved(env, "POST", "", savedBody(fields{"name": " " + html + " "})), 201, `"range":"24h","created_at"`)
	expect("직접 지정", callSaved(env, "POST", "", with(fields{"name": "직접"})), 201, `"from":"2026-12-24T00:00:00.123Z","to":"2026-12-24T01:00:00Z"`)
	for i, query := range []string{"", "| stats count by src_ip | sort count desc | limit 5", "| stats dc(src_ip) by username", "(host=a OR host=b) | sort severity desc"} {
		expect(query, callSaved(env, "POST", "", savedBody(fields{"name": fmt.Sprint("q", i), "query": query})), 201, "")
	}
	expect("검색식 없음", callSaved(env, "POST", "", savedBody(fields{"name": "q", "query": nil})), 201, `"query":""`)
	saved := list()
	if len(saved) != 7 || saved[0].Name != html || saved[2].Name != "q0" {
		t.Fatalf("목록 = %+v", saved)
	}

	for _, tt := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"같은 이름", savedBody(fields{"name": html, "query": "host=secret-value"}), 409, `"code":"saved_search_exists"`},
		{"앞뒤 공백만 다른 이름", savedBody(fields{"name": "\t직접\n"}), 409, `"code":"saved_search_exists"`},
		{"틀린 식", savedBody(fields{"name": "x", "query": "host=secret-value ("}), 400, `"code":"invalid_query","message":"검색식이 올바르지 않습니다.","details":{"position":19`},
		{"긴 식", savedBody(fields{"name": "x", "query": strings.Repeat("q", 4097)}), 400, `"code":"invalid_query"`},
		{"식의 NUL", savedBody(fields{"name": "x", "query": "host=\"a\x00\""}), 400, `"field":"query"`},
		{"이름 없음", savedBody(fields{"name": nil}), 400, `"code":"invalid_saved_search","message":"저장할 검색이 올바르지 않습니다.","details":{"errors":[{"field":"name"`},
		{"공백 이름", savedBody(fields{"name": " \u3000"}), 400, `"field":"name"`},
		{"긴 이름", savedBody(fields{"name": strings.Repeat("가", 67)}), 400, `"field":"name"`},
		{"모르는 기간", savedBody(fields{"name": "x", "range": "secret-value"}), 400, `"field":"range"`},
		{"기간 없음", savedBody(fields{"name": "x", "range": nil}), 400, `"field":"range"`},
		{"상대 기간의 시각", with(fields{"range": "1h"}), 400, `"field":"range"`},
		{"시각이 아님", with(fields{"from": "secret-value"}), 400, `"code":"invalid_time","message":"시각은 RFC 3339 형식이어야 합니다.","details":{"field":"from"}`},
		{"끝 시각 없음", with(fields{"to": nil}), 400, `"details":{"field":"to"}`},
		{"뒤집힌 기간", with(fields{"to": "2026-12-23T00:00:00Z"}), 400, `"code":"invalid_time_range"`},
		{"30일 초과", with(fields{"to": "2027-01-23T00:00:00.124Z"}), 400, `"code":"invalid_time_range"`},
		{"모르는 필드", savedBody(fields{"name": "x", "secret-value": 1}), 400, `"code":"invalid_request"`},
		{"타입", savedBody(fields{"name": 1}), 400, `"code":"invalid_request"`},
		{"큰 본문", savedBody(fields{"query": strings.Repeat("q", maxJSONBody)}), 413, `"code":"body_too_large"`},
	} {
		expect(tt.name, callSaved(env, "POST", "", tt.body), tt.status, tt.want)
	}
	expect("Content-Type", do(env, newRequest("saved-searches", "text/plain", strings.NewReader(savedBody(fields{"name": "x"})))), 415, "unsupported_media_type")
	for path, allow := range map[string]string{"": "GET, HEAD, POST", "/" + saved[0].ID: "DELETE"} {
		if rec := callSaved(env, "PUT", path, savedBody(nil)); rec.Code != 405 || rec.Header().Get("Allow") != allow {
			t.Errorf("PUT %s = %d, Allow %q", path, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// 다른 사이트의 화면이 보낸 바꾸는 요청만 막는다. httptest의 Host는 example.com이다.
	for _, tt := range []struct {
		header, value string
		refused       bool
	}{
		{"Origin", "http://secret-value.example", true}, {"Origin", "null", true}, {"Sec-Fetch-Site", "cross-site", true}, {"Sec-Fetch-Site", "same-site", true},
		{"Origin", "http://example.com", false}, {"Sec-Fetch-Site", "same-origin", false},
	} {
		for _, c := range []struct{ method, path, body, passed string }{
			{"POST", "", savedBody(fields{"name": "직접"}), "saved_search_exists"}, {"DELETE", "/" + testID, "", "saved_search_not_found"}, {"GET", "", "", `"items"`},
		} {
			req := newRequest("saved-searches"+c.path, "application/json", strings.NewReader(c.body))
			req.Method = c.method
			req.Header.Set(tt.header, tt.value)
			rec := do(env, req)
			refused := rec.Code == 403 && strings.Contains(rec.Body.String(), `"code":"cross_origin_request"`)
			if want := tt.refused && c.method != "GET"; refused != want || !refused && !strings.Contains(rec.Body.String(), c.passed) {
				t.Errorf("%s %s: %s = %d %s", tt.header, tt.value, c.method, rec.Code, rec.Body)
			}
		}
	}
	if got := list(); len(got) != len(saved) {
		t.Errorf("거부한 요청 뒤의 목록 = %+v", got)
	}

	expect("잘못된 id", callSaved(env, "DELETE", "/not-a-uuid", ""), 400, "invalid_id")
	expect("없는 id", callSaved(env, "DELETE", "/"+testID, ""), 404, "saved_search_not_found")
	expect("삭제", callSaved(env, "DELETE", "/"+strings.ToUpper(saved[0].ID), ""), 204, "")
	expect("다시 삭제", callSaved(env, "DELETE", "/"+saved[0].ID, ""), 404, "saved_search_not_found")
	if got := list(); len(got) != len(saved)-1 || got[0].ID != saved[1].ID {
		t.Errorf("지운 뒤 = %+v", got)
	}
	if logs := env.logs.String(); strings.Contains(logs, "secret-value") || strings.Contains(logs, "category") || strings.Contains(logs, "onerror") {
		t.Errorf("로그 = %s", logs)
	}
}

// 문법이 바뀌어 틀리게 된 식도 목록에 보이고, 실행하면 검색 오류로 안내한다. 상한과 동시 저장도 API에서 확인한다.
func TestSavedSearchStoredState(t *testing.T) {
	env := openRulesAPI(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := env.pool.Exec(env.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO saved_searches (name, query, time_range, created_at) VALUES ('old', 'host=a | gone x', '1h', now())")
	if rec := callSaved(env, "GET", "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"query":"host=a | gone x"`) {
		t.Errorf("목록 = %d %s", rec.Code, rec.Body)
	}
	if rec := postSearch(env, searchBody(fields{"query": "host=a | gone x"})); rec.Code != 400 || !strings.Contains(rec.Body.String(), "invalid_query") {
		t.Errorf("실행 = %d %s", rec.Code, rec.Body)
	}

	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() { codes[i] = callSaved(env, "POST", "", savedBody(nil)).Code })
	}
	wg.Wait()
	saved := 0
	for _, code := range codes {
		if code == 201 {
			saved++
		} else if code != 409 {
			t.Errorf("동시 저장 = %v", codes)
		}
	}
	if saved != 1 {
		t.Errorf("동시 저장 = %v", codes)
	}

	exec("INSERT INTO saved_searches (name, query, time_range, created_at) SELECT 'n' || i, '', '1h', now() FROM generate_series(1, $1::int - 2) i", metastore.MaxSavedSearches)
	if rec := callSaved(env, "POST", "", savedBody(fields{"name": "더"})); rec.Code != 409 || !strings.Contains(rec.Body.String(), `"code":"saved_search_limit"`) || !strings.Contains(rec.Body.String(), `"max":100`) {
		t.Errorf("상한 = %d %s", rec.Code, rec.Body)
	}
}

var savedCalls = []struct{ method, path, body string }{{"GET", "", ""}, {"POST", "", savedBody(nil)}, {"DELETE", "/" + testID, ""}}

// PostgreSQL이 멈추면 정한 시간에 끝나고, 꺼져 있어도 검색은 된다.
func TestSavedSearchStoreFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := New(slog.New(slog.DiscardHandler), nil, nil, nil, searchFunc(func(context.Context) error { return nil }),
			stubRules{func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }, nil})
		for _, c := range savedCalls {
			start := time.Now()
			rec := callSaved(handler, c.method, c.path, c.body)
			if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"saved_search_store_failed"`) || time.Since(start) != ruleStoreTimeout {
				t.Errorf("%s: %d %s (%s)", c.method, rec.Code, rec.Body, time.Since(start))
			}
		}
	})

	pool, err := database.OpenPostgres(t.Context(), "postgres://someone:secret-value@127.0.0.1:1/secret_db")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	handler := New(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil, searchFunc(func(context.Context) error { return nil }), metastore.New(pool))
	for _, c := range savedCalls {
		if rec := callSaved(handler, c.method, c.path, c.body); rec.Code != 503 || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: %d %s", c.method, rec.Code, rec.Body)
		}
	}
	if rec := postSearch(handler, searchBody(nil)); rec.Code != 200 {
		t.Errorf("검색 = %d %s", rec.Code, rec.Body)
	}
	if got := logs.String(); strings.Contains(got, "secret") || strings.Contains(got, "127.0.0.1") || strings.Contains(got, "category") || !strings.Contains(got, "saved search request failed") {
		t.Errorf("로그 = %s", got)
	}
}
