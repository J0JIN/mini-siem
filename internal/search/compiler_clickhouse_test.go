package search

import (
	"errors"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var testScope = Scope{
	TenantID: "default",
	From:     time.Date(2026, 12, 23, 9, 0, 0, 123_999_999, time.FixedZone("KST", 9*3600)),
	To:       time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
}

var testPage = Page{Size: 100}

const (
	scopeSQL  = "tenant_id = {p0:String} AND timestamp >= {p1:DateTime64(3, 'UTC')} AND timestamp < {p2:DateTime64(3, 'UTC')}"
	attrSQL   = "ifNull(CAST(getSubcolumn(attributes, {p3:String}), 'Nullable(String)'), '')"
	phraseSQL = "hasAllTokens(message, {p3:String}) AND match(lower(message), {p4:String})"
	// 단어 경계
	before = `(^|[^0-9a-z\x{80}-\x{10FFFF}])`
	after  = `($|[^0-9a-z\x{80}-\x{10FFFF}])`
)

func mustParse(t testing.TB, input string) Query {
	t.Helper()
	q, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse(%q): %v", input, err)
	}
	return q
}

func checkParams(t *testing.T, input string, got map[string]string, extra ...string) {
	t.Helper()
	want := map[string]string{"p0": "default", "p1": "2026-12-23 00:00:00.123", "p2": "2026-12-23 01:00:00.000"}
	for i, v := range extra {
		want["p"+string(rune('3'+i))] = v
	}
	if !maps.Equal(got, want) {
		t.Errorf("%q\n got params %q\nwant params %q", input, got, want)
	}
}

func TestCompile(t *testing.T) {
	list := "SELECT " + EventColumns + " FROM events WHERE " + scopeSQL
	const newest = " ORDER BY timestamp DESC, id DESC, source_type, ingested_at LIMIT "
	for _, tc := range []struct {
		input, sql string
		params     []string
	}{
		{"", list + newest + "{p3:UInt64}", []string{"101"}},
		{`source_type=auth severity>=3 "failed password"`,
			list + " AND source_type = {p3:String} AND severity >= {p4:UInt8} AND " +
				strings.NewReplacer("p3", "p5", "p4", "p6").Replace(phraseSQL) + newest + "{p7:UInt64}",
			[]string{"auth", "3", "failed password", before + "failed password" + after, "101"}},
		{"src_ip=10.0.0.8 action=failure",
			list + " AND src_ip = {p3:IPv6} AND action = {p4:String}" + newest + "{p5:UInt64}",
			[]string{"::ffff:10.0.0.8", "failure", "101"}},
		{"category=authentication | stats count by src_ip",
			"SELECT src_ip AS key, count() AS count FROM events WHERE " + scopeSQL +
				" AND category = {p3:String} GROUP BY key ORDER BY count DESC, key ASC LIMIT {p4:UInt64}",
			[]string{"authentication", "100"}},
		{"severity>=4 | sort timestamp desc | limit 50",
			list + " AND severity >= {p3:UInt8}" + newest + "{p4:UInt64}", []string{"4", "50"}},

		{"| sort timestamp asc", list + " ORDER BY timestamp ASC, id ASC, source_type, ingested_at LIMIT {p3:UInt64}", []string{"101"}},
		{"| sort host asc", list + " ORDER BY host ASC, timestamp DESC, id DESC LIMIT {p3:UInt64}", []string{"100"}},
		{"| stats count", "SELECT count() AS count FROM events WHERE " + scopeSQL, nil},
		{"| stats count by attributes.a.b | sort count asc",
			"SELECT " + attrSQL + " AS key, count() AS count FROM events WHERE " + scopeSQL +
				" GROUP BY key ORDER BY count ASC, key ASC LIMIT {p4:UInt64}", []string{"a.b", "100"}},
		{"| stats count by host | sort host desc | limit 7",
			"SELECT host AS key, count() AS count FROM events WHERE " + scopeSQL +
				" GROUP BY key ORDER BY key DESC LIMIT {p3:UInt64}", []string{"7"}},
		{"| stats dc(severity)", "SELECT uniqExact(severity) AS dc FROM events WHERE " + scopeSQL, nil},
		{"| stats dc(src_ip) by username",
			"SELECT username AS key, uniqExact(toUInt128(src_ip)) AS dc FROM events WHERE " + scopeSQL +
				" GROUP BY key ORDER BY dc DESC, key ASC LIMIT {p3:UInt64}", []string{"100"}},
		{"| stats dc(attributes.a.b) by severity | sort dc asc | limit 7",
			"SELECT severity AS key, uniqExactIf(reinterpretAsUInt256(SHA256(" + attrSQL + ")), " + attrSQL + " != '') AS dc FROM events WHERE " + scopeSQL +
				" GROUP BY key ORDER BY dc ASC, key ASC LIMIT {p4:UInt64}", []string{"a.b", "7"}},
	} {
		got, err := Compile(mustParse(t, tc.input), testScope, testPage)
		if err != nil || got.SQL != tc.sql {
			t.Errorf("Compile(%q) error %v\n got %s\nwant %s", tc.input, err, got.SQL, tc.sql)
			continue
		}
		checkParams(t, tc.input, got.Params, tc.params...)
	}
}

