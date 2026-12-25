package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/authlog"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/search"
	migrations "minisiem/migrations/clickhouse"
)

const failedLogin = "Failed password for root from 192.0.2.1 port 50000 ssh2"

// authLogLine은 지금 시각으로 rsyslog의 전통 형식 줄을 만든다.
func authLogLine(message string) string {
	return time.Now().Format(time.Stamp) + " web-1 sshd[1]: " + message + "\n"
}

// setLocal은 PC의 시간대를 바꾼다.
func setLocal(t *testing.T, loc *time.Location) {
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
}

func TestAuthLines(t *testing.T) {
	inBubble(t, "linux-auth", func(t *testing.T, f *fixture) {
		f.format = formatLinux
		// 가짜 시계의 지금은 2000-01-01T00:00:00Z다. 로그에 끼어든 JSON도 필드를 정하지 못한다.
		lines := []string{
			strings.TrimSpace(authLogLine(failedLogin)),
			strings.TrimSpace(authLogLine("Connection closed by authenticating user root 192.0.2.1 port 50000 [preauth]")),
			strings.TrimSpace(jsonLine("json", "")),
			"1999-11-01T00:00:00Z web-1 sshd[1]: " + failedLogin, // 30일보다 오래됐다.
			strings.TrimSpace(authLogLine("message repeated 3 times: [ " + failedLogin + "]")),
		}
		f.append(f.path, strings.Join(lines, "\n")+"\n")
		f.during()
		f.want(lines[0], lines[1], lines[2], lines[4], lines[4], lines[4])
		if ev := f.store.events[0]; ev.SourceType != "auth" || ev.Source != "test" || ev.Severity != 3 || ev.Category != "authentication" || ev.Action != "failure" ||
			ev.SrcIP.String() != "192.0.2.1" || ev.Username != "root" || ev.Host != "web-1" || ev.ProcessName != "sshd" {
			t.Errorf("%+v", ev)
		}
		for _, ev := range f.store.events[1:3] {
			if ev.SourceType != "application" || ev.Category != "" || ev.Action != "" || !ev.Timestamp.Equal(f.requestedAt[0]) {
				t.Errorf("인증이 아닌 줄: %+v", ev)
			}
		}
		offset := len(strings.Join(lines[:3], "\n")) + 1
		f.wantLog(fmt.Sprintf(`"msg":"line rejected","offset":%d,"reason":"timestamp: is older than`, offset), true)
		f.wantLog("Failed password", false)
	})
	inBubble(t, "windows-security", func(t *testing.T, f *fixture) {
		f.format = formatWindows
		line := `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Security-Auditing'/><EventID>4625</EventID>` +
			`<TimeCreated SystemTime='2000-01-01T00:00:00.1234567Z'/><Computer>pc-1</Computer></System><EventData><Data Name='TargetUserName'>alice</Data><Data Name='IpAddress'>192.0.2.1</Data></EventData></Event>`
		f.append(f.path, "\ufeff"+line+"\r\n<Event>\r\n")
		f.during()
		f.want(line, "<Event>")
		if ev := f.store.events[0]; ev.EventCode != "4625" || ev.Action != "failure" || ev.Username != "alice" || ev.Host != "pc-1" || ev.SrcIP.String() != "192.0.2.1" {
			t.Errorf("%+v", ev)
		}
	})
	inBubble(t, "반복 상한과 batch 한도", func(t *testing.T, f *fixture) {
		f.format = formatLinux
		many := authLogLine("message repeated 5000 times: [ " + failedLogin + "]")
		text := strings.Repeat("텍스트\n", event.MaxBulkEvents-maxRepeat+1) + many + "끝\n"
		f.append(f.path, text)
		f.during()
		// 반복 줄이 다 들어가지 않으면 나누지 않고 다음 batch로 보낸다.
		if n := len(f.store.events); n != event.MaxBulkEvents+2 || len(f.keys) != 2 || strings.Count(f.bodies[1], "\n") != maxRepeat+1 {
			t.Errorf("%d건 저장, 요청 %d번", n, len(f.keys))
		}
		f.wantLog(fmt.Sprintf(`"msg":"repeated line counted only up to the limit","offset":%d,"repeated":5000,"counted":100`, strings.Index(text, many)), true)
	})
	inBubble(t, "아주 긴 줄", func(t *testing.T, f *fixture) {
		f.format = formatLinux
		// 앞의 것은 JSON에서 6배로 늘어 256KiB를 넘고, 뒤의 것은 넘지 않지만 100번 되풀이하면 본문 한도를 넘는다.
		long := func(char string) string {
			return "Failed password for invalid user " + strings.Repeat(char, event.MaxEventBytes-2000) + " from 192.0.2.1 port 50000 ssh2"
		}
		f.append(f.path, authLogLine(long("\x01"))+strings.Repeat(authLogLine("message repeated 100 times: [ "+long("x")+"]"), 5))
		f.during()
		if n := len(f.store.events); n != 1+5*maxRepeat {
			t.Errorf("%d건 저장", n)
		}
		for _, ev := range f.store.events {
			if ev.Action != "failure" || ev.SrcIP.String() != "192.0.2.1" {
				t.Fatalf("%+v", ev)
			}
		}
		f.wantLog(`"line rejected"`, false)
	})
}

