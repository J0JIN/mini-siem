package search

import (
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func field(name string) Field { return Field{Name: name} }
func attr(path string) Field  { return Field{"attributes", path} }

func text(s string) Condition { return Condition{field("message"), OpText, s} }

func TestParse(t *testing.T) {
	list := func(filter ...Condition) Query { return Query{Filter: filter} }
	at := time.Date(2026, 12, 23, 0, 30, 0, 5e6, time.UTC)
	srcIP := field("src_ip")
	path := attr("http.user-agent")

	for input, want := range map[string]Query{
		// 명세 6.2의 예제
		`source_type=auth severity>=3 "failed password"`: list(
			Condition{field("source_type"), OpEqual, "auth"},
			Condition{field("severity"), OpGreaterEqual, uint8(3)},
			text("failed password")),
		`src_ip=10.0.0.8 action=failure`: list(
			Condition{srcIP, OpEqual, netip.MustParseAddr("10.0.0.8")},
			Condition{field("action"), OpEqual, "failure"}),
		`category=authentication | stats count by src_ip`: {
			Filter: []Condition{{field("category"), OpEqual, "authentication"}}, Stats: &Stats{By: &srcIP}},
		`severity>=4 | sort timestamp desc | limit 50`: {
			Filter: []Condition{{field("severity"), OpGreaterEqual, uint8(4)}}, Sort: &Sort{field("timestamp"), true}, Limit: 50},

		"":                                         list(),
		" \t\n\u3000":                              list(),
		`failed AND 로그인 and x`:                     list(text("failed"), text("로그인"), text("x")),
		`"and" "OR" action="or" username="NOT"`:    list(text("and"), text("OR"), Condition{field("action"), OpEqual, "or"}, Condition{field("username"), OpEqual, "NOT"}),
		`10.0.0.8 user:alice C:/tmp`:               list(text("10.0.0.8"), text("user:alice"), text("C:/tmp")),
		"\"a\u200bb\"":                             list(text("a\u200bb")),
		`"say \"hi\" C:\\tmp | x=(1)"`:             list(text(`say "hi" C:\tmp | x=(1)`)),
		`severity > 1 severity<5`:                  list(Condition{field("severity"), OpGreater, uint8(1)}, Condition{field("severity"), OpLess, uint8(5)}),
		`severity<=5 severity!=2`:                  list(Condition{field("severity"), OpLessEqual, uint8(5)}, Condition{field("severity"), OpNotEqual, uint8(2)}),
		`timestamp>=2026-12-23T09:30:00.005+09:00`: list(Condition{field("timestamp"), OpGreaterEqual, at}),
		`src_ip!=::ffff:10.0.0.8 dst_ip=2001:DB8::1`: list(
			Condition{srcIP, OpNotEqual, netip.MustParseAddr("10.0.0.8")},
			Condition{field("dst_ip"), OpEqual, netip.MustParseAddr("2001:db8::1")}),
		`src_ip="" username!="" tags=vip`: list(Condition{srcIP, OpEqual, netip.Addr{}},
			Condition{field("username"), OpNotEqual, ""}, Condition{field("tags"), OpEqual, "vip"}),
		`id=0197F0A0-0000-7000-8000-00000000000A`: list(Condition{field("id"), OpEqual, "0197f0a0-0000-7000-8000-00000000000a"}),
		`attributes.http.user-agent="a b" attributes.사용자!=x`: list(
			Condition{path, OpEqual, "a b"}, Condition{attr("사용자"), OpNotEqual, "x"}),

		`| stats count`: {Stats: &Stats{}},
		`| STATS Count BY attributes.http.user-agent | Sort count ASC | LIMIT 1000`: {
			Stats: &Stats{By: &path}, Sort: &Sort{countField, false}, Limit: MaxLimit},
		`| stats count by src_ip | sort src_ip desc`: {Stats: &Stats{By: &srcIP}, Sort: &Sort{srcIP, true}},
		`| limit 1`:          {Limit: 1},
		`| stats dc(src_ip)`: {Stats: &Stats{Distinct: &srcIP}},
		`(a) | STATS Dc ( attributes.http.user-agent )by src_ip | sort dc asc | limit 5`: {Filter: []Condition{text("a")},
			Stats: &Stats{By: &srcIP, Distinct: &path}, Sort: &Sort{distinctField, false}, Limit: 5},
		`| stats dc(src_ip) by src_ip | sort src_ip desc`: {Stats: &Stats{By: &srcIP, Distinct: &srcIP}, Sort: &Sort{srcIP, true}},
		`dc "dc(host)"`: list(text("dc"), text("dc(host)")),
	} {
		got, err := Parse(input)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q)\n got %+v, %v\nwant %+v", input, got, err, want)
		}
	}
}

