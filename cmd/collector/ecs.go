package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"minisiem/internal/authlog"
	"minisiem/internal/event"
)

const (
	ecsAuthentication = "authentication"

	// API가 필드와 태그 하나에 받는 크기와 태그의 수다.
	maxFieldBytes = 1024
	maxTags       = 100
)

// ecsEvent는 ECS 줄 하나로 만드는 이벤트다. API는 모르는 필드인 Original을 읽지 않고 raw에 그대로 남긴다.
type ecsEvent struct {
	Timestamp   string          `json:"timestamp"`
	SourceType  string          `json:"source_type"`
	Source      string          `json:"source"`
	Host        string          `json:"host,omitempty"`
	Severity    int             `json:"severity"`
	Category    string          `json:"category,omitempty"`
	Action      string          `json:"action,omitempty"`
	SrcIP       string          `json:"src_ip,omitempty"`
	DstIP       string          `json:"dst_ip,omitempty"`
	Username    string          `json:"username,omitempty"`
	ProcessName string          `json:"process_name,omitempty"`
	EventCode   string          `json:"event_code,omitempty"`
	Tags        []string        `json:"tags,omitempty"`
	Message     string          `json:"message"`
	Attributes  ecsFields       `json:"attributes,omitempty"`
	Original    json.RawMessage `json:"original,omitempty"`
}

