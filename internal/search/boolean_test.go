package search

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"minisiem/internal/clickhousetest"
	migrations "minisiem/migrations/clickhouse"
)

// booleanEvent는 검색 결과를 Go로 직접 구할 때 쓰는 이벤트다.
type booleanEvent struct {
	id, host, message, srcIP string
	severity                 uint8
	at                       time.Time
	tags                     []string
	port                     string
}

func (e booleanEvent) word(word string) bool {
	return slices.Contains(regexp.MustCompile(`[^0-9a-z\x{80}-\x{10FFFF}]+`).Split(strings.ToLower(e.message), -1), word)
}

// atom은 조건 하나와 그 뜻이다.
type atom struct {
	query string
	match func(booleanEvent) bool
}

var booleanBase = time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)

func booleanEvents() (events []booleanEvent) {
	messages := []string{"Login Failed for root", "login-failed; relogin failed", "access DENIED", "사용자 로그인 실패", "failedx denied-", "", "ok OR not"}
	for i := range 84 {
		events = append(events, booleanEvent{
			id: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), at: booleanBase.Add(time.Duration(i%6) * time.Second),
			host: []string{"", "a", "B"}[i%3], message: messages[i%7], srcIP: []string{"", "10.0.0.8", "2001:db8::1", ""}[i%4],
			severity: uint8(i%5 + 1), tags: [][]string{nil, {"vip"}, {"vip", "x"}}[i/3%3], port: []string{"", "443", "80"}[i/7%3],
		})
	}
	return events
}

// atoms는 모든 종류의 필드와 연산자를 담는다.
func atoms() []atom {
	at := booleanBase.Add(3 * time.Second)
	list := []atom{
		{"failed", func(e booleanEvent) bool { return e.word("failed") }},
		{"FAILED", func(e booleanEvent) bool { return e.word("failed") }},
		{"Denied", func(e booleanEvent) bool { return e.word("denied") }},
		{"로그인", func(e booleanEvent) bool { return e.word("로그인") }},
		{`"or"`, func(e booleanEvent) bool { return e.word("or") }},
		{`"login FAILED"`, func(e booleanEvent) bool { return strings.HasPrefix(e.message, "Login Failed") }},
		{`"-failed;"`, func(e booleanEvent) bool { return strings.Contains(e.message, "-failed;") }},
		{`message="access DENIED"`, func(e booleanEvent) bool { return e.message == "access DENIED" }},
		{`message!="access DENIED"`, func(e booleanEvent) bool { return e.message != "access DENIED" }},
		{"id=00000000-0000-4000-8000-000000000007", func(e booleanEvent) bool { return strings.HasSuffix(e.id, "-000000000007") }},
		{"id!=00000000-0000-4000-8000-000000000007", func(e booleanEvent) bool { return !strings.HasSuffix(e.id, "-000000000007") }},
		{"host=a", func(e booleanEvent) bool { return e.host == "a" }},
		{"host!=a", func(e booleanEvent) bool { return e.host != "a" }},
		{`host=""`, func(e booleanEvent) bool { return e.host == "" }},
		{`host!=""`, func(e booleanEvent) bool { return e.host != "" }},
		{"src_ip=10.0.0.8", func(e booleanEvent) bool { return e.srcIP == "10.0.0.8" }},
		{"src_ip!=10.0.0.8", func(e booleanEvent) bool { return e.srcIP != "10.0.0.8" }},
		{`src_ip=""`, func(e booleanEvent) bool { return e.srcIP == "" }},
		{`src_ip!=""`, func(e booleanEvent) bool { return e.srcIP != "" }},
		{"dst_ip=::1", func(e booleanEvent) bool { return false }}, // 모든 이벤트에 값이 없다.
		{"tags=vip", func(e booleanEvent) bool { return len(e.tags) > 0 }},
		{"tags!=x", func(e booleanEvent) bool { return len(e.tags) < 2 }},
		{`tags=""`, func(e booleanEvent) bool { return len(e.tags) == 0 }},
		{`tags!=""`, func(e booleanEvent) bool { return len(e.tags) > 0 }},
		{"attributes.port=443", func(e booleanEvent) bool { return e.port == "443" }},
		{"attributes.port!=443", func(e booleanEvent) bool { return e.port != "443" }},
		{`attributes.port=""`, func(e booleanEvent) bool { return e.port == "" }},
		{`attributes.port!=""`, func(e booleanEvent) bool { return e.port != "" }},
	}
	for op, match := range map[string]func(int) bool{
		"=": func(c int) bool { return c == 0 }, "!=": func(c int) bool { return c != 0 }, ">": func(c int) bool { return c > 0 },
		">=": func(c int) bool { return c >= 0 }, "<": func(c int) bool { return c < 0 }, "<=": func(c int) bool { return c <= 0 },
	} {
		list = append(list,
			atom{"severity" + op + "3", func(e booleanEvent) bool { return match(int(e.severity) - 3) }},
			atom{"timestamp" + op + at.Format(time.RFC3339), func(e booleanEvent) bool { return match(e.at.Compare(at)) }},
			atom{"ingested_at" + op + at.Format(time.RFC3339), func(e booleanEvent) bool { return match(e.at.Compare(at)) }})
	}
	slices.SortFunc(list, func(a, b atom) int { return strings.Compare(a.query, b.query) }) // 고정한 seed로 같은 식을 만든다.
	return list
}

