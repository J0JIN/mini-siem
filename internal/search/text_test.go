package search

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/clickhousetest"
	migrations "minisiem/migrations/clickhouse"
)

var (
	// 검색식의 최대 길이를 채우는 문구
	longPhrase = strings.Repeat("a.", MaxQueryBytes/2-1)

	textMessages = []string{
		"host ip-10-0-0-1 connected to 10.0.0.12",
		"login-failed; relogin failed",
		"sshd 10.0.0.1:22 accepted",
		"Login Failed for root",
		"사용자 로그인 실패",
		`ran C:\Temp\a.exe`,
		"[x] ran",
		"line one\nline two",
		"nul a\x00b",
		"b -a",
		"long " + longPhrase,
	}

	textCases = []struct {
		query string
		want  []string
	}{
		// 문구와 단어 경계가 서로 다른 위치에서 맞는 이벤트는 찾지 않는다.
		{"10.0.0.1", []string{"sshd 10.0.0.1:22 accepted"}},
		{`"login failed"`, []string{"Login Failed for root"}},

		{"10.0.0.1:22", []string{"sshd 10.0.0.1:22 accepted"}},
		{"failed", []string{"login-failed; relogin failed", "Login Failed for root"}},
		{"Failed", []string{"login-failed; relogin failed", "Login Failed for root"}},
		{`"로그인 실패"`, []string{"사용자 로그인 실패"}},
		{`"그인 실패"`, nil},
		{`"c:\\temp\\A.exe"`, []string{`ran C:\Temp\a.exe`}},
		{`"[X] RAN"`, []string{"[x] ran"}},
		{`"(x) ran"`, nil},
		{"\"one\nline\"", []string{"line one\nline two"}},
		{"\"a\x00b\"", []string{"nul a\x00b"}},
		{"\"-a\x00b-\"", nil},
		{`"` + longPhrase + `"`, []string{"long " + longPhrase}},
	}
)

// Go의 정규식은 RE2와 문법이 같아 DB 없이도 문구 판정을 확인할 수 있다.
func TestPhrasePattern(t *testing.T) {
	for _, tc := range textCases {
		text := mustParse(t, tc.query).Filter[0].Value.(string)
		if !strings.ContainsFunc(text, func(r rune) bool { return !isTokenRune(r) }) {
			continue
		}
		re := regexp.MustCompile(phrasePattern(text))
		var got []string
		for _, m := range textMessages {
			if re.MatchString(lowerASCII(m)) {
				got = append(got, m)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%.40q: got %.80q, want %.80q", tc.query, got, tc.want)
		}
	}
}

func TestTextSearchOnClickHouse(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	batch, err := conn.PrepareBatch(ctx, "INSERT INTO events (tenant_id, timestamp, message)")
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	for _, m := range textMessages {
		if err := batch.Append("default", now, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	scope := Scope{TenantID: "default", From: now.Add(-time.Minute), To: now.Add(time.Minute)}
	args := func(params map[string]string) (args []any) {
		for name, value := range params {
			args = append(args, clickhouse.Named(name, value))
		}
		return args
	}
	check := func(query, settings string, want []string) {
		t.Helper()
		filter, err := CompileFilter(mustParse(t, query).Filter, scope)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		if err := conn.QueryRow(ctx, "SELECT groupArray(message) FROM events WHERE "+filter.SQL+settings, args(filter.Params)...).Scan(&got); err != nil {
			t.Errorf("%.40q: %v", query, err)
			return
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
			t.Errorf("%.40q%s: got %.80q, want %.80q", query, settings, got, want)
		}
	}
	for _, tc := range textCases {
		check(tc.query, "", tc.want)
		if tc.query == `"`+longPhrase+`"` {
			continue // 더 쓸 자리가 없다.
		}
		// OR와 NOT 안에서는 text index를 쓰지 않아도 결과가 같다.
		others := slices.DeleteFunc(slices.Clone(textMessages), func(m string) bool { return slices.Contains(tc.want, m) })
		for _, settings := range []string{"", " SETTINGS use_skip_indexes = 0"} {
			check("("+tc.query+") OR host=none", settings, tc.want)
			check("NOT "+tc.query, settings, others)
		}
	}

	// 단어와 문구 모두 text index로 읽을 범위를 줄인다.
	for _, query := range []string{"failed", `"login failed"`, `"login failed" | sort host asc`, "failed | stats count by host",
		`(failed) NOT accepted (root OR "login failed")`} {
		stmt, err := Compile(mustParse(t, query), scope, testPage)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := conn.Query(ctx, "EXPLAIN indexes = 1 "+stmt.SQL, args(stmt.Params)...)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Err(); err != nil || !strings.Contains(plan.String(), "message_text") {
			t.Errorf("%s: %v\n%s", query, err, plan.String())
		}
	}
}
