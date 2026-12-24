package search

import (
	"errors"
	"net/netip"
	"reflect"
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
		`| limit 1`: {Limit: 1},
	} {
		got, err := Parse(input)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q)\n got %+v, %v\nwant %+v", input, got, err, want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct {
		input    string
		position int
		message  string
	}{
		{"a OR b", 3, "OR and NOT"},
		{"로그인 not b", 5, "OR and NOT"},
		{"!failed", 1, "NOT is not supported"},
		{"(a b)", 1, "parentheses"},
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
		"host=a | limit 5": 10, "| stats count": 3, "host=a |": 9, `한글 | sort host asc`: 6, "host=(": 6,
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
