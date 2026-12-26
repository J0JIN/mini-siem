package main

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"minisiem/internal/auth"
	"minisiem/internal/metastore"
	"minisiem/internal/postgrestest"
	pgschema "minisiem/migrations/postgres"
)

// piped는 text를 파이프로 넘긴 표준 입력이다.
func piped(t *testing.T, text string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	go func() { _, _ = w.WriteString(text); w.Close() }()
	return r
}

func TestAdmin(t *testing.T) {
	pool := postgrestest.Open(t)
	if _, err := pgschema.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	store := metastore.New(pool)
	var all strings.Builder // 토큰을 뺀 모든 출력과 오류
	try := func(input string, args ...string) (string, error) {
		t.Helper()
		var out, notes strings.Builder
		err := run(args, piped(t, input), &out, &notes, store)
		all.WriteString(notes.String())
		if err != nil {
			all.WriteString(err.Error())
		}
		return out.String(), err
	}
	ok := func(input string, args ...string) string {
		t.Helper()
		out, err := try(input, args...)
		if err != nil {
			t.Fatalf("%v: %v", args[:2], err)
		}
		return out
	}
	matches := func(password string) bool {
		t.Helper()
		p, err := store.UserPassword(t.Context(), "analyst")
		if err != nil {
			t.Fatal(err)
		}
		return p.Matches(password)
	}

	// 끝의 줄바꿈은 셸이 붙인 것이고 앞뒤의 공백은 비밀번호다.
	if out := ok(" first secret-value \n", "user", "create", "analyst"); out != "" || !matches(" first secret-value ") {
		t.Errorf("출력 %q", out)
	}
	ok("second secret-value\r\n", "user", "password", "analyst")
	if !matches("second secret-value") || matches(" first secret-value ") {
		t.Error("비밀번호가 바뀌지 않았다")
	}
	// Windows PowerShell 5.1은 $OutputEncoding이 UTF-8이면 파이프의 맨 앞에 BOM을 붙인다.
	ok("\uFEFFthird secret-value\r\n", "user", "password", "analyst")
	if !matches("third secret-value") {
		t.Error("BOM이 비밀번호에 들어갔다")
	}
	ok("", "user", "disable", "analyst")
	if _, err := store.UserPassword(t.Context(), "analyst"); !errors.Is(err, metastore.ErrNotFound) {
		t.Errorf("끈 계정 = %v", err)
	}

	token := strings.TrimSuffix(ok("", "token", "create", "web"), "\n")
	if err := store.CheckIngestToken(t.Context(), auth.Digest(token)); err != nil || len(token) < 26 {
		t.Errorf("토큰 %d자, %v", len(token), err)
	}
	ok("", "token", "disable", "web")
	if err := store.CheckIngestToken(t.Context(), auth.Digest(token)); !errors.Is(err, metastore.ErrNotFound) {
		t.Errorf("끈 토큰 = %v", err)
	}

	// 감사 로그. 최근 것부터이고, 비밀번호를 바꾼 사람은 _admin이다.
	lines := func(args ...string) []string {
		t.Helper()
		out := ok("", append([]string{"audit"}, args...)...)
		all.WriteString(out)
		return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	}
	var actions []string
	for _, line := range lines() {
		fields := strings.SplitN(line, " ", 5)
		at, err := time.Parse(time.RFC3339, fields[0])
		if err != nil || time.Since(at).Abs() > time.Hour || fields[1] != "_admin" || fields[4] != "{}" {
			t.Errorf("줄 = %q", line)
		}
		actions = append(actions, fields[2]+" "+fields[3])
	}
	if want := []string{"token.disable web", "token.create web", "user.disable analyst", "user.password analyst", "user.password analyst", "user.create analyst"}; !slices.Equal(actions, want) {
		t.Errorf("기록 = %q, want %q", actions, want)
	}
	// 값에 줄바꿈, 터미널 제어 문자(C0, C1, DEL), 방향을 바꾸는 문자가 있어도 한 줄이고 화면을 바꾸지 못한다.
	const evil = "한글 \"a\\\n2026-01-01T00:00:00Z kim login - {}\r\x1b[2J\x7f\u009b1A\u202e\u2028\U000e0041"
	if _, err := pool.Exec(t.Context(), "INSERT INTO audit_log (at, actor, action, target, detail) VALUES ('2026-01-02 03:04:05.6Z', $1, 'login', $1, jsonb_build_object('name', $2::text))",
		"\x1b]0;x\a\n", evil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "INSERT INTO audit_log (at, actor, action, target, detail) SELECT '2026-01-02 03:04:05Z', NULL, 'login.failed', '', '{}' FROM generate_series(1, 120)"); err != nil {
		t.Fatal(err)
	}
	got := lines("-to", "2026-01-02T12:04:06+09:00", "-limit", "1")
	const prefix = `2026-01-02T03:04:05.600000Z \u001b]0;x\u0007\u000a login \u001b]0;x\u0007\u000a `
	var detail map[string]string
	if len(got) != 1 || !strings.HasPrefix(got[0], prefix) || !strings.Contains(got[0], "한글") || strings.ContainsFunc(got[0], func(r rune) bool { return !unicode.IsPrint(r) }) {
		t.Fatalf("줄 = %q", got)
	}
	if err := json.Unmarshal([]byte(got[0][len(prefix):]), &detail); err != nil || detail["name"] != evil {
		t.Errorf("내용 = %q, %v", detail, err)
	}
	if got := lines("-from", "2026-01-02T03:04:05Z", "-to", "2026-01-02T03:04:05.6Z"); len(got) != 100 || got[0] != "2026-01-02T03:04:05.000000Z - login.failed - {}" || !strings.Contains(all.String(), "최근 100건만") {
		t.Errorf("기본 건수 %d, %q", len(got), got[0])
	}
	if got := lines("-user", "analyst"); got[0] != "" || !strings.Contains(all.String(), "없습니다") {
		t.Errorf("다른 사람 = %q", got)
	}
	for _, args := range [][]string{
		{"-from", "secret-value"}, {"-limit", "0"}, {"-limit", "1001"}, {"-secret-value"}, {"secret-value"}, {"-h"},
		{"-user", ""}, {"-user="}, // 셸 변수가 비었을 때 모든 사람의 기록을 보이지 않는다.
	} {
		if _, err := try("", append([]string{"audit"}, args...)...); !errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}

	for _, args := range [][]string{
		{}, {"user"}, {"user", "create"}, {"user", "create", "x", "secret-value-in-args"}, {"user", "delete", "secret-value"}, {"token", "password", "web"},
	} {
		if _, err := try("a long secret-value", args...); !errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	for name, args := range map[string][]string{
		"짧은 비밀번호": {"secret-value", "user", "create", "b"}, "BOM을 빼면 14자": {"\uFEFFsecret-value-1", "user", "create", "b"}, "빈 비밀번호": {"", "user", "create", "b"}, "두 줄": {"secret-value\nsecret-value", "user", "create", "b"},
		"있는 계정": {"a long secret-value", "user", "create", "analyst"}, "없는 계정": {"a long secret-value", "user", "password", "secret-value"},
		"잘못된 이름": {"a long secret-value", "user", "create", "Secret-Value"}, "없는 계정 끄기": {"", "user", "disable", "secret-value"},
		"있는 토큰": {"", "token", "create", "web"}, "없는 토큰": {"", "token", "disable", "secret-value"},
	} {
		if out, err := try(args[0], args[1:]...); err == nil || errors.Is(err, errUsage) || out != "" {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
	// 터미널이나 입력이 없는 경우
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if err := run([]string{"user", "create", "b"}, null, &all, &all, store); err == nil || !strings.Contains(err.Error(), "파이프") {
		t.Errorf("파이프가 아닌 입력: %v", err)
	}
	if got := strings.ToLower(all.String()); strings.Contains(got, "secret-value") || strings.Contains(got, strings.ToLower(token)) {
		t.Errorf("비밀 값이 남았다: %s", all.String())
	}
}