// ecsLine은 한 줄에 JSON 객체 하나인 ECS 이벤트를 정규화 이벤트의 JSON으로 만든다. JSON 객체가 아니거나 @timestamp로
// 시각을 알 수 없으면 false다. lost는 다 담으면 API가 거부해서 뺀 부분이다.
// 결과는 인자에만 의존해야 한다. 바꾸면 이전 버전이 보내다 만 batch가 중복될 수 있다.
func ecsLine(o textOptions, line []byte) (out []byte, lost string, ok bool) {
	line = bytes.ToValidUTF8(line, []byte("\ufffd"))
	f, err := parseECS(line)
	if err != nil {
		return nil, "", false
	}
	// 시간대가 없는 시각은 추측하지 않는다.
	at, err := time.Parse(time.RFC3339, f.one("@timestamp"))
	if err != nil {
		return nil, "", false
	}
	delete(f, "@timestamp")

	ev := ecsEvent{
		Timestamp: at.UTC().Format(time.RFC3339Nano), SourceType: o.SourceType, Source: o.Source, Severity: 1,
		Host: f.take("host.name"), Username: f.take("user.name"), ProcessName: f.take("process.name"), EventCode: f.take("event.code"),
		SrcIP: f.takeIP("source.ip"), DstIP: f.takeIP("destination.ip"), Tags: f.takeTags(),
		Message: f.one("message"), Attributes: f, Original: line,
	}
	if ev.Host == "" {
		ev.Host = authlog.Clip(f.one("host.hostname"), maxFieldBytes)
	}
	if ev.Message == "" {
		ev.Message = authlog.Clip(string(line), maxLongMessage)
	} else {
		delete(f, "message")
	}
	ev.Category = f.category()
	ev.Action = f.action(ev.Category)
	if ev.Category == ecsAuthentication {
		ev.SourceType = "auth"
		if ev.Action == "failure" {
			ev.Severity = 3
		}
	}

	// API가 거부하면 이벤트가 사라진다. 덜 중요한 부분부터 빼고 보낸다. 마지막 것은 항상 256KiB보다 작다.
	for i, lost := range []string{"", "original", "attributes", "original, attributes, tags, end of message"} {
		try := ev
		if i == 1 || i == 3 {
			try.Original = nil
		}
		if i >= 2 {
			try.Attributes = nil
		}
		if i == 3 {
			try.Tags, try.Message = nil, authlog.Clip(strings.TrimSpace(ev.Message), maxLongMessage)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(try); err != nil {
			panic(err) // 읽을 때 확인한 JSON 값뿐이라 실패하지 않는다.
		}
		// 시각은 API가 받은 때를 기준으로 판단하므로 여기서는 항상 통과시킨다.
		if _, err := event.Parse(buf.Bytes(), at); err == nil || i == 3 {
			return buf.Bytes(), lost, true
		}
	}
	panic("unreachable")
}

// category는 배열일 수 있는 event.category에서 하나를 고른다. 배열의 순서에는 뜻이 없으므로, 기본 규칙이 찾는 두 값이
// 없고 값이 여럿이면 비워 둔다.
func (f ecsFields) category() string {
	all := f.texts("event.category")
	for _, c := range []string{ecsAuthentication, "malware"} {
		if slices.Contains(all, c) {
			return c
		}
	}
	return authlog.Clip(f.one("event.category"), maxFieldBytes)
}

// action은 뜻이 정해진 ECS 값만 바꾼다. event.action은 만든 쪽이 정하는 자유로운 값이라 쓰지 않는다.
func (f ecsFields) action(category string) string {
	outcome, types, kind := f.one("event.outcome"), f.texts("event.type"), f.one("event.kind")
	// signal은 이미 있는 이벤트로 만든 알림이고 metric 등은 집계다. 원래 이벤트와 함께 세면 안 된다.
	// alert은 제품이 막은 것을 알리는 방법이기도 하지만, 로그인에서는 시도 하나가 아니라 여러 시도를 탐지한 결과다.
	if f.has("event.kind") && kind != "event" && (kind != "alert" || category == ecsAuthentication) {
		return ""
	}
	if category == ecsAuthentication {
		// 로그아웃이나 계정 변경의 결과는 로그인의 성공이나 실패가 아니다.
		for _, t := range []string{"end", "change", "creation", "deletion"} {
			if slices.Contains(types, t) {
				return ""
			}
		}
		// denied에 success이면 로그인이 아니라 막는 데 성공한 것이다.
		if outcome == "failure" || outcome == "success" && !slices.Contains(types, "denied") {
			return outcome
		}
		return ""
	}
	// outcome은 이벤트를 만든 제품의 관점이다. denied에 failure이면 막으려다 실패한 것이다.
	denied, allowed := slices.Contains(types, "denied"), slices.Contains(types, "allowed")
	if denied == allowed || f.has("event.outcome") && outcome != "success" {
		return ""
	}
	if denied {
		return "blocked"
	}
	return "allowed"
}

// ecsFields는 점으로 이은 이름과 값이다. 값은 문자열, json.Number, bool과 이들의 배열이며, 배열에는 nil과 객체도 있다.
type ecsFields map[string]any

func (f ecsFields) has(name string) bool { _, ok := f[name]; return ok }

// texts는 null을 뺀 값이 문자열이나 수뿐이면 문자열로 반환한다. ECS의 keyword 필드에는 수도 올 수 있다.
func (f ecsFields) texts(name string) []string {
	var out []string
	for _, v := range list(f[name]) {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case json.Number:
			out = append(out, v.String())
		case nil:
		default:
			return nil
		}
	}
	return out
}

// one은 값이 하나로 정해지지 않으면 빈 문자열이다.
func (f ecsFields) one(name string) string {
	all := f.texts(name)
	if len(all) == 0 || strings.TrimSpace(all[0]) == "" || slices.ContainsFunc(all, func(s string) bool { return s != all[0] }) {
		return ""
	}
	return all[0]
}

// take는 정규화 필드로 옮길 값을 꺼낸다. 잘라야 하는 값은 attributes에도 남긴다.
func (f ecsFields) take(name string) string {
	s := f.one(name)
	if s != "" && len(s) <= maxFieldBytes {
		delete(f, name)
	}
	return authlog.Clip(s, maxFieldBytes)
}

// takeIP는 IP가 아니면 옮기지 않는다. zone은 저장할 수 없어 떼고 원래 값을 attributes에 남긴다.
func (f ecsFields) takeIP(name string) string {
	ip, err := netip.ParseAddr(f.one(name))
	if err != nil {
		return ""
	}
	if ip.Zone() == "" {
		delete(f, name)
	}
	return ip.WithZone("").String()
}

