package main

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"minisiem/internal/authlog"
	"minisiem/internal/event"
)

const (
	// 메시지 하나의 최대 크기다. rsyslog의 기본값 8KiB와 RFC 5424가 권하는 2048바이트보다 크다. 더 긴 메시지는 나눠서 저장한다.
	// 모든 글자가 \u0000처럼 6배로 늘어도 본문만 담은 이벤트는 API의 한도 256KiB를 넘지 않는다.
	maxMessageBytes = 32 << 10

	// 메시지 하나를 이벤트로 바꾸는 최대 수와, 되풀이할 메시지에서 남기는 크기다. 이유는 cmd/collector의 같은 값에 있다.
	maxRepeat          = 100
	maxRepeatedMessage = 4 << 10

	// API가 필드 하나에 받는 최대 크기다. 머리말의 값이 이보다 길면 Syslog로 읽지 않고 원문을 남긴다.
	maxFieldBytes = 1024

	// API는 요청을 받은 때를 기준으로 시각을 확인한다. 쌓여 있는 동안과 시계의 차이 때문에 거부되지 않게 여유를 둔다.
	oldestAge    = event.Retention - 24*time.Hour
	maxClockLead = event.MaxFutureSkew - time.Hour
)

// severities는 Syslog 심각도 0~7에 대응하는 이벤트 심각도다. 5는 기본 규칙 "치명 이벤트"를 한 건으로 울리므로 시스템을 쓸 수
// 없다는 0에만 준다. 1과 2는 sshd가 연결 하나를 끝낼 때(fatal)처럼 흔한 일에도 쓰인다.
var severities = [8]int{5, 4, 4, 3, 2, 1, 1, 1}

// part는 메시지 전체를 받았는지를 나타낸다.
type part uint8

const (
	whole part = iota
	head       // 앞부분. 머리말은 읽을 수 있지만 끝이 잘려 본문을 해석하면 틀릴 수 있다.
	rest       // 이어지는 부분. 본문의 가운데이므로 "<38>..."로 시작해도 머리말이 아니다.
)

// message는 받은 메시지 하나다. data는 프레임의 길이나 줄바꿈을 뺀 원문이다.
type message struct {
	data      []byte
	at        time.Time // 받은 시각
	sender    netip.AddrPort
	transport string
	part      part
}

var (
	pri = regexp.MustCompile(`^<(0|[1-9]\d{0,2})>`)
	// 값 안의 '"', '\', ']'는 '\'를 붙여 쓴다. 붙이지 않은 ']'는 뜻이 분명하므로 받는다.
	structuredData = regexp.MustCompile(`(?s)^(?:\[[^\s=\]"]+(?: [^\s=\]"]+="(?:[^"\\]|\\.)*")*\])+`)
	tag            = regexp.MustCompile(`^(\S+?)(?:\[([^\]\s]*)\])?:(?: |$)`)
)

// parsed는 메시지에서 읽은 값이다. 없는 값은 비어 있다.
type parsed struct {
	at                      time.Time
	timestamp               string // 메시지에 적힌 시각
	host, app, procid, body string
	msgid, data             string
}

// priority는 text 앞의 PRI를 읽고 그 뒤를 after로 반환한다.
func priority(text string) (n int, after string, ok bool) {
	m := pri.FindStringSubmatch(text)
	if m == nil {
		return 0, "", false
	}
	n, _ = strconv.Atoi(m[1])
	return n, text[len(m[0]):], n < 24*8
}

// parse는 PRI 뒤의 text를 읽는다. 두 형식이 모두 아니면 전체가 본문이다(RFC 3164 4.3.2).
func parse(text string, receivedAt time.Time) parsed {
	if p, ok := parse5424(text, receivedAt); ok {
		return p
	}
	if p, ok := parse3164(text, receivedAt); ok {
		return p
	}
	return parsed{at: receivedAt, body: text}
}

func parse5424(text string, receivedAt time.Time) (parsed, bool) {
	f := strings.SplitN(text, " ", 7)
	if len(f) < 7 || f[0] != "1" {
		return parsed{}, false
	}
	for i, value := range f[1:6] {
		if value == "" || len(value) > maxFieldBytes {
			return parsed{}, false
		}
		if value == "-" {
			f[i+1] = ""
		}
	}
	p := parsed{at: receivedAt, timestamp: f[1], host: f[2], app: f[3], procid: f[4], msgid: f[5], body: f[6]}
	if p.timestamp != "" {
		var err error
		if p.at, err = time.Parse(time.RFC3339, p.timestamp); err != nil {
			return parsed{}, false
		}
	}
	// structured data가 틀렸으면 본문에 그대로 둔다.
	data := "-"
	if strings.HasPrefix(p.body, "[") {
		data = structuredData.FindString(p.body)
	}
	if after, ok := strings.CutPrefix(p.body, data); ok && data != "" && (after == "" || after[0] == ' ') {
		if p.body = strings.TrimPrefix(after, " "); data != "-" {
			p.data = data
		}
	}
	p.body = strings.TrimPrefix(p.body, "\ufeff")
	return p, true
}