// openBoolean은 병합하지 않은 part 세 개에 이벤트를 나눠 넣는다. 하나에는 text index가 없다.
// 같은 이벤트를 다른 tenant와 조회 기간 밖에도 넣어, 조건이 범위를 벗어나면 건수가 늘어난다.
func openBoolean(t *testing.T) (driver.Conn, context.Context, []booleanEvent) {
	t.Helper()
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	clickhousetest.Exec(t, ctx, conn, "SYSTEM STOP MERGES events")
	events := booleanEvents()
	for part := range 3 {
		insert := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"materialize_skip_indexes_on_insert": min(part, 1)}))
		batch, err := conn.PrepareBatch(insert, "INSERT INTO events (id, tenant_id, timestamp, ingested_at, source_type, host, severity, message, src_ip, tags, attributes)")
		if err != nil {
			t.Fatal(err)
		}
		defer batch.Close()
		for i := part; i < len(events); i += 3 {
			e := events[i]
			var ip any
			if e.srcIP != "" {
				ip = e.srcIP
			}
			attributes := "{}"
			if e.port != "" {
				attributes = `{"port":` + e.port + `}`
			}
			for _, copy := range []struct {
				tenant string
				at     time.Time
			}{{"default", e.at}, {"other", e.at}, {"default", e.at.Add(-time.Minute)}, {"default", e.at.Add(time.Minute)}} {
				if err := batch.Append(e.id, copy.tenant, copy.at, e.at, "auth", e.host, e.severity, e.message, ip, e.tags, attributes); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	return conn, ctx, events
}

// countQuery는 text index를 쓸 때와, 맨 위에 단어 검색이 없으면 쓰지 않을 때의 건수가 want인지 확인한다.
func countQuery(t *testing.T, ctx context.Context, conn driver.Conn, query string, want int) {
	t.Helper()
	filter := mustParse(t, query).Filter
	stmt, err := CompileFilter(filter, Scope{TenantID: "default", From: booleanBase, To: booleanBase.Add(time.Minute)})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var args []any
	for name, value := range stmt.Params {
		args = append(args, clickhouse.Named(name, value))
	}
	for _, skip := range []int{1, 0} {
		if skip == 0 && slices.ContainsFunc(filter, func(c Condition) bool { return c.Op == OpText }) {
			continue
		}
		var got uint64
		settings := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"use_skip_indexes": skip, "max_parser_depth": 500}))
		if err := conn.QueryRow(settings, "SELECT count() FROM events WHERE "+stmt.SQL, args...).Scan(&got); err != nil || got != uint64(want) {
			t.Errorf("%.300s (use_skip_indexes %d) = %d, %v, want %d", query, skip, got, err, want)
		}
	}
}

