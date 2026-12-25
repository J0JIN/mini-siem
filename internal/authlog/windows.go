package authlog

import (
	"encoding/xml"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// windowsActions는 해석하는 이벤트다. 시도 하나가 여러 이벤트로 남으므로 로그온을 시도한 컴퓨터에 하나씩 남는
// 4624와 4625만 성공과 실패로 센다. 4776(NTLM)과 4768, 4771(Kerberos)은 계정을 확인한 컴퓨터에 따로 남아 4625와 겹친다.
// Kerberos에서 틀린 비밀번호는 4771, 없는 계정은 4768(status 0x6)에 남는다.
var windowsActions = map[string]string{
	"4624": success, "4625": failure,
	"4634": "", "4647": "", // 로그오프
	"4648": "", // 다른 계정의 자격 증명을 지정해 로그온을 시도함. 결과는 4624나 4625에 있다.
	"4740": "", // 계정 잠금
	"4768": "", "4771": "", "4776": "",
}

type windowsEvent struct {
	XMLName xml.Name `xml:"Event"`
	System  struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		}
		EventID     string
		TimeCreated struct {
			SystemTime string `xml:"SystemTime,attr"`
		}
		Computer string
	}
	Data []struct {
		Name  string `xml:"Name,attr"`
		Value string `xml:",chardata"`
	} `xml:"EventData>Data"`
}

// Windows는 이벤트 하나의 XML인 줄을 해석한다. 보안 감사 이벤트가 아니거나 위의 표에 없으면 false다.
func Windows(line string) (Event, bool) {
	dec := xml.NewDecoder(strings.NewReader(cleanXML(strings.TrimSpace(line))))
	var in windowsEvent
	if dec.Decode(&in) != nil {
		return Event{}, false
	}
	// 뒤에 다른 이벤트가 있으면 조용히 버리지 않고 일반 텍스트로 보낸다.
	if _, err := dec.Token(); err != io.EOF {
		return Event{}, false
	}
	code := strings.TrimSpace(in.System.EventID)
	action, known := windowsActions[code]
	// 다른 프로그램도 같은 번호를 쓴다. 예를 들어 Application 로그의 EventSystem에도 4625가 있다.
	if !known || in.System.Provider.Name != "Microsoft-Windows-Security-Auditing" {
		return Event{}, false
	}
	at, err := time.Parse(time.RFC3339, in.System.TimeCreated.SystemTime)
	if err != nil {
		return Event{}, false
	}
	data := map[string]string{}
	for _, d := range in.Data {
		if d.Value != "-" { // 값이 없다는 뜻이다.
			data[d.Name] = d.Value
		}
	}
	e := Event{
		Timestamp: at, Host: in.System.Computer, Action: action, EventCode: code, Count: 1,
		Username: data["TargetUserName"], ProcessName: data["ProcessName"],
	}
	e.setSource(data["IpAddress"])
	e.set("logon_type", data["LogonType"])
	e.set("status", data["Status"])
	e.set("sub_status", data["SubStatus"])
	e.set("workstation", data["WorkstationName"]+data["Workstation"]) // 뒤의 것은 4776의 이름이다.
	if code == "4740" {
		e.set("workstation", data["TargetDomainName"]) // 4740에서는 잠기게 한 컴퓨터의 이름이다.
	} else {
		e.set("domain", data["TargetDomainName"])
	}
	return e, e.finish()
}

var charRef = regexp.MustCompile(`&#(?:[0-9]+|x[0-9a-fA-F]+);`)

// cleanXML은 XML에 쓸 수 없는 글자를 U+FFFD로 바꾼다. Windows는 사용자 이름의 제어 문자를 그대로 내보낼 수 있는데,
// encoding/xml은 그런 이벤트 전체를 거부한다.
func cleanXML(s string) string {
	valid := func(r rune) bool {
		return r == '\t' || r == '\n' || r == '\r' || r >= 0x20 && r <= 0xD7FF || r >= 0xE000 && r <= 0xFFFD || r >= 0x10000 && r <= 0x10FFFF
	}
	s = strings.Map(func(r rune) rune {
		if valid(r) {
			return r
		}
		return '\ufffd'
	}, s)
	return charRef.ReplaceAllStringFunc(s, func(ref string) string {
		digits, base := ref[2:len(ref)-1], 10
		if digits[0] == 'x' {
			digits, base = digits[1:], 16
		}
		n, err := strconv.ParseInt(digits, base, 32)
		if err != nil || !valid(rune(n)) {
			return "\ufffd"
		}
		return ref
	})
}