func TestCompilePage(t *testing.T) {
	at := Position{Time: time.Date(2026, 12, 23, 0, 30, 0, 5e6, time.UTC), ID: "0197f0a0-0000-7000-8000-000000000001", Skip: 2}
	page := Page{Size: 10, After: &at}
	list := "SELECT " + EventColumns + " FROM events WHERE " + scopeSQL + " AND host = {p3:String} AND timestamp "
	for _, tc := range []struct{ sort, sql string }{
		{"", list + "<= {p4:DateTime64(3, 'UTC')} AND (timestamp < {p4:DateTime64(3, 'UTC')} OR id <= {p5:UUID})" +
			" ORDER BY timestamp DESC, id DESC, source_type, ingested_at LIMIT {p7:UInt64} OFFSET {p6:UInt64}"},
		{" | sort timestamp asc", list + ">= {p4:DateTime64(3, 'UTC')} AND (timestamp > {p4:DateTime64(3, 'UTC')} OR id >= {p5:UUID})" +
			" ORDER BY timestamp ASC, id ASC, source_type, ingested_at LIMIT {p7:UInt64} OFFSET {p6:UInt64}"},
	} {
		got, err := Compile(mustParse(t, "host=a"+tc.sort), testScope, page)
		if err != nil || got.SQL != tc.sql {
			t.Errorf("%q: error %v\n got %s\nwant %s", tc.sort, err, got.SQL, tc.sql)
		}
		checkParams(t, tc.sort, got.Params, "a", "2026-12-23 00:30:00.005", at.ID, "2", "11")
	}
	// 이어 읽을 수 없는 결과에는 위치를 쓸 수 없다.
	for _, q := range []string{"| limit 5", "| sort host asc", "| stats count by host"} {
		if got, err := Compile(mustParse(t, q), testScope, page); !errors.Is(err, errInvalidQuery) {
			t.Errorf("Compile(%q) = %s, %v", q, got.SQL, err)
		}
	}
	for _, size := range []int{0, -1, MaxLimit + 1} {
		if got, err := Compile(Query{}, testScope, Page{Size: size}); !errors.Is(err, errInvalidQuery) {
			t.Errorf("size %d = %s, %v", size, got.SQL, err)
		}
	}
}

