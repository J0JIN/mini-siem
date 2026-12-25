// Package authlog는 Linux와 Windows의 인증 로그 한 줄을 정규화 필드로 바꾼다.
//
// 결과는 인자에만 의존한다. collector는 꺼졌다 켜지면 같은 줄을 다시 해석해 같은 요청을 만들어야 한다.
// 같은 이유로 해석을 바꾸면 이전 버전이 보내다 만 batch가 다른 이벤트가 되어 중복될 수 있다.
package authlog

import (
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	success = "success"
	failure = "failure"

	// API가 필드 하나에 받는 최대 크기다. 넘는 값은 잘라, 긴 사용자 이름 때문에 로그인 실패가 거부되지 않게 한다.
	maxValueBytes = 1024
	// 믿을 수 없는 횟수를 곱해도 넘치지 않게 한다. 실제로 셀 상한은 호출자가 정한다.
	maxCount = 1 << 20
)

// Event는 줄 하나를 해석한 결과다. Action이 비어 있으면 인증과 관련 있지만 성공이나 실패로 세지 않는 이벤트다.
type Event struct {
	Timestamp   time.Time         `json:"timestamp"`
	Host        string            `json:"host,omitempty"`
	Category    string            `json:"category"`
	Action      string            `json:"action,omitempty"`
	SrcIP       string            `json:"src_ip,omitempty"`
	Username    string            `json:"username,omitempty"`
	ProcessName string            `json:"process_name,omitempty"`
	EventCode   string            `json:"event_code,omitempty"`
	Attributes  map[string]string `json:"attributes,omitempty"`

	Count int `json:"-"` // 이 줄이 뜻하는 횟수. 1 이상이다.
}

// set은 값이 있는 attribute만 넣는다.
func (e *Event) set(key, value string) {
	if value == "" || value == "-" {
		return
	}
	if e.Attributes == nil {
		e.Attributes = map[string]string{}
	}
	e.Attributes[key] = value
}

// setSource는 IP면 src_ip에, 호스트 이름이면 attributes에 넣는다. zone은 저장할 수 없어 뗀다.
func (e *Event) setSource(s string) {
	if ip, err := netip.ParseAddr(s); err == nil {
		e.SrcIP = ip.WithZone("").Unmap().String()
	} else if s != "UNKNOWN" { // sshd가 주소를 알 수 없을 때 쓰는 값이다.
		e.set("src_host", s)
	}
}

// finish는 API가 받는 값으로 맞춘다. JSON으로 쓸 수 없는 시각이면 false다.
func (e *Event) finish() bool {
	e.Category = "authentication"
	e.Timestamp = e.Timestamp.UTC().Truncate(time.Millisecond)
	for _, s := range []*string{&e.Host, &e.Username, &e.ProcessName, &e.EventCode} {
		*s = Clip(*s, maxValueBytes)
	}
	for key, value := range e.Attributes {
		e.Attributes[key] = Clip(value, maxValueBytes)
	}
	year := e.Timestamp.Year()
	return e.Count > 0 && year >= 0 && year <= 9999
}

// Clip은 올바르지 않은 UTF-8을 U+FFFD로 바꾸고 글자 중간이 아닌 곳에서 n바이트 이하로 자른다.
func Clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "\ufffd")
	if len(s) <= n {
		return s
	}
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
