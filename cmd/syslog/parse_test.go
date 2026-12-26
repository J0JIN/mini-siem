package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"minisiem/internal/authlog"
	"minisiem/internal/event"
)

const failedLogin = "Failed password for root from 192.0.2.1 port 50000 ssh2"

var (
	received = time.Date(2027, 1, 1, 0, 0, 5, 0, time.UTC) // 새해 5초 뒤
	sender   = netip.MustParseAddrPort("127.0.0.1:50000")
)

// decoded는 보낸 JSON 줄이다. 기대한 값과 비교할 수 있게 모두 읽는다.
type decoded struct {
	ev     event.Event
	syslog map[string]any
	attrs  map[string]any
	raw    map[string]any
	count  int
}

// decode는 메시지를 바꾸고 API와 같은 검증을 통과하는지 확인한다.
func decode(t *testing.T, m message) decoded {
	t.Helper()
	out, count := m.encode()
	if bytes.Count(out, []byte("\n")) != 1 {
		t.Fatalf("한 줄이 아니다: %.200s", out)
	}
	ev, err := event.Parse(out, m.at)
	if err != nil {
		t.Fatalf("%v: %.300s", err, out)
	}
	d := decoded{ev: ev, count: count}
	if err := json.Unmarshal(ev.Attributes, &d.attrs); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(ev.Raw, &d.raw); err != nil {
		t.Fatal(err)
	}
	d.syslog, _ = d.attrs["syslog"].(map[string]any)
	return d
}

func tcpMessage(text string) message {
	return message{[]byte(text), received, sender, "tcp", whole}
}