func TestCompileFilter(t *testing.T) {
	for _, tc := range []struct {
		input, sql string
		params     []string
	}{
		{"Failed", "hasAllTokens(message, {p3:String})", []string{"Failed"}},
		{"로그인", "hasAllTokens(message, {p3:String})", []string{"로그인"}},
		{"10.0.0.1", phraseSQL, []string{"10.0.0.1", before + `10\.0\.0\.1` + after}},
		{`"실패 "`, phraseSQL, []string{"실패 ", before + "실패 "}},
		{`"[É] RAN"`, phraseSQL, []string{"[É] RAN", `\[É\] ran` + after}},
		{"\"-a\x00B-\"", phraseSQL, []string{"-a\x00B-", `-a\x00b-`}},
		{`message="Failed login"`, "message = {p3:String}", []string{"Failed login"}},
		{"username!=root", "username != {p3:String}", []string{"root"}},
		{`username=""`, "username = {p3:String}", []string{""}},
		{"src_ip!=2001:db8::1", "(src_ip IS NULL OR src_ip != {p3:IPv6})", []string{"2001:db8::1"}},
		{`src_ip=""`, "src_ip IS NULL", nil},
		{`dst_ip!=""`, "dst_ip IS NOT NULL", nil},
		{"tags=vip", "has(tags, {p3:String})", []string{"vip"}},
		{"tags!=vip", "NOT has(tags, {p3:String})", []string{"vip"}},
		{`tags=""`, "empty(tags)", nil},
		{`tags!=""`, "NOT empty(tags)", nil},
		{"attributes.port=443", attrSQL + " = {p4:String}", []string{"port", "443"}},
		{"attributes.port!=443", attrSQL + " != {p4:String}", []string{"port", "443"}},
		{"ingested_at<2026-12-23T00:00:00.5Z", "ingested_at < {p3:DateTime64(3, 'UTC')}", []string{"2026-12-23 00:00:00.500"}},
		{"severity<=2", "severity <= {p3:UInt8}", []string{"2"}},
		{"severity>1", "severity > {p3:UInt8}", []string{"1"}},
		{"id=0197f0a0-0000-7000-8000-000000000001", "id = {p3:UUID}", []string{"0197f0a0-0000-7000-8000-000000000001"}},
		// OR는 괄호로 묶여 tenant와 시간 범위를 벗어나지 않는다.
		{"username=a OR severity>3 Failed", "(username = {p3:String} OR severity > {p4:UInt8} AND match(lower(message), {p5:String}))",
			[]string{"a", "3", before + "failed" + after}},
		{"NOT (src_ip=::1 OR tags!=vip) host=a", "NOT ifNull((src_ip = {p3:IPv6} OR NOT has(tags, {p4:String})), 0) AND host = {p5:String}",
			[]string{"::1", "vip", "a"}},
		{`Failed NOT "a b"`, "hasAllTokens(message, {p3:String}) AND NOT ifNull(match(lower(message), {p4:String}), 0)",
			[]string{"Failed", before + "a b" + after}},
		// 검색어로 시간 범위를 넓힐 수 없다.
		{"timestamp>=1970-01-01T00:00:00Z", "timestamp >= {p3:DateTime64(3, 'UTC')}", []string{"1970-01-01 00:00:00.000"}},
	} {
		got, err := CompileFilter(mustParse(t, tc.input).Filter, testScope)
		if want := scopeSQL + " AND " + tc.sql; err != nil || got.SQL != want {
			t.Errorf("CompileFilter(%q) error %v\n got %s\nwant %s", tc.input, err, got.SQL, want)
			continue
		}
		checkParams(t, tc.input, got.Params, tc.params...)
	}
}

func TestCompileRequiresScope(t *testing.T) {
	for name, change := range map[string]func(*Scope){
		"no tenant":   func(s *Scope) { s.TenantID = "" },
		"no from":     func(s *Scope) { s.From = time.Time{} },
		"no to":       func(s *Scope) { s.To = time.Time{} },
		"reversed":    func(s *Scope) { s.From, s.To = s.To, s.From },
		"empty":       func(s *Scope) { s.To = s.From },
		"below 1ms":   func(s *Scope) { s.From = s.To.Add(time.Nanosecond); s.To = s.To.Add(2 * time.Nanosecond) },
		"far in time": func(s *Scope) { s.To = s.To.AddDate(300, 0, 0) },
	} {
		scope := testScope
		change(&scope)
		for _, q := range []string{"", "| stats count", "| stats count by host"} {
			if got, err := Compile(mustParse(t, q), scope, testPage); err == nil {
				t.Errorf("%s: Compile(%q) = %s", name, q, got.SQL)
			}
		}
		if got, err := CompileFilter(nil, scope); err == nil {
			t.Errorf("%s: CompileFilter = %s", name, got.SQL)
		}
	}
}