// 꺼졌다 켜지는 사이 해가 바뀌고 형식 옵션과 PC의 시간대가 달라져도 보내던 요청은 바이트까지 같아야 한다.
func TestAuthRestart(t *testing.T) {
	setLocal(t, time.FixedZone("KST", 9*3600))
	inBubble(t, "재전송", func(t *testing.T, f *fixture) {
		time.Sleep(time.Until(time.Date(2000, 12, 31, 14, 59, 50, 0, time.UTC))) // KST로 새해 10초 전
		f.format = formatLinux
		// 새해 줄은 시계가 조금 앞선 장비가 썼다.
		text := authLogLine(failedLogin) + "Jan  1 00:00:05 web-1 sshd[1]: message repeated 2 times: [ " + failedLogin + "]\n" + authLogLine("인증 아님")
		f.append(f.path, text)
		var atCrash []byte
		f.intercept = func(_ http.ResponseWriter, r *http.Request) error {
			f.api.ServeHTTP(httptest.NewRecorder(), r)
			atCrash, _ = os.ReadFile(f.statePath())
			return errors.New("connection reset")
		}
		stop := f.start()
		synctest.Wait()
		f.must(stop())
		f.must(os.WriteFile(f.statePath(), atCrash, 0o600))
		if len(f.store.events) != 4 || !f.store.events[2].Timestamp.Equal(time.Date(2000, 12, 31, 15, 0, 5, 0, time.UTC)) {
			t.Fatalf("%+v", f.store.events)
		}

		time.Sleep(48 * time.Hour)
		time.Local = time.FixedZone("EST", -5*3600)
		f.format, f.text, f.intercept = formatWindows, textOptions{"other", "other", "other", 5}, nil
		sent := len(f.keys)
		f.during()
		if len(f.keys) != sent+1 || f.keys[sent] != f.keys[0] || f.bodies[sent] != f.bodies[0] {
			t.Errorf("다른 요청을 보냈다\n%s\n%s", f.bodies[0], f.bodies[len(f.bodies)-1])
		}
		if len(f.store.events) != 4 {
			t.Errorf("%d건 저장", len(f.store.events))
		}
		f.format = formatLinux
		time.Local = time.FixedZone("EST", -5*3600)
		f.append(f.path, authLogLine(failedLogin))
		f.during()
		if ev := f.store.events[len(f.store.events)-1]; ev.Action != "failure" || time.Since(ev.Timestamp) > time.Hour {
			t.Errorf("다음 batch에 새 옵션과 시간대를 쓰지 않았다: %+v", ev)
		}
	})
}

// format이 없던 버전의 상태 파일에 남은 batch는 형식을 새로 지정해도 그 버전과 같은 본문이어야 한다.
func TestStateWithoutFormat(t *testing.T) {
	inBubble(t, "이전 상태", func(t *testing.T, f *fixture) {
		f.format = formatLinux
		login := authLogLine(failedLogin)
		text := login + jsonLine("json", "")
		f.append(f.path, text)
		file, err := openFile(f.path)
		f.must(err)
		print, err := fingerprint(file, int64(len(text)))
		f.must(errors.Join(err, file.Close()))
		f.must(os.WriteFile(f.statePath(), fmt.Appendf(nil,
			`{"file":%q,"id":"OLD","offset":0,"end":%d,"skipping":false,"end_skipping":false,"fingerprint":%q,"read_at":"1999-12-31T23:59:00.1239Z","text":{"source_type":"application","source":"app.log","severity":1}}`,
			f.path, len(text), print), 0o600))
		f.append(f.path, login)
		f.during()
		want := `{"timestamp":"1999-12-31T23:59:00.123Z","source_type":"application","source":"app.log","severity":1,"message":"` + strings.TrimSpace(login) + `"}` + "\n" + jsonLine("json", "")
		if len(f.keys) != 2 || f.keys[0] != "OLD-0" || f.bodies[0] != want {
			t.Fatalf("%q\n got %s\nwant %s", f.keys, f.bodies[0], want)
		}
		if ev := f.store.events[len(f.store.events)-1]; ev.Action != "failure" {
			t.Errorf("다음 줄을 새 형식으로 읽지 않았다: %+v", ev)
		}
	})
}