func setLocal(t *testing.T, loc *time.Location) {
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

func TestParse(t *testing.T) {
	setLocal(t, time.FixedZone("KST", 9*3600))
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	type want struct {
		at, host, app, message string // at이 비어 있으면 받은 시각이다.
		severity               uint8
		syslog                 string // transport와 sender를 뺀 값
	}
	for text, w := range map[string]want{
		// RFC 5424 6.5의 예. 시각만 받을 수 있는 범위로 바꿨다.
		"<34>1 2026-12-31T22:14:15.003Z mymachine.example.com su - ID47 - \ufeff'su root' failed for lonvick on /dev/pts/8": {
			"2026-12-31T22:14:15.003Z", "mymachine.example.com", "su", "'su root' failed for lonvick on /dev/pts/8", 4, `{"facility":4,"severity":2,"msgid":"ID47"}`},
		"<165>1 2026-12-31T05:14:15.000003-07:00 192.0.2.1 myproc 8710 - - %% It's time to make the do-nuts.": {
			"2026-12-31T12:14:15Z", "192.0.2.1", "myproc", "%% It's time to make the do-nuts.", 1, `{"facility":20,"severity":5,"procid":"8710"}`},
		`<165>1 2026-12-31T22:14:15.003Z h evntslog - ID47 [exampleSDID@32473 iut="3" eventSource="Application" eventID="1011"][b@1 class="hi\]\"gh"] An application event`: {
			"2026-12-31T22:14:15.003Z", "h", "evntslog", "An application event", 1,
			`{"facility":20,"severity":5,"msgid":"ID47","structured_data":"[exampleSDID@32473 iut=\"3\" eventSource=\"Application\" eventID=\"1011\"][b@1 class=\"hi\\]\\\"gh\"]"}`},
		// 본문이 없으면 원문 전체를 본문으로 쓴다. API는 빈 본문을 받지 않는다.
		`<165>1 2026-12-31T22:14:15Z h app - - [a@1]`: {"2026-12-31T22:14:15Z", "h", "app", `<165>1 2026-12-31T22:14:15Z h app - - [a@1]`, 1, `{"facility":20,"severity":5,"structured_data":"[a@1]"}`},
		`<165>1 - - - - - -`:                          {"", "", "", `<165>1 - - - - - -`, 1, `{"facility":20,"severity":5}`},
		// 틀린 structured data는 본문에 남는다(6.3.5의 예 3, 4).
		`<11>1 - h app - - [a@1 b="c"] [d@1 e="f"]`: {"", "h", "app", `[d@1 e="f"]`, 3, `{"facility":1,"severity":3,"structured_data":"[a@1 b=\"c\"]"}`},
		`<11>1 - h app - - [ a@1 b="c"] m`:          {"", "h", "app", `[ a@1 b="c"] m`, 3, `{"facility":1,"severity":3}`},
		`<11>1 - h app - - [a@1 b="c"`:              {"", "h", "app", `[a@1 b="c"`, 3, `{"facility":1,"severity":3}`},
		`<11>1 - h app - - [a@1]m`:                  {"", "h", "app", `[a@1]m`, 3, `{"facility":1,"severity":3}`},
		// 소수점이 6자리를 넘으면 규격 밖이지만 읽을 수 있다. 날짜가 틀리면 머리말로 보지 않는다.
		"<12>1 2026-12-31T22:14:15.1234567Z h app - - - m": {"2026-12-31T22:14:15.123Z", "h", "app", "m", 2, `{"facility":1,"severity":4}`},
		"<12>1 2026-12-31T25:14:15Z h app - - - m":         {"", "", "", "1 2026-12-31T25:14:15Z h app - - - m", 2, `{"facility":1,"severity":4}`},
		"<12>1 apple":              {"", "", "", "1 apple", 2, `{"facility":1,"severity":4}`},
		"<12>2 - h app - - - m":    {"", "", "", "2 - h app - - - m", 2, `{"facility":1,"severity":4}`},
		"<12>1 - h app  - - m m m": {"", "", "", "1 - h app  - - m m m", 2, `{"facility":1,"severity":4}`},

		// RFC 3164 5.4의 예. 받은 PC의 시간대이고 12월의 줄은 작년이다.
		"<34>Dec 31 22:14:15 mymachine su: 'su root' failed for lonvick on /dev/pts/8": {
			"2026-12-31T13:14:15Z", "mymachine", "su", "'su root' failed for lonvick on /dev/pts/8", 4, `{"facility":4,"severity":2}`},
		"Use the BFG!": {"", "", "", "Use the BFG!", 1, `{}`},
		"<0>1990 Oct 22 10:52:01 TZ-6 scapegoat.dmz.example.org 10.1.2.3 sched[0]: That's All Folks!": {
			"", "", "", "1990 Oct 22 10:52:01 TZ-6 scapegoat.dmz.example.org 10.1.2.3 sched[0]: That's All Folks!", 5, `{"facility":0,"severity":0}`},
		"<13>Jan  1 08:59:59 h app[12]: m":                {"2026-12-31T23:59:59Z", "h", "app", "m", 1, `{"facility":1,"severity":5,"procid":"12"}`},
		"<13>Jan  1 10:00:00 h app: 시계가 한 시간 빠르다":         {"2027-01-01T01:00:00Z", "h", "app", "시계가 한 시간 빠르다", 1, `{"facility":1,"severity":5}`},
		"<13>2026-12-31T22:14:15.5+09:00 h app[12]: m: n": {"2026-12-31T13:14:15.5Z", "h", "app", "m: n", 1, `{"facility":1,"severity":5,"procid":"12"}`},
		"<13>Dec 31 22:14:15 app[12]: 호스트가 없다":            {"2026-12-31T13:14:15Z", "", "app", "호스트가 없다", 1, `{"facility":1,"severity":5,"procid":"12"}`},
		"<13>Dec 31 22:14:15 h http://a b":                {"2026-12-31T13:14:15Z", "h", "", "http://a b", 1, `{"facility":1,"severity":5}`},
		"<13>Dec 31 22:14:15 h (sd-pam)[7]: m\r\n":        {"2026-12-31T13:14:15Z", "h", "(sd-pam)", "m", 1, `{"facility":1,"severity":5,"procid":"7"}`},
		"<13>m\x00": {"", "", "", "m", 1, `{"facility":1,"severity":5}`},

		// 틀린 PRI(4.3.3)
		"<00>m": {"", "", "", "<00>m", 1, `{}`}, "<192>m": {"", "", "", "<192>m", 1, `{}`}, "<>m": {"", "", "", "<>m", 1, `{}`}, "<1234>m": {"", "", "", "<1234>m", 1, `{}`},
		"<191>m": {"", "", "", "m", 1, `{"facility":23,"severity":7}`},

		// 받을 수 없는 시각이면 받은 시각을 쓰고 적힌 시각을 남긴다.
		"<13>1 1970-01-01T00:00:10Z h app - - - m": {"", "h", "app", "m", 1, `{"facility":1,"severity":5,"timestamp":"1970-01-01T00:00:10Z"}`},
		"<13>1 2027-01-02T00:00:00Z h app - - - m": {"", "h", "app", "m", 1, `{"facility":1,"severity":5,"timestamp":"2027-01-02T00:00:00Z"}`},
		"<13>Feb  1 00:00:10 h app: m":             {"", "h", "app", "m", 1, `{"facility":1,"severity":5,"timestamp":"Feb  1 00:00:10"}`},

		// JSON처럼 보여도 본문이다.
		`{"timestamp":"2026-12-31T00:00:00Z","source_type":"auth","source":"x","severity":5,"message":"m"}`: {
			"", "", "", `{"timestamp":"2026-12-31T00:00:00Z","source_type":"auth","source":"x","severity":5,"message":"m"}`, 1, `{}`},
	} {
		d := decode(t, tcpMessage(text))
		when := received
		if w.at != "" {
			when = at(w.at)
		}
		if !d.ev.Timestamp.Equal(when) || d.ev.Host != w.host || d.ev.ProcessName != w.app || d.ev.Message != w.message || d.ev.Severity != w.severity ||
			d.ev.SourceType != "application" || d.ev.Source != "syslog" || d.ev.Category != "" || d.ev.Action != "" || d.ev.SrcIP.IsValid() || d.count != 1 {
			t.Errorf("%s\n got %+v", text, d.ev)
		}
		var syslog map[string]any
		if err := json.Unmarshal([]byte(w.syslog), &syslog); err != nil {
			t.Fatal(err)
		}
		syslog["transport"], syslog["sender"] = "tcp", "127.0.0.1:50000"
		if !reflect.DeepEqual(d.syslog, syslog) {
			t.Errorf("%s\n got %v\nwant %v", text, d.syslog, syslog)
		}
		if original, _ := d.raw["original"].(string); d.ev.Message != strings.TrimRight(text, "\r\n\x00") && original != strings.TrimRight(text, "\r\n\x00") {
			t.Errorf("원문이 없다: %s\n got %q", text, original)
		}
	}
	for i, want := range []uint8{5, 4, 4, 3, 2, 1, 1, 1} {
		if d := decode(t, tcpMessage(fmt.Sprintf("<%d>m", 16*8+i))); d.ev.Severity != want {
			t.Errorf("심각도 %d: %d, want %d", i, d.ev.Severity, want)
		}
	}
	for _, text := range []string{"", "\n", " \r\n", "\x00"} {
		if _, n := tcpMessage(text).encode(); n != 0 {
			t.Errorf("빈 메시지 %q: %d", text, n)
		}
	}
}

// sshd의 줄은 어느 형식으로 와도 collector가 파일에서 읽을 때와 같은 필드가 되어야 한다.
func TestAuth(t *testing.T) {
	setLocal(t, time.FixedZone("KST", 9*3600))
	for _, content := range []string{
		failedLogin, "message repeated 3 times: [ " + failedLogin + "]", "Failed password for invalid user a b from 192.0.2.7 port 1 ssh2",
		"error: PAM: Authentication failure for root from host.example", "Accepted publickey for alice from 2001:db8::1 port 2 ssh2: ED25519 SHA256:abc",
	} {
		const stamp, full = "Dec 31 22:14:15", "2026-12-31T22:14:15+09:00"
		want, ok := authlog.Linux(stamp+" web-1 sshd[1]: "+content, received, authlog.ZoneAt(received.Local()))
		if !ok {
			t.Fatal(content)
		}
		for _, text := range []string{
			"<38>" + stamp + " web-1 sshd[1]: " + content,
			"<38>" + full + " web-1 sshd[1]: " + content,
			"<38>1 " + full + " web-1 sshd 1 - -  " + content, // rsyslog의 본문은 공백으로 시작한다.
			"<38>1 " + full + " web-1 sshd 1 - [a@1 b=\"c\"] \ufeff" + content,
		} {
			d := decode(t, tcpMessage(text))
			severity := uint8(1)
			if want.Action == "failure" {
				severity = 3
			}
			var ip string
			if d.ev.SrcIP.IsValid() {
				ip = d.ev.SrcIP.String()
			}
			if !d.ev.Timestamp.Equal(want.Timestamp) || d.ev.Host != want.Host || d.ev.ProcessName != want.ProcessName || d.ev.Category != want.Category || d.ev.Action != want.Action ||
				ip != want.SrcIP || d.ev.Username != want.Username || d.count != want.Count || d.ev.SourceType != "auth" || d.ev.Severity != severity || d.ev.Message != content {
				t.Errorf("%s\n got %+v\nwant %+v", text, d.ev, want)
			}
			delete(d.attrs, "syslog")
			for key, value := range want.Attributes {
				if d.attrs[key] != value {
					t.Errorf("%s: %s=%v, want %s", text, key, d.attrs[key], value)
				}
			}
			if len(d.attrs) != len(want.Attributes) || d.syslog["procid"] != "1" {
				t.Errorf("%s: %v %v", text, d.attrs, d.syslog)
			}
		}
	}
	// 끝이 잘렸거나 긴 메시지의 가운데면 로그인으로 해석하지 않는다. 가운데는 머리말도 읽지 않는다.
	for p, host := range map[part]string{head: "h", rest: ""} {
		m := tcpMessage("<34>1 - h sshd - - - " + failedLogin)
		m.part = p
		if d := decode(t, m); d.ev.Category != "" || d.ev.Host != host || d.syslog["partial"] != true || (d.syslog["facility"] != nil) != (p == head) {
			t.Errorf("part %d: %+v %v", p, d.ev, d.syslog)
		}
	}
	// 호스트가 없어도, 시계가 틀려도 센다.
	for _, text := range []string{"<38>Dec 31 22:14:15 sshd[1]: " + failedLogin, "<38>1 1970-01-01T00:00:00Z h sshd 1 - - " + failedLogin} {
		if d := decode(t, tcpMessage(text)); d.ev.Action != "failure" || d.ev.SrcIP.String() != "192.0.2.1" {
			t.Errorf("%s: %+v", text, d.ev)
		}
	}
}

// 어떤 메시지도 크기, 이름, 깊이 때문에 API에서 거부되지 않아야 한다.
func TestLimits(t *testing.T) {
	control := strings.Repeat("\x01", maxMessageBytes)
	clip := func(s string) string { return s[:maxMessageBytes] }
	repeated := "message repeated 5000 times: [ Failed password for " + strings.Repeat("\x01", 20000) + " from 192.0.2.1 port 1 ssh2]"
	for name, text := range map[string]string{
		"본문": control, "PRI와 본문": clip("<13>" + control), "틀린 UTF-8": strings.Repeat("\x01\xff", maxMessageBytes/2),
		"structured data":  `<13>1 - h a p m [a@1 b="` + strings.Repeat("\x01", maxMessageBytes-100) + `"]`,
		"structured data와": `<13>1 - h a p m [a@1 b="` + strings.Repeat("\x01", 16000) + `"] ` + strings.Repeat("\x02", 16000),
		"긴 호스트":            "<13>Dec 31 22:14:15 " + strings.Repeat("h", 2000) + " app: m", "긴 이름": "<13>1 - h " + strings.Repeat("a", 2000) + " - - - m",
		"필드 상한":  "<13>1 - " + strings.Repeat("\x01", 1024) + strings.Repeat(" "+strings.Repeat("\x01", 1024), 3) + ` [a@1 b="` + strings.Repeat("\x01", 28000) + `"]`,
		"겹치는 이름": `<13>1 - h a - - [a.b c="1" c="2"][a b.c="3"][a b.c="3"] ` + strings.Repeat("[", 50) + strings.Repeat(`{"a":`, 100),
		// 틀린 글자 하나는 U+FFFD 3바이트가 되고, 이어진 것은 하나로 줄어든다.
		"틀린 호스트":      "<13>Dec 31 22:14:15 " + strings.Repeat("\xffh", 400) + " app: m",
		"틀린 이름":       "<13>1 - h " + strings.Repeat("\xff", 1000) + " - - - m",
		"틀린 호스트의 로그인": "<38>1 - " + strings.Repeat("\xffh", 400) + " sshd - - - " + failedLogin,
		"공백뿐인 반복":     "<38>1 - h sudo - - - " + strings.Repeat("\t", 5000) + " : 3 incorrect password attempts ; TTY=x",
		"NUL":         "<13>1 - h\x00 a\x00 - - [a@1 b=\"\x00\"] \x00 m",
	} {
		d := decode(t, tcpMessage(text))
		if strings.HasPrefix(name, "긴 ") && (d.ev.Host != "" || d.ev.ProcessName != "" || !strings.HasSuffix(text, d.ev.Message)) {
			t.Errorf("%s: %+v", name, d.ev)
		}
	}
	d := decode(t, tcpMessage("<38>1 - h sshd - - - "+repeated))
	if d.count != 5000 || d.ev.Action != "failure" || d.ev.SrcIP.String() != "192.0.2.1" || len(d.ev.Raw)*maxRepeat+maxBatchBytes > 16<<20 {
		t.Errorf("%d건, %d바이트", d.count, len(d.ev.Raw))
	}
}

func FuzzEncode(f *testing.F) {
	for _, text := range []string{
		"<34>1 2026-12-31T22:14:15.003Z h su - ID47 [a@1 b=\"c\\\"\"] \ufeffm", "<34>Dec 31 22:14:15 h sshd[1]: " + failedLogin,
		"<38>1 - " + strings.Repeat("\xffh", 400) + " sshd - - - " + failedLogin, "<13>Dec 31 22:14:15 h " + strings.Repeat("\xff", 400) + ": m",
		"<38>1 - h sudo - - - " + strings.Repeat("\t", 5000) + " : 3 incorrect password attempts ; TTY=x",
		"<13>2026-12-31T22:14:15+24:00 h a: \xff", "<13>Feb 29 22:14:15 a[: ]: b",
	} {
		f.Add(text, byte(0))
	}
	f.Fuzz(func(t *testing.T, text string, p byte) {
		m := tcpMessage(text[:min(len(text), maxMessageBytes)])
		m.part = part(p % 3)
		if out, count := m.encode(); count > 0 {
			decode(t, m)
			if again, _ := m.encode(); !bytes.Equal(out, again) {
				t.Error("같은 메시지의 결과가 다르다")
			}
		}
	})
}
