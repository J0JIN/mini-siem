package authlog

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 한 번의 시도를 한 번만 세려고, 같은 시도를 남기는 여러 줄 중 프로그램마다 한 종류만 고른다.
// 문구는 각 프로그램의 소스에서 확인했다.
//
//   - sshd 비밀번호: auth.c auth_log()의 "Failed password". 비밀번호는 시도마다 항상 남는다. pam_unix는 연결에서 첫 실패와
//     끝날 때의 합계만 남기고 같은 시도와 겹치므로 세지 않는다.
//   - sshd keyboard-interactive: auth-pam.c sshpam_query()의 "error: PAM: ...". 같은 시도의 "Failed keyboard-interactive/pam"은
//     있는 사용자의 처음 몇 번에는 기본 로그 수준에서 남지 않아 세지 않는다.
//   - sshd 공개 키 등: 클라이언트는 가진 키를 차례로 내보므로 정상 로그인에서도 "Failed publickey"가 남는다. 세지 않는다.
//   - "Invalid user", "Connection closed by authenticating user", "maximum authentication attempts exceeded" 등은 시도한
//     비밀번호가 없거나 이미 센 시도의 뒷이야기다. 세지 않는다.
//   - su: util-linux log_syslog()의 "(to root) alice on pts/0"과 shadow의 "+ pts/0 alice:root". 실패는 "FAILED SU"와 "-"다.
//   - sudo: 명령 한 줄이 성공, "N incorrect password attempts"가 실패 N번이다.
//   - 그 밖의 프로그램: pam_unix의 "authentication failure" 한 번과 "PAM N more authentication failures" N번. 뒤의 것은 pam_end()가
//     정리하면서 남기므로 모듈 이름 없이 "PAM"으로 시작한다(pam_syslog.c).
//
// 사용자 이름처럼 공격자가 정하는 값은 공백과 이 문구들을 담을 수 있다. 형식이 고정된 쪽에서부터 맞춘다.
var (
	header   = regexp.MustCompile(`(?s)^(\S+) (\S+?)(?:\[\d+\])?: (.*)$`)
	repeated = regexp.MustCompile(`(?s)^message repeated (\d+) times: \[(.*)\]$`) // rsyslog ratelimit.c. 앞에 따로 남긴 한 번은 빠진 수다.

	// 성공한 사용자는 실제 계정이고 뒤의 인증서 정보가 자유로운 값이라 앞에서부터, 실패는 사용자 이름이 자유로운 값이고
	// 뒤에 아무것도 붙지 않아 뒤에서부터 맞춘다.
	sshAccepted = regexp.MustCompile(`(?s)^Accepted (\S+) for (.*?) from (\S+) port \d+ ssh2(?:: .*)?$`)
	sshFailed   = regexp.MustCompile(`(?s)^Failed (password) for (invalid user )?(.*) from (\S+) port \d+ ssh2(?: \[preauth\])?$`)
	sshPAM      = regexp.MustCompile(`(?s)^error: PAM: (?:Have exhausted maximum number of retries for service|.+?) for (illegal user )?(.*) from (\S+)(?: \[preauth\])?$`)

	suUtilLinux = regexp.MustCompile(`(?s)^(FAILED SU )?\(to (.*)\) (\S*) on \S+$`)
	suShadow    = regexp.MustCompile(`(?s)^([+-]) \S+ ([^\s:]*):(.*)$`)

	// 이유가 있는 줄(NOT in sudoers, command not allowed, a password is required)은 비밀번호 실패가 아니다.
	// sudo-rs는 TTY가 없으면 콜론 뒤에 공백을 두 칸 쓴다.
	sudoLine = regexp.MustCompile(`^([^:]+?) : +(?:(\d+) incorrect password attempts? ; )?(?:HOST|TTY|CHROOT|PWD|USER)=`)

	pamUnix = regexp.MustCompile(`(?s)^(?:pam_unix\([^()\s]+:auth\): authentication failure|PAM (\d+) more authentication failures?); logname=.* rhost=(\S*) *(?:user=(.*))?$`)
)