// parse3164는 "시각 호스트 프로그램[번호]: 본문"을 읽는다. 시각은 rsyslog가 쓰는 RFC 3339도 받는다. 호스트나 프로그램은 없을 수 있다.
func parse3164(text string, receivedAt time.Time) (parsed, bool) {
	at, after, ok := authlog.Time(text, receivedAt, authlog.ZoneAt(receivedAt.Local()))
	if !ok {
		return parsed{}, false
	}
	p := parsed{at: at, timestamp: strings.TrimSpace(text[:len(text)-len(after)]), body: after}
	if first, next, ok := strings.Cut(after, " "); ok && !strings.HasSuffix(first, ":") {
		p.body = next
		if first != "-" {
			p.host = first
		}
	}
	if m := tag.FindStringSubmatchIndex(p.body); m != nil {
		p.app = p.body[m[2]:m[3]]
		if m[4] >= 0 {
			p.procid = p.body[m[4]:m[5]]
		}
		p.body = p.body[m[1]:]
	}
	return p, max(len(p.host), len(p.app), len(p.procid)) <= maxFieldBytes
}

// outEvent는 수집 API로 보내는 이벤트다. API는 모르는 필드인 Original을 읽지 않고 raw에 그대로 남긴다.
type outEvent struct {
	SourceType string `json:"source_type"`
	Source     string `json:"source"`
	Severity   int    `json:"severity"`
	authlog.Event
	Attributes map[string]any `json:"attributes"` // authlog.Event의 것을 가린다.
	Message    string         `json:"message"`
	Original   string         `json:"original,omitempty"`
}

func (e outEvent) encode() []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		panic(err) // 문자열과 정수뿐이고 시각의 범위를 확인했다.
	}
	return out.Bytes()
}

// encode는 메시지를 이벤트 하나의 JSON 줄로 바꾼다. count는 같은 이벤트를 보낼 횟수이며, 내용이 없는 메시지면 0이다.
// JSON처럼 보이는 메시지도 본문으로만 넣는다. 그대로 보내면 보낸 쪽이 모든 필드를 정할 수 있다.
func (m message) encode() (out []byte, count int) {
	// 틀린 UTF-8은 U+FFFD로 바꾸면 길어지므로, 필드의 길이를 확인하기 전에 바꾼다.
	text := strings.TrimRight(strings.ToValidUTF8(string(m.data), "\ufffd"), "\r\n\x00")
	if strings.TrimSpace(text) == "" {
		return nil, 0
	}
	syslog := map[string]any{"transport": m.transport, "sender": m.sender.String()}
	if m.part != whole {
		syslog["partial"] = true
	}
	p := parsed{at: m.at, body: text}
	e := outEvent{SourceType: "application", Source: "syslog", Severity: 1, Attributes: map[string]any{"syslog": syslog}}
	if n, after, ok := priority(text); ok && m.part != rest {
		syslog["facility"], syslog["severity"] = n/8, n%8
		e.Severity = severities[n%8]
		p = parse(after, m.at)
	}
	// 시계가 틀린 장비의 메시지가 거부되지 않게 받은 시각을 쓴다.
	if p.at.Before(m.at.Add(-oldestAge)) || p.at.After(m.at.Add(maxClockLead)) {
		p.at, syslog["timestamp"] = m.at, p.timestamp
	}
	for key, value := range map[string]string{"procid": p.procid, "msgid": p.msgid, "structured_data": p.data} {
		if value != "" {
			syslog[key] = value
		}
	}

	count = 1
	line := p.at.Format(time.RFC3339Nano) + " - " + p.app + ": " + p.body
	if ev, ok := authlog.Linux(line, m.at, nil); ok && m.part == whole {
		e.Event, e.SourceType, e.Severity, count = ev, "auth", 1, ev.Count
		if ev.Action == "failure" {
			e.Severity = 3
		}
		for key, value := range ev.Attributes {
			e.Attributes[key] = value
		}
	} else {
		e.Event = authlog.Event{Timestamp: p.at.UTC().Truncate(time.Millisecond), ProcessName: p.app}
	}
	e.Host = p.host
	if e.Message = strings.TrimLeft(p.body, " "); strings.TrimSpace(e.Message) == "" {
		e.Message = text
	}
	if e.Message != text {
		e.Original = text
	}

	if count > 1 && len(text) > maxRepeatedMessage {
		e.Message, e.Original = authlog.Clip(strings.TrimSpace(e.Message), maxRepeatedMessage), ""
		delete(syslog, "structured_data")
	}
	if out = e.encode(); len(out) > event.MaxEventBytes {
		// 원문의 내용은 나머지 필드에 나뉘어 있다.
		e.Original = ""
		if out = e.encode(); len(out) > event.MaxEventBytes {
			delete(syslog, "structured_data") // 본문이 없어 message가 원문 전체일 때만 여기까지 온다.
			out = e.encode()
		}
	}
	return out, count
}