// x와 NOT x는 모든 필드와 연산자에서 겹치지 않고 전체를 이룬다.
func TestNotIsComplement(t *testing.T) {
	t.Parallel()
	conn, ctx, events := openBoolean(t)
	for _, a := range atoms() {
		want := 0
		for _, e := range events {
			if a.match(e) {
				want++
			}
		}
		none := " id=ffffffff-ffff-4fff-8fff-ffffffffffff"
		countQuery(t, ctx, conn, a.query, want)
		countQuery(t, ctx, conn, "NOT "+a.query, len(events)-want)
		countQuery(t, ctx, conn, "NOT (NOT "+a.query+")", want)
		countQuery(t, ctx, conn, a.query+" OR"+none, want)
		countQuery(t, ctx, conn, "NOT ("+a.query+none+")", len(events))
	}
}

// expression은 무작위 검색식과, 파서를 거치지 않고 구한 뜻이다. level은 식을 괄호 없이 쓸 수 있는 우선순위다.
func expression(r *rand.Rand, atoms []atom, depth, level int) (string, func(booleanEvent) bool) {
	kind := r.IntN(4)
	if depth == 0 || kind == 3 {
		a := atoms[r.IntN(len(atoms))]
		return a.query, a.match
	}
	var query string
	var match func(booleanEvent) bool
	if kind == 2 {
		inner, m := expression(r, atoms, depth-1, 2)
		query, match = []string{"NOT ", "not "}[r.IntN(2)]+inner, func(e booleanEvent) bool { return !m(e) }
	} else {
		var all []func(booleanEvent) bool
		for i := range 2 + r.IntN(2) {
			inner, m := expression(r, atoms, depth-1, kind)
			if i > 0 {
				query += [][]string{{" OR ", " or "}, {" ", " AND "}}[kind][r.IntN(2)]
			}
			query += inner
			all = append(all, m)
		}
		match = func(e booleanEvent) bool {
			// OR는 맞는 것이, AND는 맞지 않는 것이 하나라도 있는지 찾는다.
			return slices.ContainsFunc(all, func(m func(booleanEvent) bool) bool { return m(e) == (kind == 0) }) == (kind == 0)
		}
	}
	if kind < level || r.IntN(4) == 0 {
		query = "(" + query + ")"
	}
	return query, match
}

// 무작위로 만든 식의 건수가 Go로 계산한 것과 같다.
func TestRandomExpressions(t *testing.T) {
	t.Parallel()
	conn, ctx, events := openBoolean(t)
	r, list := rand.New(rand.NewPCG(3, 1)), atoms()
	partial := 0
	for range 200 {
		query, match := expression(r, list, 3, 0)
		want := 0
		for _, e := range events {
			if match(e) {
				want++
			}
		}
		if want > 0 && want < len(events) {
			partial++
		}
		countQuery(t, ctx, conn, query, want)
	}
	if partial < 100 {
		t.Errorf("일부만 맞는 식이 %d개뿐이다", partial)
	}
}

// 한도까지 채운 식도 서버의 한도에 걸리지 않는다. countQuery는 max_parser_depth를 기본값의 절반으로 낮춘다.
func TestLargestExpressions(t *testing.T) {
	conn, ctx, events := openBoolean(t)
	repeat := func(n int, separator, format string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = strings.ReplaceAll(format, "#", fmt.Sprint(i))
		}
		return strings.Join(parts, separator)
	}
	without := 0 // IP가 10.0.0.8이 아닌 이벤트
	for _, e := range events {
		if e.srcIP != "10.0.0.8" {
			without++
		}
	}
	for query, want := range map[string]int{
		strings.Repeat("(", MaxDepth) + "src_ip!=10.0.0.8" + strings.Repeat(")", MaxDepth):                without,
		strings.Repeat("NOT (host=z OR ", MaxDepth) + "src_ip!=10.0.0.8" + strings.Repeat(")", MaxDepth):  without,
		strings.Repeat("NOT (NOT host=z ", MaxDepth) + "src_ip!=10.0.0.8" + strings.Repeat(")", MaxDepth): without,
		strings.Repeat("NOT ", 1001) + "src_ip=10.0.0.8":                                                  without,
		repeat(MaxConditions, " OR ", `"no such phrase #"`):                                               0,
		repeat(MaxConditions, " ", `NOT "no such phrase #"`):                                              len(events),
		repeat(MaxConditions, " OR ", `"`+strings.Repeat("(", 70)+`#"`):                                   0,
		`NOT "` + strings.Repeat("a.", 2040) + `"`:                                                        len(events),
	} {
		countQuery(t, ctx, conn, query, want)
	}
}
