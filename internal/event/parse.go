package event

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxEventBytes = 256 << 10
	// Retention은 ClickHouse TTL과 같아야 한다. 더 오래된 이벤트는 저장해도 바로 삭제된다.
	Retention = 30 * 24 * time.Hour

	// MaxFutureSkew는 시계가 어긋난 장비를 위해 허용하는 미래 시각의 범위다.
	MaxFutureSkew = 24 * time.Hour

	maxFieldBytes = 1024
	maxTags       = 100
	maxJSONDepth  = 32
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ValidID는 id가 소문자 UUID인지 확인한다.
func ValidID(id string) bool { return uuidPattern.MatchString(id) }

// FieldError는 입력 필드 하나의 검증 오류다. Field가 비어 있으면 이벤트 전체의 오류다.
type FieldError struct {
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// ValidationError는 이벤트 하나에서 발견한 모든 오류다.
type ValidationError []FieldError

func (e ValidationError) Error() string {
	parts := make([]string, len(e))
	for i, f := range e {
		parts[i] = strings.TrimPrefix(f.Field+": "+f.Message, ": ")
	}
	return strings.Join(parts, "; ")
}

func (e *ValidationError) add(field, format string, args ...any) {
	*e = append(*e, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
}

// input은 클라이언트가 보내는 형식이다. 시각과 IP는 필드별 오류를 만들기 위해 문자열로 받는다.
// tenant_id와 ingested_at은 서버가 정하므로 받지 않는다.
type input struct {
	ID, Timestamp, SourceType, Source, Host, Category, Action, Message string
	SrcIP, DstIP, Username, ProcessName, EventCode                     string
	Severity                                                           int
	Tags                                                               []string
	Attributes                                                         json.RawMessage
}

// decodeInput은 유효한 JSON 객체에서 이름이 정확히 같은 필드만 읽는다. json.Unmarshal에 구조체를 넘기면
// 대소문자가 다른 키도 받아들이고 중복 키는 마지막 값으로 덮어쓴다.
func decodeInput(data []byte) (input, error) {
	var in input
	targets := map[string]any{
		"id": &in.ID, "timestamp": &in.Timestamp, "source_type": &in.SourceType, "source": &in.Source,
		"host": &in.Host, "severity": &in.Severity, "category": &in.Category, "action": &in.Action,
		"message": &in.Message, "src_ip": &in.SrcIP, "dst_ip": &in.DstIP, "username": &in.Username,
		"process_name": &in.ProcessName, "event_code": &in.EventCode, "tags": &in.Tags, "attributes": &in.Attributes,
	}

	var errs ValidationError
	seen := map[string]int{}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return input{}, err
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return input{}, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return input{}, err
		}
		name, _ := tok.(string)
		target, known := targets[name]
		if !known {
			continue
		}
		if seen[name]++; seen[name] > 1 {
			if seen[name] == 2 { // 수만 번 반복해도 오류는 하나만 남긴다.
				errs.add(name, "is duplicated")
			}
			continue
		}
		if hasLoneSurrogate(value) {
			errs.add(name, "has an unpaired surrogate escape")
		} else if json.Unmarshal(value, target) != nil {
			// 표준 라이브러리의 오류에는 입력값이 들어 있어 쓰지 않는다.
			switch target.(type) {
			case *int:
				errs.add(name, "must be an integer between 1 and 5")
			case *[]string:
				errs.add(name, "must be an array of strings")
			default:
				errs.add(name, "must be a string")
			}
		}
	}
	if len(errs) > 0 {
		return input{}, errs
	}
	return in, nil
}

// trim은 공백과 Windows 도구가 맨 앞에 붙이는 UTF-8 BOM을 제거한다.
func trim(data []byte) []byte {
	return bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(data), []byte("\ufeff")))
}

// Parse는 JSON 객체 하나를 검증하고 정규화한다. 입력 오류는 ValidationError로 반환한다.
func Parse(data []byte, now time.Time) (Event, error) {
	return ParseKeyed(data, now, "", 0)
}

