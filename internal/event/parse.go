package event

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

const (
	MaxEventBytes = 256 << 10
	// Retention은 ClickHouse TTL과 같아야 한다. 더 오래된 이벤트는 저장해도 바로 삭제된다.
	Retention = 30 * 24 * time.Hour

	maxFutureSkew = 24 * time.Hour
	maxFieldBytes = 1024
	maxTags       = 100
	maxJSONDepth  = 32
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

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
	ID          string          `json:"id"`
	Timestamp   string          `json:"timestamp"`
	SourceType  string          `json:"source_type"`
	Source      string          `json:"source"`
	Host        string          `json:"host"`
	Severity    int             `json:"severity"`
	Category    string          `json:"category"`
	Action      string          `json:"action"`
	Message     string          `json:"message"`
	SrcIP       string          `json:"src_ip"`
	DstIP       string          `json:"dst_ip"`
	Username    string          `json:"username"`
	ProcessName string          `json:"process_name"`
	EventCode   string          `json:"event_code"`
	Tags        []string        `json:"tags"`
	Attributes  json.RawMessage `json:"attributes"`
}

// Parse는 JSON 객체 하나를 검증하고 정규화한다. 입력 오류는 ValidationError로 반환한다.
func Parse(data []byte, now time.Time) (Event, error) {
	data = bytes.TrimSpace(data)
	if len(data) > MaxEventBytes {
		return Event{}, ValidationError{{Message: fmt.Sprintf("event exceeds %d bytes", MaxEventBytes)}}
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

	var in input
	if err := json.Unmarshal(data, &in); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return Event{}, ValidationError{{Field: typeErr.Field, Message: "unexpected type " + typeErr.Value}}
		}
		return Event{}, ValidationError{{Message: "invalid JSON"}}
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
	}

	if ev.ID == "" {
		ev.ID = newID()
	} else if !uuidPattern.MatchString(ev.ID) {
		errs.add("id", "must be a UUID")
	}

	if in.Timestamp == "" {
		errs.add("timestamp", "is required")
	} else if ts, err := time.Parse(time.RFC3339, in.Timestamp); err != nil {
		errs.add("timestamp", "must be an RFC 3339 datetime")
	} else if ts.Before(now.Add(-Retention)) {
		errs.add("timestamp", "is older than the %d day retention period", Retention/(24*time.Hour))
	} else if ts.After(now.Add(maxFutureSkew)) {
		errs.add("timestamp", "is more than %d hours in the future", maxFutureSkew/time.Hour)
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
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