// Linux는 rsyslog가 파일에 쓰는 줄을 해석한다. 시각은 "Dec 25 13:00:01"이나 RFC 3339다. 연도와 시간대가 없으면
// readAt과 zone으로 정한다. 센 결과가 없는 줄이면 false다.
func Linux(line string, readAt time.Time, zone Zone) (Event, bool) {
	at, rest, ok := Time(line, readAt, zone)
	if !ok {
		return Event{}, false
	}
	m := header.FindStringSubmatch(rest)
	if m == nil {
		return Event{}, false
	}
	e := Event{Timestamp: at, Host: m[1], ProcessName: m[2], Count: 1}
	message, times := strings.TrimLeft(m[3], " "), 1
	if r := repeated.FindStringSubmatch(message); r != nil {
		message, times = strings.TrimLeft(r[2], " "), count(r[1])
	}
	switch e.ProcessName {
	case "sshd", "sshd-session", "sshd-auth": // OpenSSH 9.8과 10.0에서 프로그램이 나뉘었다.
		ok = e.sshd(message)
	case "su":
		ok = e.su(message)
	case "sudo":
		ok = e.sudo(message)
	default:
		ok = e.pam(message)
	}
	e.Count *= times
	return e, ok && e.finish()
}

// Time은 줄 앞의 시각을 읽고 그 뒤를 rest로 반환한다. 읽는 형식과 규칙은 Linux와 같다.
func Time(line string, readAt time.Time, zone Zone) (at time.Time, rest string, ok bool) {
	if n := len(time.Stamp); len(line) > n && line[n] == ' ' {
		if wall, err := time.Parse(time.Stamp, line[:n]); err == nil {
			at, ok = zone.resolve(wall, readAt)
			return at, line[n+1:], ok
		}
	}
	stamp, rest, _ := strings.Cut(line, " ")
	at, err := time.Parse(time.RFC3339, stamp)
	return at, rest, err == nil
}

// count는 정규식이 숫자임을 확인한 횟수를 읽는다. 너무 큰 수는 Atoi가 최댓값으로 바꾼다.
func count(digits string) int {
	n, _ := strconv.Atoi(digits)
	return min(n, maxCount)
}

func (e *Event) sshd(message string) bool {
	if m := sshAccepted.FindStringSubmatch(message); m != nil {
		e.Action, e.Username = success, m[2]
		e.set("auth_method", m[1])
		e.setSource(m[3])
		return true
	}
	method, m := "password", sshFailed.FindStringSubmatch(message)
	if m != nil {
		m = m[1:]
	} else if m = sshPAM.FindStringSubmatch(message); m != nil {
		method = "keyboard-interactive/pam"
	} else {
		return false
	}
	e.Action, e.Username = failure, m[2]
	e.set("auth_method", method)
	if m[1] != "" {
		e.set("invalid_user", "true")
	}
	e.setSource(m[3])
	return true
}

// su는 비밀번호를 확인한 계정인 바꿀 대상을 username에, 실행한 계정을 attributes에 넣는다.
func (e *Event) su(message string) bool {
	m := suUtilLinux.FindStringSubmatch(message)
	if m != nil {
		m[2], m[3] = m[3], m[2]
	} else if m = suShadow.FindStringSubmatch(message); m == nil {
		return false
	}
	e.Action, e.Username = success, m[3]
	if m[1] == "FAILED SU " || m[1] == "-" {
		e.Action = failure
	}
	e.set("ruser", m[2])
	return true
}

func (e *Event) sudo(message string) bool {
	m := sudoLine.FindStringSubmatch(message)
	if m == nil {
		return false
	}
	e.Action, e.Username = success, m[1]
	if m[2] != "" {
		e.Action, e.Count = failure, count(m[2])
	}
	return true
}

func (e *Event) pam(message string) bool {
	m := pamUnix.FindStringSubmatch(message)
	if m == nil {
		return false
	}
	e.Action = failure
	if m[1] != "" {
		e.Count = count(m[1])
	}
	// ruser와 user 모두 원격 사용자가 정할 수 있다. rhost가 둘이면 어느 쪽이 진짜인지 알 수 없으므로 실패만 센다.
	if strings.Count(message, " rhost=") == 1 {
		e.Username = m[3]
		e.setSource(m[2])
	}
	return true
}