// 실제 프로세스, API, ClickHouse를 거쳐 로그인 실패 5번이 기본 규칙의 검색식으로 정확히 5건 세어져야 한다.
func TestAuthDatabase(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, store, nil, nil)
	var first sync.Once
	process := make(chan *os.Process, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kill := false
		first.Do(func() { kill = true })
		if !kill {
			handler.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(httptest.NewRecorder(), r) // 저장한 직후 응답을 받기 전에 강제로 끝낸다.
		_ = (<-process).Kill()
	}))
	defer server.Close()

	const pam = "logname= uid=0 euid=0 tty=ssh ruser= rhost=192.0.2.1  user=root"
	var text strings.Builder
	for _, message := range []string{
		"pam_unix(sshd:auth): authentication failure; " + pam,
		failedLogin,
		"message repeated 2 times: [ " + failedLogin + "]",
		"error: maximum authentication attempts exceeded for root from 192.0.2.1 port 50000 ssh2 [preauth]",
		"PAM 2 more authentication failures; " + pam,
		"Failed publickey for root from 192.0.2.1 port 50001 ssh2: ED25519 SHA256:abc",
		failedLogin,
		"Invalid user a from 198.51.100.9 port 1 ssh2 from 192.0.2.1 port 50002",
		"Failed password for invalid user a from 198.51.100.9 port 1 ssh2 from 192.0.2.1 port 50002 ssh2",
		"Connection closed by invalid user a 192.0.2.1 port 50002 [preauth]",
		"Accepted password for alice from 192.0.2.1 port 50003 ssh2",
	} {
		text.WriteString(authLogLine(message))
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.log")
	if err := os.WriteFile(path, []byte(text.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	start := func() *exec.Cmd {
		child := exec.Command(os.Args[0], "-file", path, "-state", filepath.Join(dir, "state.json"), "-url", server.URL, "-format", "linux-auth")
		child.Env = append(os.Environ(), childEnv+"=1")
		child.Stdout, child.Stderr = &logs, &logs
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		return child
	}
	child := start()
	process <- child.Process
	_ = child.Wait()
	child = start()
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()

	stateFile := filepath.Join(dir, "state.json")
	for { // 다시 보낸 batch까지 확인된 상태가 될 때까지 기다린다.
		if s, err := loadState(stateFile, path); err == nil && s.Offset == int64(text.Len()) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("collector가 끝까지 보내지 못했다")
		case <-time.After(100 * time.Millisecond):
		}
	}

	var total uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM events").Scan(&total); err != nil || total != 12 {
		t.Errorf("%d건 저장, %v, want 12", total, err)
	}
	query, err := search.Parse("category=authentication action=failure")
	if err != nil {
		t.Fatal(err)
	}
	by, err := search.ParseGroupField("src_ip")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	groups, err := store.MatchGroups(ctx, query.Filter, &by, search.Scope{TenantID: event.DefaultTenant, From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 1, 10)
	if err != nil || len(groups) != 1 || groups[0].EventCount != 5 || !strings.HasSuffix(groups[0].Value, "192.0.2.1") {
		t.Errorf("%+v, %v", groups, err)
	}
}

// 어떤 줄도 멈추게 하지 못하고, 해석한 이벤트는 시각이 아닌 이유로 API에서 거부되지 않아야 한다.
func FuzzAuthLine(f *testing.F) {
	const xmlLine = `<Event><System><Provider Name='Microsoft-Windows-Security-Auditing'/><EventID>4625</EventID><TimeCreated SystemTime='2026-12-25T04:00:01Z'/></System>` +
		`<EventData><Data Name='TargetUserName'>a&#x1;</Data><Data Name='IpAddress'>fe80::1%1</Data></EventData></Event>`
	for _, line := range []string{
		"Dec 25 13:00:01 h sshd[1]: " + failedLogin, "Feb 29 13:00:01 h sshd[1]: message repeated 9 times: [ " + failedLogin + "]",
		"2026-12-25T13:00:01+24:00 h sshd: error: PAM: x for \xff from ::1%a", "Dec 25 13:00:01 h su: FAILED SU (to a) b on c",
		"Dec 25 13:00:01 h sudo: a : 3 incorrect password attempts ; TTY=x", "Dec 25 13:00:01 h x: pam_unix(x:auth): 2 more authentication failures; logname= rhost=h  user=u",
		xmlLine,
	} {
		f.Add(line)
	}
	now := time.Date(2026, 12, 25, 4, 0, 10, 0, time.UTC)
	f.Fuzz(func(t *testing.T, line string) {
		for _, format := range []string{formatLinux, formatWindows} {
			s := state{Format: format, ReadAt: now, Zone: authlog.ZoneAt(now), Text: textOptions{"application", "test", "", 1}}
			out, count := authLine(s, []byte(line))
			if count == 0 {
				continue
			}
			if again, n := authLine(s, []byte(line)); n != count || !bytes.Equal(out, again) {
				t.Errorf("같은 줄의 결과가 다르다\n%s\n%s", out, again)
			}
			_, err := event.Parse(out, now)
			var invalid event.ValidationError
			if errors.As(err, &invalid) && slices.ContainsFunc(invalid, func(e event.FieldError) bool { return e.Field != "timestamp" }) || err != nil && invalid == nil {
				t.Errorf("%v\n%s", err, out)
			}
			if !json.Valid(out) || bytes.Count(out, []byte("\n")) != 1 {
				t.Errorf("한 줄이 아니다: %s", out)
			}
		}
	})
}
