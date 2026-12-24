package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)

// sample은 유효한 이벤트에 덮어쓸 필드를 적용한다. nil 값은 필드를 지운다.
func sample(t *testing.T, override map[string]any) []byte {
	t.Helper()
	m := map[string]any{
		"timestamp": "2026-01-31T20:59:00.123456+09:00", "source_type": "auth",
		"source": "sshd", "severity": 3, "message": "failed password",
	}
	for k, v := range override {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseNormalizes(t *testing.T) {
	data := sample(t, map[string]any{"tenant_id": "evil", "src_ip": "::ffff:10.0.0.8", "extra": 1})
	ev, err := Parse(data, now)
	if err != nil {
		t.Fatal(err)
	}
	if ev.TenantID != DefaultTenant {
		t.Errorf("TenantID = %q, 클라이언트 값을 신뢰하면 안 된다", ev.TenantID)
	}
	if want := time.Date(2026, 1, 31, 11, 59, 0, 123e6, time.UTC); ev.Timestamp != want {
		t.Errorf("Timestamp = %v, want %v", ev.Timestamp, want)
	}
	if ev.SrcIP.String() != "10.0.0.8" {
		t.Errorf("SrcIP = %v", ev.SrcIP)
	}
	if !uuidPattern.MatchString(ev.ID) {
		t.Errorf("ID = %q, want UUID", ev.ID)
	}
	if string(ev.Attributes) != "{}" || string(ev.Raw) != string(data) {
		t.Errorf("Attributes = %s, Raw = %s", ev.Attributes, ev.Raw)
	}
	clear(data)
	if !json.Valid(ev.Raw) {
		t.Error("Raw가 입력 버퍼를 공유한다")
	}
}

func TestParseValidation(t *testing.T) {
	nested := func(n int) any {
		return json.RawMessage(strings.Repeat(`{"a":`, n) + "1" + strings.Repeat("}", n))
	}
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	tests := []struct {
		name  string
		field string
		value any
		ok    bool
	}{
		{"id 형식", "id", "abc", false},
		{"id 대문자", "id", "A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11", true},
		{"시각 누락", "timestamp", nil, false},
		{"시각 형식", "timestamp", "2026-01-31 12:00:00", false},
		{"보관 기간 경계", "timestamp", at(-Retention), true},
		{"보관 기간 초과", "timestamp", at(-Retention - time.Second), false},
		{"미래 경계", "timestamp", at(MaxFutureSkew), true},
		{"미래 초과", "timestamp", at(MaxFutureSkew + time.Second), false},
		{"severity 누락", "severity", nil, false},
		{"severity 1", "severity", 1, true},
		{"severity 5", "severity", 5, true},
		{"severity 6", "severity", 6, false},
		{"severity 257", "severity", 257, false},
		{"severity 타입", "severity", "3", false},
		{"message 누락", "message", nil, false},
		{"message 공백", "message", "  ", false},
		{"source_type 누락", "source_type", nil, false},
		{"source 누락", "source", nil, false},
		{"host 최대 길이", "host", strings.Repeat("a", maxFieldBytes), true},
		{"host 길이 초과", "host", strings.Repeat("a", maxFieldBytes+1), false},
		{"IPv6", "src_ip", "2001:db8::1", true},
		{"IP 형식", "src_ip", "10.0.0.256", false},
		{"IP zone", "dst_ip", "fe80::1%eth0", false},
		{"빈 tag", "tags", []string{""}, false},
		{"attributes 배열", "attributes", []int{1}, false},
		{"최대 깊이", "attributes", nested(maxJSONDepth - 1), true},
		{"깊이 초과", "", nested(maxJSONDepth), false},
		{"문자열 속 괄호", "message", strings.Repeat(`{"\`, 100), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := tt.field
			if key == "" {
				key = "attributes"
			}
			_, err := Parse(sample(t, map[string]any{key: tt.value}), now)
			if tt.ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var invalid ValidationError
			if !errors.As(err, &invalid) || len(invalid) != 1 || invalid[0].Field != tt.field {
				t.Fatalf("err = %#v, want %q 필드 오류 하나", err, tt.field)
			}
		})
	}

	for _, data := range []string{"", "null", "[]", "{", "{} {}", strings.Repeat("a", MaxEventBytes+1)} {
		if _, err := Parse([]byte(data), now); err == nil {
			t.Errorf("Parse(%.10q) 오류가 없다", data)
		}
	}
}

func TestParseBulk(t *testing.T) {
	good, bad := string(sample(t, nil)), string(sample(t, map[string]any{"severity": 9}))
	for name, body := range map[string]string{
		"배열":     "[" + good + "," + bad + "," + good + "]",
		"NDJSON": good + "\r\n\n" + bad + "\n" + good + "\n",
	} {
		events, rejected, err := ParseBulk([]byte(body), now, "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(events) != 2 || len(rejected) != 1 || rejected[0].Index != 1 {
			t.Errorf("%s: events = %d, rejected = %+v", name, len(events), rejected)
		}
	}

	// NDJSON의 깨진 줄은 그 줄만 거부한다.
	if events, rejected, err := ParseBulk([]byte("{oops\n"+good), now, ""); err != nil || len(events) != 1 || len(rejected) != 1 {
		t.Errorf("깨진 줄: events = %d, rejected = %d, err = %v", len(events), len(rejected), err)
	}

	for _, tt := range []struct {
		name, body string
		want       error
	}{
		{"빈 본문", " \n", ErrEmptyBulk},
		{"빈 배열", "[]", ErrEmptyBulk},
		{"닫히지 않은 배열", "[" + good, ErrMalformedBulk},
		{"배열 뒤 데이터", "[" + good + "] x", ErrMalformedBulk},
		{"배열 개수 초과", "[" + strings.Repeat("1,", MaxBulkEvents) + "1]", ErrTooManyEvents},
		{"NDJSON 개수 초과", strings.Repeat("1\n", MaxBulkEvents+1), ErrTooManyEvents},
	} {
		if _, _, err := ParseBulk([]byte(tt.body), now, ""); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
	if _, rejected, err := ParseBulk([]byte(strings.Repeat("1\n", MaxBulkEvents)), now, ""); err != nil || len(rejected) != MaxBulkEvents {
		t.Errorf("최대 개수: rejected = %d, err = %v", len(rejected), err)
	}
}

// raw는 json.Marshal이 만들 수 없는 입력을 위해 유효한 이벤트에 필드 원문을 덧붙인다.
func raw(t *testing.T, omit, fields string) []byte {
	t.Helper()
	base := sample(t, map[string]any{omit: nil})
	return []byte(string(base[:len(base)-1]) + "," + fields + "}")
}

func fieldErrors(t *testing.T, err error) ValidationError {
	t.Helper()
	var invalid ValidationError
	if err != nil && !errors.As(err, &invalid) {
		t.Fatalf("err = %#v, want ValidationError", err)
	}
	return invalid
}

// 허용과 거부의 DB 동작은 migrations/clickhouse의 통합 테스트가 확인한다.
func TestParseAttributes(t *testing.T) {
	longKey := strings.Repeat("k", 1000)
	wide := strings.TrimSuffix(strings.Repeat(`{},`, 1000), ",")
	var leaves strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&leaves, `"%d":1,`, i)
	}
	tests := []struct {
		name, attributes string
		ok               bool
	}{
		{"중복 키", `{"a":1,"a":2}`, false},
		{"escape로 쓴 중복 키", `{"a":1,"\u0061":2}`, false},
		{"null 중복 키", `{"a":null,"a":1}`, false},
		{"빈 중복 키", `{"":1,"":2}`, false},
		{"객체와 값의 중복 키", `{"a":{},"a":1}`, false},
		{"중첩 객체의 중복 키", `{"a":{"b":1,"b":2}}`, false},
		{"배열 안 중복 키", `{"a":[1,[{"x":1,"x":2}]]}`, false},
		{"path 충돌", `{"a.b":1,"a":{"b":2}}`, false},
		{"path 충돌 역순", `{"a":{"b":2},"a.b":1}`, false},
		{"배열 값의 path 충돌", `{"a.b":[],"a":{"b":2}}`, false},
		{"빈 키의 path 충돌", `{"a.":1,"a":{"":2}}`, false},
		{"배열 안 path 충돌", `{"a":[{"x.y":1,"x":{"y":2}}]}`, false},
		{"다른 객체의 같은 키", `{"a":[{"x":1},{"x":2}],"x":3,"b":{"x":4}}`, true},
		{"값과 하위 path", `{"a":1,"a.b":2}`, true},
		{"null과 겹치는 path", `{"a.b":null,"a":{"b":2}}`, true},
		{"빈 객체와 겹치는 path", `{"a.b":1,"a":{"b":{}}}`, true},
		{"대소문자가 다른 키", `{"a":1,"A":2}`, true},
		{"빈 키", `{"":1}`, true},
		{"path 총량 초과", `{"` + longKey + `":{` + leaves.String() + `"z":1}}`, false},
		{"작은 이벤트의 긴 키", `{"` + longKey + `":{` + strings.Split(leaves.String(), `"200"`)[0] + `"z":1}}`, true},
		{"긴 키 하나", `{"` + longKey + `":1}`, true},
		{"객체 배열", `{"a":[` + wide + `]}`, true},

		{"uint64 최대", `{"a":18446744073709551615}`, true},
		{"uint64 초과", `{"a":18446744073709551616}`, false},
		{"int64 최소", `{"a":-9223372036854775808}`, true},
		{"int64 미만", `{"a":[-9223372036854775809]}`, false},
		{"중첩 배열의 음수와 uint64", `{"a":[[-1,1],[18446744073709551615]]}`, false},
		{"중첩 배열의 음수와 uint64 역순", `{"a":[18446744073709551615,[[1]],-1]}`, false},
		{"객체 안 중첩 배열의 음수와 uint64", `{"a":[{"b":[[-1,1],[18446744073709551615]]}]}`, false},
		{"중첩 배열의 음수와 int64 최대", `{"a":[[-1,1],[9223372036854775807]]}`, true},
		{"평면 배열의 음수와 uint64", `{"a":[18446744073709551615,-1,1.5]}`, true},
		{"다른 객체의 음수와 uint64", `{"a":[{"b":[-1,1]},{"b":[18446744073709551615]}]}`, true},
		{"다른 배열의 음수와 uint64", `{"a":[[-1]],"b":[[18446744073709551615]]}`, true},
		{"음의 0", `{"a":-0}`, true},
		{"float64 최대", `{"a":1.7976931348623157e308}`, true},
		{"float64 초과", `{"a":1e400}`, false},
		{"0으로 내려가는 실수", `{"a":1e-400}`, true},
		{"큰 정수의 실수 표기", `{"a":18446744073709551616.0}`, true},
		{"긴 가수로 범위를 숨긴 실수", `{"a":0.` + strings.Repeat("0", 150_000) + `1e150400}`, false},
		{"문자열 속 큰 수", `{"a":"1e400"}`, true},

		{"짝 있는 surrogate", `{"a":"\ud83d\ude00"}`, true},
		{"high surrogate", `{"a":"\ud800"}`, false},
		{"low surrogate", `{"a":"\udc00"}`, false},
		{"high 두 번", `{"a":"\ud800\ud800"}`, false},
		{"high 뒤 일반 escape", `{"a":"\ud800\u0041"}`, false},
		{"키의 surrogate", `{"a":[{"\ud800":1}]}`, false},
		{"escape된 역슬래시", `{"a":"\\ud800"}`, true},
		{"NUL", `{"\u0000":"\u0000"}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := Parse(raw(t, "", `"attributes":`+tt.attributes), now)
			invalid := fieldErrors(t, err)
			if tt.ok {
				if err != nil || string(ev.Attributes) != tt.attributes {
					t.Fatalf("Attributes = %.100s, err = %v", ev.Attributes, err)
				}
			} else if len(invalid) != 1 || invalid[0].Field != "attributes" {
				t.Fatalf("err = %v, want attributes 필드 오류 하나", err)
			}
		})
	}
}

func TestParseTopLevel(t *testing.T) {
	long := strings.Repeat("9", 1000)
	for _, tt := range []struct {
		name, omit, fields string
		want               []string // 오류 필드. nil이면 허용한다.
	}{
		{"대소문자 변형은 모르는 필드", "", `"Severity":5,"MESSAGE":"x","Tags":1`, nil},
		{"변형만으로는 필수 필드를 채우지 못함", "severity", `"Severity":5`, []string{"severity"}},
		{"escape로 쓴 정확한 이름", "severity", `"s\u0065verity":3`, nil},
		{"중복 필드", "", `"severity":3`, []string{"severity"}},
		{"반복한 중복 필드", "", strings.Repeat(`"severity":3,`, 10_000) + strings.Repeat(`"host":"h",`, 10_000) + `"severity":3`,
			[]string{"severity", "host"}},
		{"null 중복 필드", "", `"message":null`, []string{"message"}},
		{"모르는 필드의 중복", "", `"x":1,"x":2,"tenant_id":"a","tenant_id":"b"`, nil},
		{"모르는 필드의 큰 수와 surrogate", "", `"x":[1e400,"\ud800"]`, nil},
		{"긴 severity", "severity", `"severity":` + long, []string{"severity"}},
		{"실수 severity", "severity", `"severity":3.5`, []string{"severity"}},
		{"타입 오류 여러 개", "message", `"message":` + long + `,"host":{"a":"` + long + `"},"tags":["a",` + long + `]`,
			[]string{"message", "host", "tags"}},
		{"message의 surrogate", "message", `"message":"a\ud800"`, []string{"message"}},
		{"tag의 surrogate", "", `"tags":["\udc00"]`, []string{"tags"}},
		{"message의 짝 있는 surrogate", "message", `"message":"\ud83d\ude00"`, nil},
		{"잘못된 UTF-8", "message", "\"message\":\"a\xff\"", []string{""}},
		{"모르는 필드의 잘못된 UTF-8", "", "\"x\":\"\xed\xa0\x80\"", []string{""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := Parse(raw(t, tt.omit, tt.fields), now)
			var got []string
			for _, f := range fieldErrors(t, err) {
				got = append(got, f.Field)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("오류 필드 = %q, want %q", got, tt.want)
			}
			if err != nil && len(err.Error()) > 200 {
				t.Errorf("오류에 입력값이 들어 있다: %.200s", err)
			}
			if err == nil && ev.Severity != 3 {
				t.Errorf("Severity = %d, want 3", ev.Severity)
			}
		})
	}
}

func TestParseBulkBOM(t *testing.T) {
	good := string(sample(t, nil))
	for name, body := range map[string]string{
		"배열":     "\ufeff [" + good + "]",
		"NDJSON": "\ufeff" + good + "\n\ufeff\r\n\ufeff" + good,
	} {
		events, rejected, err := ParseBulk([]byte(body), now, "")
		if err != nil || len(events) == 0 || len(rejected) != 0 {
			t.Errorf("%s: events = %d, rejected = %v, err = %v", name, len(events), rejected, err)
		}
	}
	ev, err := Parse([]byte("\ufeff "+good), now)
	if err != nil || string(ev.Raw) != good {
		t.Errorf("단건: Raw = %q, err = %v", ev.Raw, err)
	}
	if _, _, err := ParseBulk([]byte("\ufeff"), now, ""); !errors.Is(err, ErrEmptyBulk) {
		t.Errorf("BOM만 있는 본문: err = %v", err)
	}
}

// 배열의 잘못된 이벤트 하나가 나머지를 막지 않는다.
func TestParseBulkIsolatesInvalidEvent(t *testing.T) {
	good := string(sample(t, nil))
	items := []string{
		good,
		string(raw(t, "", `"attributes":{"a":1,"a":2}`)),
		string(raw(t, "", `"severity":3`)),
		good,
		string(raw(t, "", `"attributes":{"a":"\ud800"}`)),
		string(raw(t, "", "\"x\":\"\xff\"")),
		good,
	}
	want := []string{"1:attributes", "2:severity", "4:attributes", "5:"}
	events, rejected, err := ParseBulk([]byte("["+strings.Join(items, ",")+"]"), now, "")
	var got []string
	for _, r := range rejected {
		for _, f := range r.Errors {
			got = append(got, fmt.Sprintf("%d:%s", r.Index, f.Field))
		}
	}
	if err != nil || len(events) != 3 || !slices.Equal(got, want) {
		t.Errorf("events = %d, rejected = %q, want %q, err = %v", len(events), got, want, err)
	}
}

// 재시도하면 같은 id를 만들고, 키나 순번이나 원문이 다르면 다른 id를 만들어야 한다.
func TestParseKeyed(t *testing.T) {
	const id = "0a0b0c0d-0000-4000-8000-000000000001"
	data, other := sample(t, nil), sample(t, map[string]any{"message": "other"})
	parse := func(data []byte, key string, index int) Event {
		t.Helper()
		ev, err := ParseKeyed(data, now.Add(time.Duration(index)), key, index)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	first := parse(data, "key", 1)
	if again := parse(data, "key", 1); again.ID != first.ID || !uuidPattern.MatchString(first.ID) || !first.StableID {
		t.Errorf("재시도의 id = %s, 처음 %s (stable %v)", again.ID, first.ID, first.StableID)
	}
	for name, ev := range map[string]Event{
		"다른 키": parse(data, "key2", 1), "다른 순번": parse(data, "key", 2), "다른 원문": parse(other, "key", 1),
	} {
		if ev.ID == first.ID {
			t.Errorf("%s인데 id가 같다", name)
		}
	}
	if a, b := parse(data, "", 0), parse(data, "", 0); a.ID == b.ID || a.StableID {
		t.Errorf("키가 없는 이벤트의 id = %s, %s (stable %v)", a.ID, b.ID, a.StableID)
	}
	if ev := parse(sample(t, map[string]any{"id": id}), "key", 1); ev.ID != id || !ev.StableID {
		t.Errorf("클라이언트가 준 id = %s (stable %v)", ev.ID, ev.StableID)
	}

	// 거부된 이벤트가 앞에 있어도 순번은 요청 안의 위치다.
	events, _, err := ParseBulk(slices.Concat([]byte("{}\n"), data, []byte("\n"), data), now, "key")
	if err != nil || len(events) != 2 || events[0].ID != first.ID || events[1].ID == first.ID {
		t.Errorf("ParseBulk = %v, %v", events, err)
	}
}