// takeTags는 API가 받지 않는 태그가 하나라도 있으면 모두 attributes에 남긴다.
func (f ecsFields) takeTags() []string {
	tags := f.texts("tags")
	if len(tags) == 0 || len(tags) > maxTags || slices.ContainsFunc(tags, func(s string) bool { return s == "" || len(s) > maxFieldBytes }) {
		return nil
	}
	delete(f, "tags")
	return tags
}

func list(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	}
	return []any{v}
}

// add는 이름이 겹치는 값을 배열로 합친다. ECS에서는 필드 하나에 값이 여럿일 수 있다.
func (f ecsFields) add(name string, v any) {
	if old, dup := f[name]; dup {
		v = append(list(old), list(v)...)
	}
	f[name] = v
}

type ecsParser struct {
	dec       *json.Decoder
	nameBytes int // 더 만들 수 있는 이름 길이의 합
}

func parseECS(line []byte) (ecsFields, error) {
	if len(line) == 0 || line[0] != '{' || !json.Valid(line) {
		return nil, errors.New("not a JSON object")
	}
	// API가 attributes에 허용하는 만큼이다. 깊이 중첩된 긴 이름은 펼치면 수 GiB가 될 수 있다.
	p := ecsParser{dec: json.NewDecoder(bytes.NewReader(line)), nameBytes: max(32*len(line), 256<<10)}
	p.dec.UseNumber()
	if _, err := p.dec.Token(); err != nil {
		return nil, err
	}
	f := ecsFields{}
	return f, p.object(f, "")
}

// object는 여는 괄호 다음부터 읽어 중첩된 이름을 점으로 잇는다. null과 빈 객체, 비었거나 null뿐인 배열은 값이 없는 것이다.
func (p *ecsParser) object(f ecsFields, prefix string) error {
	for p.dec.More() {
		key, err := p.dec.Token()
		if err != nil {
			return err
		}
		if p.nameBytes -= len(prefix) + len(key.(string)); p.nameBytes < 0 {
			return errors.New("too many values under long names")
		}
		name := prefix + key.(string)
		tok, err := p.dec.Token()
		if err != nil {
			return err
		}
		if tok == json.Delim('{') {
			if err := p.object(f, name+"."); err != nil {
				return err
			}
			continue
		}
		v, err := p.value(tok)
		if err != nil {
			return err
		}
		if items, isArray := v.([]any); v != nil && (!isArray || slices.ContainsFunc(items, func(v any) bool { return v != nil })) {
			f.add(name, v)
		}
	}
	_, err := p.dec.Token()
	return err
}

// value는 tok으로 시작하는 값을 읽는다. 저장할 수 없는 큰 수는 문자열로 바꾼다.
func (p *ecsParser) value(tok json.Token) (any, error) {
	switch tok := tok.(type) {
	case json.Number:
		if !storableNumber(tok.String()) {
			return tok.String(), nil
		}
	case json.Delim:
		if tok == '{' {
			f := ecsFields{}
			return f, p.object(f, "")
		}
		items := []any{}
		for p.dec.More() {
			tok, err := p.dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := p.value(tok)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		_, err := p.dec.Token()
		return items, err
	}
	return tok, nil
}

// storableNumber는 API의 attributes 검사와 같은 범위다. 어긋나도 ecsLine이 다시 확인하므로 이벤트는 사라지지 않는다.
func storableNumber(s string) bool {
	if len(s) > maxFieldBytes {
		return false
	}
	var err error
	if strings.ContainsAny(s, ".eE") {
		_, err = strconv.ParseFloat(s, 64)
	} else if _, err = strconv.ParseInt(s, 10, 64); err != nil {
		_, err = strconv.ParseUint(s, 10, 64)
	}
	return err == nil
}