// 괄호를 모두 쓴 것과 같은 AST가 되어 우선순위를 보인다.
func TestParseBoolean(t *testing.T) {
	a, b, c, d := text("a"), text("b"), text("c"), Condition{field("host"), OpEqual, "x y"}
	or := func(alternatives ...[]Condition) Condition { return Condition{Op: OpOr, Value: alternatives} }
	not := func(all ...Condition) Condition { return Condition{Op: OpNot, Value: all} }
	type all = []Condition
	for input, want := range map[string]all{
		"a OR b":                           {or(all{a}, all{b})},
		"a or b Or c":                      {or(all{a}, all{b}, all{c})},
		"a OR b c":                         {or(all{a}, all{b, c})},
		"a b OR c AND b":                   {or(all{a, b}, all{c, b})},
		"(a OR b) c":                       {or(all{a}, all{b}), c},
		"a (b OR c)":                       {a, or(all{b}, all{c})},
		"(a) (b c)":                        {a, b, c}, // 묶은 단어도 text index를 쓴다.
		"((a))":                            {a},
		"NOT a b":                          {not(a), b},
		"not a OR b":                       {or(all{not(a)}, all{b})},
		"NOT (a b)":                        {not(a, b)},
		"NOT (a OR b)":                     {not(or(all{a}, all{b}))},
		"a AND NOT b":                      {a, not(b)},
		"NOT NOT a":                        {a},
		"NOT NOT NOT a":                    {not(a)},
		"NOT (NOT a)":                      {not(not(a))},
		`NOT(a)OR(b)AND(c)`:                {or(all{not(a)}, all{b, c})},
		`(host="x y")or(NOT host = "x y")`: {or(all{d}, all{not(d)})},
		`"OR" "(a" OR "NOT"`:               {or(all{text("OR"), text("(a")}, all{text("NOT")})},
		strings.Repeat("(a) ", MaxDepth+1): slices.Repeat(all{a}, MaxDepth+1), // 나란한 괄호는 깊이가 아니다.
		"( a OR b ) | stats count":         {or(all{a}, all{b})},
		strings.Repeat("(", MaxDepth) + "a" + strings.Repeat(")", MaxDepth): {a},
	} {
		got, err := Parse(input)
		if err != nil || !reflect.DeepEqual(got.Filter, want) {
			t.Errorf("Parse(%q)\n got %+v, %v\nwant %+v", input, got.Filter, err, want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct {
		input    string
		position int
		message  string
	}{
		{"!failed", 1, "use NOT"},
		{"OR a", 1, "OR needs a condition on both sides"},
		{"로그인 or", 5, "OR needs a condition on both sides"},
		{"a OR | stats count", 3, "OR needs"},
		{"a OR OR b", 6, "OR needs"},
		{"a OR AND b", 6, "AND needs"},
		{"a AND OR b", 7, "OR needs"},
		{"(a OR) b", 4, "OR needs"},
		{"(a AND) b", 4, "AND needs"},
		{"NOT", 1, "NOT needs a condition after it"},
		{"a NOT NOT", 7, "NOT needs"},
		{"a (NOT ) b", 4, "NOT needs"},
		{"NOT OR a", 5, "OR needs"},
		{"로그인 (a OR (b)", 5, "no matching )"},
		{"a (", 3, "no matching )"},
		{"a) b", 2, "no matching ("},
		{") a", 1, "no matching ("},
		{"a OR )", 3, "OR needs"},
		{"(a OR b)) c", 9, "no matching ("},
		{"a ()", 3, "no condition inside"},
		{"NOT ( )", 5, "no condition inside"},
		{"count(host)", 6, "separated by a space; use double quotes"},
		{"dc(host)", 3, "separated by a space; use double quotes"},
		{"a | dc(host)", 7, "write a value here"},
		{"| stats (count)", 9, "write a value here"},
		{"| stats count(host)", 14, "write a value here"},
		{"| stats count by (host)", 18, "write a value here"},
		{"| sort (host) asc", 8, "write a value here"},
		{"| limit (5)", 9, "write a value here"},
		{`| stats "dc"(host)`, 13, "write a value here"},
		{"| stats dc", 3, "use stats count or stats dc(<field>)"},
		{"| stats dc host", 3, "use stats count or stats dc(<field>)"},
		{"| stats dc(host) host", 3, "use stats count or stats dc(<field>)"},
		{"| stats dc(host) by", 3, "use stats count or stats dc(<field>)"},
		{"| stats count dc(host)", 3, "use stats count or stats dc(<field>)"},
		{"| stats dc()", 9, "exactly one field"},
		{"| stats dc(host action)", 9, "exactly one field"},
		{"| stats dc(host", 16, "ends where"},
		{"| stats dc(host | limit 1", 17, "expected before |"},
		{"| stats dc((host))", 12, "write a value here"},
		{"| stats dc(host))", 17, "write a value here"},
		{"| stats dc(nope)", 12, "unknown field"},
		{`한글 | stats dc("host")`, 15, "cannot be quoted"},
		{"| stats dc(message)", 12, "cannot count distinct"},
		{"| stats dc(timestamp) by host", 12, "cannot count distinct"},
		{"| stats dc(host) by dc(host)", 21, "unknown field"},
		{"| stats dc(host) by tags", 21, "cannot group"},
		{"| stats dc(host) | sort dc desc", 20, "single number"},
		{"| stats dc(host) by action | sort count desc", 35, "unknown field"},
		{"| stats dc(host) by action | sort host desc", 35, "sort by dc or"},
		{"| stats count by action | sort dc desc", 32, "unknown field"},
		{"| sort dc desc", 8, "unknown field"},
		{"| sort dc(host) desc", 8, "unknown field"},
		{"| limit dc(host)", 9, "between 1 and 1000"},
		{"(a)(b)", 4, "separated by a space"},
		{"(a)b", 4, "separated by a space"},
		{`(a)"b"`, 4, "separated by a space"},
		{"(severity=9)b", 11, "between 1 and 5"}, // 앞에 있는 오류를 알린다.
		{"a or=x", 3, "unknown field"},
		{"username= OR host=x", 11, "double quotes if the value"},
		{"(username=) a", 11, "write a value here"},
		{"host=(a OR b)", 6, "write a value here"},
		{"(a | stats count)", 17, "write a value here"},
		{"a | (stats count)", 5, "write a value here"},
		{strings.Repeat("(", MaxDepth+1) + "a", MaxDepth + 1, "more than 32 levels"},
		{strings.Repeat("(", MaxQueryBytes), MaxDepth + 1, "more than 32 levels"},
		{strings.Repeat("NOT ", MaxQueryBytes/4), MaxQueryBytes - 3, "NOT needs"},
		{strings.Repeat("(a OR b) ", MaxConditions/2) + "c", 9*MaxConditions/2 + 1, "conditions"},
		{"action=fail*", 12, "wildcards"},
		{"username=~root", 10, "wildcards"},
		{"action='x'", 8, "straight double quotes"},
		{"“failed”", 1, "straight double quotes"},
		{`username=CORP\bob`, 14, "inside double quotes"},
		{"a; DROP TABLE events", 2, "inside double quotes"},
		{"a\x00b", 2, "inside double quotes"},
		{"user\u200bname=x", 5, "inside double quotes"},
		{"\ufeffa", 1, "inside double quotes"},
		{`a "b`, 3, "no closing quote"},
		{`"b\"`, 1, "no closing quote"},
		{`"한\w"`, 3, "backslash"},
		{`"a""b"`, 4, "separated by a space"},
		{`action="a"b`, 11, "separated by a space"},
		{"AND a", 1, "both sides"},
		{"a AND", 3, "both sides"},
		{"a AND AND b", 7, "both sides"},
		{"a AND | stats count", 3, "both sides"},
		{"---", 1, "at least one letter"},
		{`""`, 1, "at least one letter"},

		{"tenant_id=other", 1, "unknown field"},
		{"raw=x", 1, "unknown field"},
		{"Action=x", 1, "unknown field"},
		{"count=1", 1, "unknown field"},
		{`"action"=x`, 1, "cannot be quoted"},
		{"attributes=x", 1, "attributes.<path>"},
		{"attributes.=x", 1, "attributes.<path>"},
		{"attributes.a..b=x", 1, "attributes.<path>"},
		{"attributes.a:b=x", 1, "attributes.<path>"},
		{"attributes.a.:`String`=x", 15, "straight double quotes"},
		{"attributes.__special_subcolumn_name_for_distinct_paths_calculation=x", 1, "attributes.<path>"},
		{"attributes." + strings.Repeat("a.", maxPathDepth) + "a=x", 1, "attributes.<path>"},
		{"action>x", 7, "only supports = and !="},
		{"attributes.n>5", 13, "only supports = and !="},
		{"username= AND host=x", 11, "double quotes if the value"},
		{"action=or", 8, "double quotes if the value"},
		{"action!=Not", 9, "double quotes if the value"},
		{"action=", 8, "ends where"},
		{"action= | limit 1", 9, "expected before |"},
		{"=x", 1, "operator needs"},
		{"action==x", 8, "operator needs"},
		{"a=b=c", 4, "operator needs"},

		{"severity=0", 10, "between 1 and 5"},
		{"severity=6", 10, "between 1 and 5"},
		{"severity=high", 10, "between 1 and 5"},
		{`severity=""`, 10, "between 1 and 5"},
		{"timestamp>=2026-12-23", 12, "RFC 3339"},
		{"timestamp>=2026-12-23T00:00:00", 12, "RFC 3339"},
		{"timestamp>=2026-12-23T00:00:00.0001Z", 12, "RFC 3339"},
		{"timestamp>=1899-12-31T23:59:59Z", 12, "RFC 3339"},
		{"src_ip=10.0.0.0/8", 8, "IPv4 or IPv6"},
		{"src_ip=10.0.0.256", 8, "IPv4 or IPv6"},
		{"src_ip=fe80::1%eth0", 8, "IPv4 or IPv6"},
		{"id=1", 4, "UUID"},

		{"a |", 4, "ends where"},
		{"a || limit 1", 4, "expected before |"},
		{`| "stats" count`, 3, "command name"},
		{"| eval x=1", 3, "unknown command"},
		{"| stats", 3, "use stats count"},
		{"| stats sum by host", 3, "use stats count"},
		{"| stats count host", 3, "use stats count"},
		{"| stats count by host action", 3, "use stats count"},
		{"| stats count by timestamp", 18, "cannot group"},
		{"| stats count by tags", 18, "cannot group"},
		{"| stats count by nope", 18, "unknown field"},
		{"| stats count | limit 5", 17, "single number"},
		{"| sort timestamp", 3, "use sort"},
		{"| sort timestamp down", 18, "asc or desc"},
		{"| sort message asc", 8, "cannot be sorted"},
		{"| sort count asc", 8, "unknown field"},
		{"| stats count by host | sort action asc", 30, "after stats"},
		{"| limit", 3, "use limit"},
		{"| limit 0", 9, "between 1 and 1000"},
		{"| limit 1001", 9, "between 1 and 1000"},
		{"| limit -1", 9, "between 1 and 1000"},
		{"| limit 5 | sort host asc", 13, "in the order"},
		{"| limit 5 | limit 6", 13, "in the order"},
		{"| sort host asc | stats count", 19, "in the order"},

		{"a\xff", 1, "UTF-8"},
		{strings.Repeat("a", MaxQueryBytes+1), 1, "exceeds"},
		{strings.Repeat("a ", MaxConditions+1), 2*MaxConditions + 1, "conditions"},
	} {
		q, err := Parse(tc.input)
		var syntax *SyntaxError
		if !errors.As(err, &syntax) {
			t.Errorf("Parse(%.60q) = %+v, %v; want SyntaxError", tc.input, q, err)
			continue
		}
		if syntax.Position != tc.position || !strings.Contains(syntax.Message, tc.message) {
			t.Errorf("Parse(%.60q) = %v; want position %d and %q", tc.input, err, tc.position, tc.message)
		}
		if !reflect.DeepEqual(q, Query{}) {
			t.Errorf("Parse(%.60q) returned a query with an error", tc.input)
		}
	}
}

func TestParseLimitsAreInclusive(t *testing.T) {
	if _, err := Parse(strings.Repeat("a ", MaxConditions)); err != nil {
		t.Error(err)
	}
	if _, err := Parse(strings.Repeat("a", MaxQueryBytes)); err != nil {
		t.Error(err)
	}
	if _, err := Parse(`attributes.x="` + strings.Repeat(`\"`, 1024) + `"`); err != nil {
		t.Error(err)
	}
}

func TestParseFilter(t *testing.T) {
	const query = `host="a|b" severity>=3`
	filter, err := ParseFilter(query)
	if want := mustParse(t, query).Filter; err != nil || !reflect.DeepEqual(filter, want) {
		t.Errorf("ParseFilter = %+v, %v, want %+v", filter, err, want)
	}
	for query, position := range map[string]int{
		"host=a | limit 5": 10, "| stats count": 3, "host=a |": 9, `한글 | sort host asc`: 6, "host=(": 6, "a OR (b) | limit 5": 12,
	} {
		var syntax *SyntaxError
		if _, err := ParseFilter(query); !errors.As(err, &syntax) || syntax.Position != position {
			t.Errorf("%q: %v, want position %d", query, err, position)
		}
	}
}

func TestParseGroupField(t *testing.T) {
	for input, want := range map[string]Field{
		"src_ip": {Name: "src_ip"}, "severity": {Name: "severity"}, "attributes.http.status": {Name: "attributes", Path: "http.status"},
	} {
		if got, err := ParseGroupField(input); err != nil || got != want {
			t.Errorf("%s = %+v, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "message", "tags", "id", "timestamp", "tenant_id", "raw", "attributes", "attributes.", "host ", "host asc", `"host"`, "attributes.a`b", "secret-value"} {
		if _, err := ParseGroupField(input); err == nil || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%q: err = %v", input, err)
		}
	}
}
