package event

import (
	"encoding/json"
	"errors"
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
		{"미래 경계", "timestamp", at(maxFutureSkew), true},
		{"미래 초과", "timestamp", at(maxFutureSkew + time.Second), false},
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
		events, rejected, err := ParseBulk([]byte(body), now)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(events) != 2 || len(rejected) != 1 || rejected[0].Index != 1 {
			t.Errorf("%s: events = %d, rejected = %+v", name, len(events), rejected)
		}
	}

	// NDJSON의 깨진 줄은 그 줄만 거부한다.
	if events, rejected, err := ParseBulk([]byte("{oops\n"+good), now); err != nil || len(events) != 1 || len(rejected) != 1 {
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
		if _, _, err := ParseBulk([]byte(tt.body), now); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
	if _, rejected, err := ParseBulk([]byte(strings.Repeat("1\n", MaxBulkEvents)), now); err != nil || len(rejected) != MaxBulkEvents {
		t.Errorf("최대 개수: rejected = %d, err = %v", len(rejected), err)
	}
}