// Parse를 거치지 않은 AST의 문자열도 SQL에 들어가지 않는다.
func TestCompileRejectsUnvalidatedQuery(t *testing.T) {
	bad := field("host) OR (1=1")
	host := field("host")
	filter := func(c Condition) Query { return Query{Filter: []Condition{c}, Limit: 1} }
	for name, q := range map[string]Query{
		"field":             filter(Condition{bad, OpEqual, "x"}),
		"tenant field":      filter(Condition{field("tenant_id"), OpEqual, "x"}),
		"path":              filter(Condition{attr("a.:`String`"), OpEqual, "x"}),
		"path on column":    filter(Condition{Field{"host", "x"}, OpEqual, "x"}),
		"no path":           filter(Condition{field("attributes"), OpEqual, "x"}),
		"operator":          filter(Condition{host, "= '' OR 1 =", "x"}),
		"operator on range": filter(Condition{field("severity"), "= 0 OR 1 =", uint8(1)}),
		"range on string":   filter(Condition{host, OpGreater, "x"}),
		"value type":        filter(Condition{field("severity"), OpEqual, "1 OR 1=1"}),
		"ip as string":      filter(Condition{field("src_ip"), OpEqual, "::1"}),
		"ip on string":      filter(Condition{host, OpEqual, netip.IPv6Loopback()}),
		"nil value":         filter(Condition{host, OpEqual, nil}),
		"text on host":      filter(Condition{host, OpText, "x"}),
		"text no token":     filter(text("--")),
		"in or":             filter(Condition{Op: OpOr, Value: [][]Condition{{text("a")}, {{bad, OpEqual, "x"}}}}),
		"in not":            filter(Condition{Op: OpNot, Value: []Condition{{bad, OpEqual, "x"}}}),
		"empty or":          filter(Condition{Op: OpOr, Value: [][]Condition{}}),
		"empty alternative": filter(Condition{Op: OpOr, Value: [][]Condition{{text("a")}, {}}}),
		"empty not":         filter(Condition{Op: OpNot}),
		"many in not":       filter(Condition{Op: OpNot, Value: slices.Repeat([]Condition{text("a")}, MaxConditions+1)}),
		"group":             {Stats: &Stats{By: &bad}, Limit: 1},
		"distinct":          {Stats: &Stats{Distinct: &bad}},
		"distinct by":       {Stats: &Stats{By: &host, Distinct: &bad}, Limit: 1},
		"distinct sort":     {Stats: &Stats{By: &host, Distinct: &host}, Sort: &Sort{Field: countField}, Limit: 1},
		"sort":              {Sort: &Sort{Field: bad}, Limit: 1},
		"sort after stats":  {Stats: &Stats{By: &host}, Sort: &Sort{Field: field("action")}, Limit: 1},
		"no limit":          {},
		"large limit":       {Limit: MaxLimit + 1},
		"many conditions":   {Filter: make([]Condition, MaxConditions+1), Limit: 1},
	} {
		if got, err := Compile(q, testScope, Page{}); !errors.Is(err, errInvalidQuery) {
			t.Errorf("%s: got %s, %v", name, got.SQL, err)
		}
	}
}

var hostile = []string{
	`' OR 1=1 --`, `x'); DROP TABLE events; --`, `\' OR 1=1 #`, `{p0:String}`, `? $1 @p0`, "`tenant_id`", "a\x00\n\t/* */", `"; SELECT 1`,
}

// 값만 바꾸면 SQL은 한 글자도 바뀌지 않고, 값은 원문 그대로 Params에만 나타난다.
func TestValuesStayOutOfSQL(t *testing.T) {
	quote := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	for _, prefix := range []string{"", "message=", "host=", "username!=", "tags=", "tags!=", "attributes.a="} {
		base, err := Compile(mustParse(t, prefix+`"a b"`), testScope, testPage)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range hostile {
			got, err := Compile(mustParse(t, prefix+quote(value)), testScope, testPage)
			if err != nil {
				t.Fatal(err)
			}
			if got.SQL != base.SQL {
				t.Errorf("%s%q changed the SQL:\n%s\n%s", prefix, value, got.SQL, base.SQL)
			}
			found := false
			for _, p := range got.Params {
				found = found || p == value
			}
			if !found {
				t.Errorf("%s%q is not in params %q", prefix, value, got.Params)
			}
		}
	}

	scope := testScope
	scope.TenantID = hostile[0]
	got, err := CompileFilter(nil, scope)
	if err != nil || got.SQL != scopeSQL || got.Params["p0"] != hostile[0] {
		t.Errorf("tenant: %+v, %v", got, err)
	}
	a, _ := Compile(mustParse(t, "attributes.a=1 | stats count by attributes.a"), testScope, testPage)
	b, _ := Compile(mustParse(t, "attributes.events=1 | stats count by attributes.events"), testScope, testPage)
	if a.SQL == "" || a.SQL != b.SQL {
		t.Errorf("the attribute path changed the SQL:\n%s\n%s", a.SQL, b.SQL)
	}
}