// ParseKeyed는 Parse와 같지만, 이벤트에 id가 없으면 key와 요청 안의 순번 index, 원문으로 항상 같은 id를 만든다.
// key가 비어 있으면 임의의 id를 만든다.
func ParseKeyed(data []byte, now time.Time, key string, index int) (Event, error) {
	data = trim(data)
	if len(data) > MaxEventBytes {
		return Event{}, ValidationError{{Message: fmt.Sprintf("event exceeds %d bytes", MaxEventBytes)}}
	}
	// encoding/json은 잘못된 UTF-8을 오류 없이 U+FFFD로 바꾼다.
	if !utf8.Valid(data) {
		return Event{}, ValidationError{{Message: "event is not valid UTF-8"}}
	}
	if !json.Valid(data) {
		return Event{}, ValidationError{{Message: "invalid JSON"}}
	}
	if data[0] != '{' {
		return Event{}, ValidationError{{Message: "event must be a JSON object"}}
	}
	if depth(data) > maxJSONDepth {
		return Event{}, ValidationError{{Message: fmt.Sprintf("JSON nesting exceeds %d levels", maxJSONDepth)}}
	}

	in, err := decodeInput(data)
	if err != nil {
		return Event{}, err
	}

	var errs ValidationError
	ev := Event{
		ID:          strings.ToLower(in.ID),
		TenantID:    DefaultTenant,
		IngestedAt:  now.UTC().Truncate(time.Millisecond),
		SourceType:  in.SourceType,
		Source:      in.Source,
		Host:        in.Host,
		Category:    in.Category,
		Action:      in.Action,
		Message:     in.Message,
		SrcIP:       parseIP(&errs, "src_ip", in.SrcIP),
		DstIP:       parseIP(&errs, "dst_ip", in.DstIP),
		Username:    in.Username,
		ProcessName: in.ProcessName,
		EventCode:   in.EventCode,
		Tags:        in.Tags,
		Attributes:  in.Attributes,
		Raw:         bytes.Clone(data),
		StableID:    in.ID != "" || key != "",
	}

	if ev.ID == "" && key != "" {
		ev.ID = keyedID(key, index, data)
	} else if ev.ID == "" {
		ev.ID = newID()
	} else if !ValidID(ev.ID) {
		errs.add("id", "must be a UUID")
	}

	if in.Timestamp == "" {
		errs.add("timestamp", "is required")
	} else if ts, err := time.Parse(time.RFC3339, in.Timestamp); err != nil {
		errs.add("timestamp", "must be an RFC 3339 datetime")
	} else if ts.Before(now.Add(-Retention)) {
		errs.add("timestamp", "is older than the %d day retention period", Retention/(24*time.Hour))
	} else if ts.After(now.Add(MaxFutureSkew)) {
		errs.add("timestamp", "is more than %d hours in the future", MaxFutureSkew/time.Hour)
	} else {
		ev.Timestamp = ts.UTC().Truncate(time.Millisecond)
	}

	if in.Severity < 1 || in.Severity > 5 {
		errs.add("severity", "must be between 1 and 5")
	} else {
		ev.Severity = uint8(in.Severity)
	}

	if strings.TrimSpace(in.Message) == "" {
		errs.add("message", "is required")
	}
	for _, f := range []struct {
		name, value string
		required    bool
	}{
		{"source_type", in.SourceType, true},
		{"source", in.Source, true},
		{"host", in.Host, false},
		{"category", in.Category, false},
		{"action", in.Action, false},
		{"username", in.Username, false},
		{"process_name", in.ProcessName, false},
		{"event_code", in.EventCode, false},
	} {
		if f.required && strings.TrimSpace(f.value) == "" {
			errs.add(f.name, "is required")
		}
		if len(f.value) > maxFieldBytes {
			errs.add(f.name, "exceeds %d bytes", maxFieldBytes)
		}
	}

	if len(in.Tags) > maxTags {
		errs.add("tags", "exceeds %d items", maxTags)
	}
	for _, tag := range in.Tags {
		if tag == "" || len(tag) > maxFieldBytes {
			errs.add("tags", "each tag must be 1 to %d bytes", maxFieldBytes)
			break
		}
	}

	if len(in.Attributes) == 0 || string(in.Attributes) == "null" {
		ev.Attributes = json.RawMessage("{}")
	} else if in.Attributes[0] != '{' {
		errs.add("attributes", "must be a JSON object")
	} else if ev.AttributesOverhead, err = checkAttributes(in.Attributes); err != nil {
		errs.add("attributes", "%s", err)
	}

	if len(errs) > 0 {
		return Event{}, errs
	}
	return ev, nil
}

func parseIP(errs *ValidationError, field, s string) netip.Addr {
	if s == "" {
		return netip.Addr{}
	}
	ip, err := netip.ParseAddr(s)
	// zone(fe80::1%eth0)은 ClickHouse IPv6 타입으로 저장할 수 없다.
	if err != nil || ip.Zone() != "" {
		errs.add(field, "must be an IPv4 or IPv6 address")
		return netip.Addr{}
	}
	return ip.Unmap()
}

// depth는 유효한 JSON의 최대 중첩 깊이를 센다.
func depth(data []byte) int {
	var cur, deepest int
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			cur++
			deepest = max(deepest, cur)
		case c == '}' || c == ']':
			cur--
		}
	}
	return deepest
}

// newID는 임의의 UUIDv4를 만든다.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return formatUUID(b, 4)
}

// keyedID는 재시도에서도 같은 UUIDv8을 만든다. 원문을 넣어 같은 키로 다른 이벤트를 보내도 중복으로 버려지지 않는다.
func keyedID(key string, index int, raw []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s:%d:", len(key), key, index)
	h.Write(raw)
	return formatUUID([16]byte(h.Sum(nil)[:16]), 8)
}

func formatUUID(b [16]byte, version byte) string {
	b[6] = b[6]&0x0f | version<<4
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
