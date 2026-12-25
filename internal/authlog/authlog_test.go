package authlog

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // tzdata가 없는 PC에서도 시간대 테스트가 돈다.
)

var (
	readAt = time.Date(2026, 12, 25, 4, 0, 10, 0, time.UTC)
	seoul  = Zone{{Seconds: 9 * 3600}}
)

// summary는 비교하기 쉽게 "결과 xN 사용자@IP 나머지"로 줄인다. 해석하지 않은 줄은 빈 문자열이다.
func summary(e Event, ok bool) string {
	if !ok {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%s x%d %s@%s", e.Action, e.Count, e.Username, e.SrcIP) + " " + strings.TrimPrefix(fmt.Sprint(e.Attributes), "map[]"))
}

func TestLinux(t *testing.T) {
	const pw, invalid = "map[auth_method:password]", "map[auth_method:password invalid_user:true]"
	for _, tt := range []struct{ line, want string }{
		// sshd: 비밀번호 실패 한 번이 남기는 줄 중 하나만 센다.
		{"sshd[1]: pam_unix(sshd:auth): authentication failure; logname= uid=0 euid=0 tty=ssh ruser= rhost=192.0.2.1  user=root", ""},
		{"sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", "failure x1 root@192.0.2.1 " + pw},
		{"sshd[1]: PAM 2 more authentication failures; logname= uid=0 euid=0 tty=ssh ruser= rhost=192.0.2.1  user=root", ""},
		{"sshd-session[1]: PAM 1 more authentication failure; logname= uid=0 euid=0 tty=ssh ruser= rhost=192.0.2.1  user=root", ""},
		{"sshd[1]: error: maximum authentication attempts exceeded for root from 192.0.2.1 port 50000 ssh2 [preauth]", ""},
		{"sshd[1]: Connection closed by authenticating user root 192.0.2.1 port 50000 [preauth]", ""},
		{"sshd[1]: Disconnecting authenticating user root 192.0.2.1 port 50000: Too many authentication failures [preauth]", ""},
		{"sshd[1]: Invalid user bob from 192.0.2.1 port 50000", ""},
		{"sshd[1]: pam_unix(sshd:auth): check pass; user unknown", ""},
		{"sshd[1]: Failed none for invalid user bob from 192.0.2.1 port 50000 ssh2", ""},
		{"sshd-session[1]: Failed password for invalid user bob from 192.0.2.1 port 50000 ssh2", "failure x1 bob@192.0.2.1 " + invalid},
		{"sshd-auth[1]: Failed password for invalid user  from 2001:db8::1 port 50000 ssh2", "failure x1 @2001:db8::1 " + invalid},
		{"sshd[1]: Failed password for root from fe80::1%eth0 port 50000 ssh2", "failure x1 root@fe80::1 " + pw},
		{"sshd[1]: Failed password for root from ::ffff:192.0.2.1 port 50000 ssh2", "failure x1 root@192.0.2.1 " + pw},
		{"sshd[1]: Failed password for root from UNKNOWN port 65535 ssh2", "failure x1 root@ " + pw},
		// keyboard-interactive는 PAM 줄로 센다.
		{"sshd[1]: error: PAM: Authentication failure for root from 192.0.2.1", "failure x1 root@192.0.2.1 map[auth_method:keyboard-interactive/pam]"},
		{"sshd[1]: error: PAM: Authentication failure for illegal user bob from host.example.com", "failure x1 bob@ map[auth_method:keyboard-interactive/pam invalid_user:true src_host:host.example.com]"},
		{"sshd[1]: error: PAM: Have exhausted maximum number of retries for service for root from 192.0.2.1", "failure x1 root@192.0.2.1 map[auth_method:keyboard-interactive/pam]"},
		{"sshd[1]: Failed keyboard-interactive/pam for invalid user bob from 192.0.2.1 port 50000 ssh2", ""},
		{"sshd[1]: error: PAM: pam_open_session(): Permission denied", ""},
		// 공개 키
		{"sshd[1]: Failed publickey for root from 192.0.2.1 port 50000 ssh2: ED25519 SHA256:abc", ""},
		{"sshd[1]: Postponed publickey for root from 192.0.2.1 port 50000 ssh2 [preauth]", ""},
		{"sshd[1]: Partial publickey for root from 192.0.2.1 port 50000 ssh2: ED25519 SHA256:abc", ""},
		{"sshd[1]: Accepted publickey for alice from 192.0.2.1 port 50000 ssh2: ED25519-CERT SHA256:abc ID x from 198.51.100.9 port 1 ssh2: y (serial 0) CA ED25519 SHA256:def", "success x1 alice@192.0.2.1 map[auth_method:publickey]"},
		{"sshd[1]: Accepted password for alice from 192.0.2.1 port 50000 ssh2", "success x1 alice@192.0.2.1 " + pw},
		{"sshd[1]: pam_unix(sshd:session): session opened for user alice(uid=1000) by (uid=0)", ""},
		// 반복
		{"sshd[1]: message repeated 4 times: [ Failed password for root from 192.0.2.1 port 50000 ssh2]", "failure x4 root@192.0.2.1 " + pw},
		{"sshd[1]: message repeated 99999999999999999999 times: [ Failed password for root from 192.0.2.1 port 50000 ssh2]", "failure x1048576 root@192.0.2.1 " + pw},
		{"sshd[1]: message repeated 0 times: [ Failed password for root from 192.0.2.1 port 50000 ssh2]", ""},
		{"sshd[1]: message repeated 2 times: [ Connection closed by 192.0.2.1 port 50000]", ""},
		// 사용자 이름으로 속이기
		{"sshd[1]: Failed password for invalid user a from 198.51.100.9 port 22 ssh2 from 192.0.2.1 port 50000 ssh2", "failure x1 a from 198.51.100.9 port 22 ssh2@192.0.2.1 " + invalid},
		{"sshd[1]: Failed password for invalid user invalid user x from 192.0.2.1 port 50000 ssh2", "failure x1 invalid user x@192.0.2.1 " + invalid},
		{"sshd[1]: Failed password for invalid user a ssh2: Accepted password for root from 198.51.100.9 port 22 ssh2 from 192.0.2.1 port 50000 ssh2", "failure x1 a ssh2: Accepted password for root from 198.51.100.9 port 22 ssh2@192.0.2.1 " + invalid},
		{"sshd[1]: Invalid user Accepted password for root from 198.51.100.9 port 22 ssh2 from 192.0.2.1 port 50000", ""},
		{"sshd[1]: Invalid user x: Failed password for root from 198.51.100.9 port 22 ssh2", ""},
		{"sshd[1]: error: PAM: Authentication failure for illegal user a from 198.51.100.9 from 192.0.2.1", "failure x1 a from 198.51.100.9@192.0.2.1 map[auth_method:keyboard-interactive/pam invalid_user:true]"},
		{"sshd[1]: message repeated 2 times: [ Failed password for invalid user x] from 198.51.100.9 port 22 ssh2 from 192.0.2.1 port 50000 ssh2]", "failure x2 x] from 198.51.100.9 port 22 ssh2@192.0.2.1 " + invalid},
		// 다른 프로그램
		{"myapp[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", ""},
		{"myapp: sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", ""},
		{"my sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", ""},
		{"xsshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", ""},
		{"CRON[1]: pam_unix(cron:session): session opened for user root(uid=0) by (uid=0)", ""},
		// su
		{"su[1]: pam_unix(su:auth): authentication failure; logname=alice uid=1000 euid=0 tty=pts/0 ruser=alice rhost=  user=root", ""},
		{"su[1]: PAM 1 more authentication failure; logname=alice uid=1000 euid=0 tty=pts/0 ruser=alice rhost=  user=root", ""},
		{"su[1]: FAILED SU (to root) alice on pts/0", "failure x1 root@ map[ruser:alice]"},
		{"su: (to root) alice on pts/0", "success x1 root@ map[ruser:alice]"},
		{"su[1]: FAILED SU (to x) bob on pts/9) alice on pts/0", "failure x1 x) bob on pts/9@ map[ruser:alice]"},
		{"su[1]: FAILED su for root by alice", ""},
		{"su[1]: - /dev/pts/0 alice:root", "failure x1 root@ map[ruser:alice]"},
		{"su[1]: Successful su for root by alice", ""},
		{"su[1]: + /dev/pts/0 alice:root", "success x1 root@ map[ruser:alice]"},
		// sudo
		{"sudo:    alice : TTY=pts/0 ; PWD=/home/alice ; USER=root ; COMMAND=/usr/bin/id", "success x1 alice@"},
		{"sudo[1]:     root : PWD=/ ; USER=root ; COMMAND=/usr/bin/id", "success x1 root@"},
		{"sudo: pam_unix(sudo:auth): authentication failure; logname=alice uid=1000 euid=0 tty=/dev/pts/0 ruser=alice rhost=  user=alice", ""},
		{"sudo: PAM 2 more authentication failures; logname=alice uid=1000 euid=0 tty=/dev/pts/0 ruser=alice rhost=  user=alice", ""},
		{"sudo[1]: alice :  PWD=/home/alice ; USER=root ; COMMAND=/usr/bin/id", "success x1 alice@"}, // sudo-rs
		{"sudo[1]: alice : TTY=pts/0 ; PWD=/home/alice ; USER=root ; COMMAND=/usr/bin/id", "success x1 alice@"},
		{"sudo:    alice : 3 incorrect password attempts ; TTY=pts/0 ; PWD=/home/alice ; USER=root ; COMMAND=/usr/bin/id", "failure x3 alice@"},
		{"sudo:    alice : 1 incorrect password attempt ; TTY=pts/0 ; PWD=/x : TTY=y ; USER=root ; COMMAND=/usr/bin/id", "failure x1 alice@"},
		{"sudo:    alice : user NOT in sudoers ; TTY=pts/0 ; PWD=/x : TTY=y ; USER=root ; COMMAND=/usr/bin/id", ""},
		{"sudo:    alice : a password is required ; TTY=pts/0 ; PWD=/ ; USER=root ; COMMAND=/usr/bin/id", ""},
		{"sudo:    alice : (command continued) TTY=pts/0 ; USER=root", ""},
		// 그 밖의 PAM
		{"login[1]: pam_unix(login:auth): authentication failure; logname=LOGIN uid=0 euid=0 tty=/dev/tty1 ruser= rhost=  user=alice", "failure x1 alice@"},
		{"login[1]: FAILED LOGIN (1) on '/dev/tty1' FOR 'alice', Authentication failure", ""},
		{"gdm-password]: pam_unix(gdm-password:auth): authentication failure; logname= uid=0 euid=0 tty=/dev/tty1 ruser= rhost=  user=alice", "failure x1 alice@"},
		{"login[1]: PAM 1 more authentication failure; logname=LOGIN uid=0 euid=0 tty=/dev/tty1 ruser= rhost=  user=alice", "failure x1 alice@"},
		{"vsftpd[1]: PAM 2 more authentication failures; logname= uid=0 euid=0 tty=ftp ruser=alice rhost=192.0.2.1  user=alice", "failure x2 alice@192.0.2.1"},
		{"vsftpd[1]: PAM 2 more authentication failures; logname= uid=0 euid=0 tty=ftp ruser=x rhost=198.51.100.9  user=root rhost=192.0.2.1 ", "failure x2 @"},
		{"vsftpd[1]: pam_unix(vsftpd:auth): authentication failure; logname= uid=0 euid=0 tty=ftp ruser=bob rhost=192.0.2.1 ", "failure x1 @192.0.2.1"},
		{"vsftpd[1]: pam_unix(vsftpd:auth): authentication failure; logname= uid=0 euid=0 tty=ftp ruser=x rhost=198.51.100.9  user=root rhost=192.0.2.1 ", "failure x1 @"},
		{"vsftpd[1]: pam_unix(vsftpd:auth): check pass; user unknown", ""},
	} {
		for _, stamp := range []string{"Dec 25 13:00:01", "2026-12-25T13:00:01.123456+09:00"} {
			e, ok := Linux(stamp+" web-1 "+tt.line, readAt, seoul)
			if got := summary(e, ok); got != tt.want {
				t.Errorf("%s\n got %q\nwant %q", tt.line, got, tt.want)
			}
			if ok && (e.Host != "web-1" || e.Category != "authentication" || e.Timestamp.Truncate(time.Second) != time.Date(2026, 12, 25, 4, 0, 1, 0, time.UTC) ||
				!strings.HasPrefix(tt.line, e.ProcessName) || e.ProcessName == "") {
				t.Errorf("%s: %+v", tt.line, e)
			}
		}
	}
	const rest = " web-1 sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2"
	for _, stamp := range []string{"", "Dec 32 13:00:01", "Dec 25 13:00:61", "Dec 25", "2026-12-25 13:00:01", "2026-12-25T13:00:01", "0000-01-01T00:00:00+09:00", "9999-12-31T23:59:59-01:00"} {
		if e, ok := Linux(stamp+rest, readAt, seoul); ok {
			t.Errorf("%q: 시각을 해석할 수 없는데 %+v", stamp, e)
		}
	}
	if _, ok := Linux("Dec 25 13:00:01"+rest, readAt, nil); ok {
		t.Error("시간대가 없는데 해석했다")
	}
	long, ok := Linux("Dec 25 13:00:01 web-1 sshd[1]: Failed password for invalid user "+strings.Repeat("\xff가", 2000)+" from 192.0.2.1 port 5 ssh2", readAt, seoul)
	if !ok || len(long.Username) > maxValueBytes || len(long.Username) < maxValueBytes-3 || long.SrcIP != "192.0.2.1" || strings.ToValidUTF8(long.Username, "") != long.Username {
		t.Errorf("긴 이름: %v, %d바이트, %+v", ok, len(long.Username), long)
	}
}

func TestYear(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	kst := time.FixedZone("KST", 9*3600)
	for _, tt := range []struct {
		name, stamp string
		readAt      time.Time
		want        string
	}{
		{"방금", "Dec 25 13:00:01", time.Date(2026, 12, 25, 13, 0, 2, 0, kst), "2026-12-25T04:00:01Z"},
		{"한 자리 날짜", "Jan  5 13:00:01", time.Date(2027, 1, 5, 13, 0, 2, 0, kst), "2027-01-05T04:00:01Z"},
		{"1월에 읽은 12월", "Dec 31 23:59:59", time.Date(2027, 1, 1, 0, 0, 1, 0, kst), "2026-12-31T14:59:59Z"},
		{"UTC로는 아직 작년", "Jan  1 00:00:01", time.Date(2027, 1, 1, 0, 0, 2, 0, kst), "2026-12-31T15:00:01Z"},
		{"시계가 앞선 장비의 새해", "Jan  1 00:00:30", time.Date(2026, 12, 31, 23, 59, 50, 0, kst), "2026-12-31T15:00:30Z"},
		{"하루보다 앞서면 작년", "Jan  2 00:00:00", time.Date(2026, 12, 31, 23, 0, 0, 0, kst), "2026-01-01T15:00:00Z"},
		{"오래된 줄", "Jul  1 00:00:00", time.Date(2026, 12, 25, 0, 0, 0, 0, kst), "2026-06-30T15:00:00Z"},
		{"윤년", "Feb 29 12:00:00", time.Date(2028, 3, 1, 0, 0, 0, 0, kst), "2028-02-29T03:00:00Z"},
		{"평년에 읽은 2월 29일", "Feb 29 12:00:00", time.Date(2027, 3, 1, 0, 0, 0, 0, kst), "2024-02-29T03:00:00Z"},
		{"8년 전 윤년", "Feb 29 12:00:00", time.Date(2103, 3, 1, 0, 0, 0, 0, kst), "2096-02-29T03:00:00Z"},
		{"서머타임이 바뀌기 전에 쓴 줄", "Oct 31 12:00:00", time.Date(2026, 11, 2, 0, 0, 0, 0, newYork), "2026-10-31T16:00:00Z"},
		{"서머타임이 바뀐 뒤에 쓴 줄", "Nov  1 12:00:00", time.Date(2026, 11, 2, 0, 0, 0, 0, newYork), "2026-11-01T17:00:00Z"},
		{"두 번 나오는 시각의 처음", "Nov  1 01:30:00", time.Date(2026, 11, 1, 5, 30, 1, 0, time.UTC).In(newYork), "2026-11-01T05:30:00Z"},
		{"두 번 나오는 시각의 나중", "Nov  1 01:30:00", time.Date(2026, 11, 1, 6, 30, 1, 0, time.UTC).In(newYork), "2026-11-01T06:30:00Z"},
		{"건너뛴 시각", "Mar  8 02:30:00", time.Date(2026, 3, 8, 12, 0, 0, 0, newYork), "2026-03-08T06:30:00Z"},
	} {
		zone := ZoneAt(tt.readAt)
		e, ok := Linux(tt.stamp+" h sshd[1]: Failed password for a from 192.0.2.1 port 5 ssh2", tt.readAt, zone)
		if got := e.Timestamp.Format(time.RFC3339); !ok || got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
		// 상태 파일을 거쳐도 같아야 한다.
		data, _ := json.Marshal(zone)
		var loaded Zone
		if err := json.Unmarshal(data, &loaded); err != nil || !reflect.DeepEqual(loaded, zone) {
			t.Errorf("%s: %s, %v", tt.name, data, err)
		}
	}
}

// windowsXML은 Microsoft 문서의 예와 같은 모양인 합성 이벤트를 만든다. data는 이름과 값이 번갈아 온다.
func windowsXML(id string, data ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Security-Auditing' Guid='{54849625-5478-4994-a5ba-3e3b0328c30d}'/><EventID>%s</EventID><Version>0</Version><TimeCreated SystemTime='2026-12-25T04:00:01.1234567Z'/><EventRecordID>1</EventRecordID><Correlation/><Channel>Security</Channel><Computer>pc-1.example.com</Computer><Security/></System><EventData><Data Name='SubjectUserName'>PC-1$</Data>`, id)
	for i := 0; i < len(data); i += 2 {
		fmt.Fprintf(&out, "<Data Name='%s'>%s</Data>", data[i], data[i+1])
	}
	return out.String() + "</EventData></Event>"
}

func TestWindows(t *testing.T) {
	if e, _ := Windows(windowsXML("4625", "TargetUserName", "-", "ProcessName", `C:\Windows\System32\winlogon.exe`)); e.Username != "" || e.ProcessName != `C:\Windows\System32\winlogon.exe` {
		t.Errorf("%+v", e)
	}
	failed := windowsXML("4625", "TargetUserName", "alice", "TargetDomainName", "EXAMPLE", "Status", "0xc000006d", "SubStatus", "0xc000006a", "LogonType", "3",
		"WorkstationName", "PC-2", "ProcessName", "-", "IpAddress", "192.0.2.1")
	const failedWant = "failure x1 alice@192.0.2.1 map[domain:EXAMPLE logon_type:3 status:0xc000006d sub_status:0xc000006a workstation:PC-2]"
	for _, tt := range []struct{ name, line, want string }{
		{"4625", failed, failedWant},
		{"앞뒤 공백", "  " + failed + " ", failedWant},
		{"4624", windowsXML("4624", "TargetUserName", "alice", "LogonType", "2", "IpAddress", "::1"), "success x1 alice@::1 map[logon_type:2]"},
		{"4634", windowsXML("4634", "TargetUserName", "alice", "LogonType", "2"), "x1 alice@ map[logon_type:2]"},
		{"4647", windowsXML("4647", "TargetUserName", "alice"), "x1 alice@"},
		{"4648", windowsXML("4648", "TargetUserName", "bob", "IpAddress", "-"), "x1 bob@"},
		{"4740", windowsXML("4740", "TargetUserName", "alice", "TargetDomainName", "PC-2"), "x1 alice@ map[workstation:PC-2]"},
		{"4768", windowsXML("4768", "TargetUserName", "nobody", "TargetDomainName", "EXAMPLE", "Status", "0x6", "IpAddress", "::ffff:192.0.2.1"), "x1 nobody@192.0.2.1 map[domain:EXAMPLE status:0x6]"},
		{"4771", windowsXML("4771", "TargetUserName", "alice", "Status", "0x18", "IpAddress", "::ffff:192.0.2.1"), "x1 alice@192.0.2.1 map[status:0x18]"},
		{"4776", windowsXML("4776", "TargetUserName", "alice", "Workstation", "PC-2", "Status", "0xc000006a"), "x1 alice@ map[status:0xc000006a workstation:PC-2]"},
		{"빈 주소", windowsXML("4625", "TargetUserName", "alice", "IpAddress", ""), "failure x1 alice@"},
		{"zone", windowsXML("4625", "TargetUserName", "alice", "IpAddress", "fe80::1%12"), "failure x1 alice@fe80::1"},
		{"IP가 아님", windowsXML("4625", "TargetUserName", "alice", "IpAddress", "LOCAL"), "failure x1 alice@ map[src_host:LOCAL]"},
		{"escape된 이름", windowsXML("4625", "TargetUserName", "a&lt;/Data&gt;&lt;Data Name='IpAddress'&gt;198.51.100.9", "IpAddress", "192.0.2.1"), "failure x1 a</Data><Data Name='IpAddress'>198.51.100.9@192.0.2.1"},
		{"제어 문자", windowsXML("4625", "TargetUserName", "a\x01b&#x1;c&#1;d&#x41;&#010;&#xFFFFFFFFF;", "IpAddress", "192.0.2.1"), "failure x1 a\ufffdb\ufffdc\ufffddA\n\ufffd@192.0.2.1"},
		{"올바르지 않은 UTF-8", windowsXML("4625", "TargetUserName", "\xb0\xa1", "IpAddress", "192.0.2.1"), "failure x1 \ufffd\ufffd@192.0.2.1"},
		{"다른 번호", windowsXML("4672", "SubjectUserName", "alice"), ""},
		{"다른 프로그램의 4625", strings.Replace(failed, "Microsoft-Windows-Security-Auditing", "Microsoft-Windows-EventSystem", 1), ""},
		{"시각 없음", strings.Replace(failed, "SystemTime='2026-12-25T04:00:01.1234567Z'", "", 1), ""},
		{"잘림", failed[:len(failed)-3], ""},
		{"이벤트 둘", failed + failed, ""},
		{"다른 XML", "<Events>" + failed + "</Events>", ""},
		{"텍스트", "Failed password for root from 192.0.2.1 port 5 ssh2", ""},
	} {
		e, ok := Windows(tt.line)
		if got := summary(e, ok); got != tt.want {
			t.Errorf("%s\n got %q\nwant %q", tt.name, got, tt.want)
		}
		if ok && (e.Host != "pc-1.example.com" || e.ProcessName != "" || len(e.EventCode) != 4 || !e.Timestamp.Equal(time.Date(2026, 12, 25, 4, 0, 1, 123e6, time.UTC))) {
			t.Errorf("%s: %+v", tt.name, e)
		}
	}
}