var (
	placeholder = regexp.MustCompile(`\{(p\d+):(String|UInt8|UInt64|UUID|IPv6|DateTime64\(3, 'UTC'\))\}`)
	// 컴파일러가 쓰는 단어의 전부다. 문자열 상수는 CAST의 타입과 빈 문자열뿐이다.
	allowedSQL = regexp.MustCompile(`^(?:'Nullable\(String\)'|''|[ (),]|!=|>=|<=|[=<>]|\b0\b|\b(?:` +
		`SELECT|AS|FROM|events|WHERE|AND|OR|NOT|IS|NULL|GROUP|ORDER|BY|ASC|DESC|LIMIT|key|count|dc|` +
		`uniqExact|uniqExactIf|toUInt128|reinterpretAsUInt256|SHA256|` +
		`toString|hasAllTokens|match|lower|has|empty|ifNull|CAST|getSubcolumn|tenant_id|` +
		strings.ReplaceAll(fieldNames, ", ", "|") + `)\b)*$`)
)

// topLevelOr는 괄호 밖의 OR를 찾는다. 있으면 tenant와 시간 범위를 벗어난다.
func topLevelOr(sql string) bool {
	depth := 0
	for i, r := range sql {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth == 0 && strings.HasPrefix(sql[i:], " OR "):
			return true
		}
	}
	return false
}

func FuzzParseAndCompile(f *testing.F) {
	for _, s := range []string{
		"", `source_type=auth severity>=3 "failed password"`, "src_ip=10.0.0.8 action=failure",
		"category=authentication | stats count by src_ip", "severity>=4 | sort timestamp desc | limit 50",
		`src_ip!=::1 AND dst_ip="" tags!=a attributes.a.b="\"\\" | stats count by attributes.a | sort count asc`,
		"timestamp<2026-12-23T00:00:00Z id!=0197f0a0-0000-7000-8000-000000000001", "한글 “x” \\ \" | |",
		"a | stats dc(src_ip) by attributes.a | sort dc asc", "(b) | stats dc ( attributes.a )by host", "| stats dc(host",
		`a OR NOT (b "c d" OR src_ip=::1) | stats count`, "NOT(a)or((b))", "a OR (", "NOT NOT ) (",
	} {
		f.Add(s)
	}
	for _, s := range hostile {
		f.Add(s)
		f.Add(`host="` + s + `"`)
	}
	f.Fuzz(func(t *testing.T, input string) {
		q, err := Parse(input)
		if err != nil {
			var syntax *SyntaxError
			if !errors.As(err, &syntax) || syntax.Position < 1 || syntax.Position > len(input)+1 || syntax.Message == "" {
				t.Fatalf("Parse(%q) = %#v", input, err)
			}
			if syntax.Message == "the query cannot be parsed" {
				t.Fatalf("Parse(%q) has no reason", input)
			}
			return
		}
		got, err := Compile(q, testScope, testPage)
		if err != nil {
			t.Fatalf("Compile(%q): %v", input, err)
		}
		if !strings.Contains(got.SQL, " FROM events WHERE "+scopeSQL) || topLevelOr(got.SQL) || got.Params["p0"] != "default" {
			t.Fatalf("Compile(%q) lost the scope: %s", input, got.SQL)
		}
		used := map[string]bool{}
		for _, m := range placeholder.FindAllStringSubmatch(got.SQL, -1) {
			used[m[1]] = true
		}
		for name := range got.Params {
			if !used[name] {
				t.Fatalf("Compile(%q) does not use %s: %s", input, name, got.SQL)
			}
			delete(used, name)
		}
		if len(used) > 0 || !allowedSQL.MatchString(placeholder.ReplaceAllString(got.SQL, "")) {
			t.Fatalf("Compile(%q) has unexpected SQL (unbound %v): %s", input, used, got.SQL)
		}
	})
}
