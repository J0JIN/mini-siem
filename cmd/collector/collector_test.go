package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/auth"
	"minisiem/internal/event"
	"minisiem/internal/metastore"
)

// memoryStore는 eventstore.Store와 같은 기준으로 중복을 뺀다.
type memoryStore struct{ events []event.Event }

func (m *memoryStore) WithoutDuplicates(_ context.Context, events []event.Event) ([]event.Event, error) {
	var fresh []event.Event
	for _, ev := range events {
		if !ev.StableID || !slices.ContainsFunc(m.events, func(old event.Event) bool {
			return old.ID == ev.ID && old.SourceType == ev.SourceType && old.Timestamp.Equal(ev.Timestamp)
		}) {
			fresh = append(fresh, ev)
		}
	}
	return fresh, nil
}

func (m *memoryStore) Insert(_ context.Context, events []event.Event) (int, error) {
	m.events = append(m.events, events...)
	return len(events), nil
}

func (m *memoryStore) messages() []string {
	out := []string{}
	for _, ev := range m.events {
		out = append(out, ev.Message)
	}
	return out
}

const tokenValue = "TEST-TOKEN-VALUE"

// testToken은 tokenValue만 쓸 수 있는 토큰 저장소다. 저장한 것을 확인하는 검색에는 로그인을 요구하지 않는다.
type testToken struct{ api.MetaStore }

func (testToken) CheckIngestToken(_ context.Context, digest []byte) error {
	if !bytes.Equal(digest, auth.Digest(tokenValue)) {
		return metastore.ErrNotFound
	}
	return nil
}

func (testToken) SessionUser(context.Context, []byte) (string, error) { return "test", nil }

// fixture는 synctest 안에서 실제 파일과 실제 API 처리기로 collector를 돌린다.
type fixture struct {
	t           *testing.T
	dir, path   string
	stateName   string
	text        textOptions
	format      string
	fromEnd     bool
	store       memoryStore
	api         http.Handler
	intercept   func(w http.ResponseWriter, r *http.Request) error // nil이면 api가 응답한다.
	logs        bytes.Buffer
	touched     int
	mu          sync.Mutex // 단계와 요청이 아래 값과 store, intercept를 번갈아 쓴다.
	keys        []string
	bodies      []string
	requestedAt []time.Time
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, dir: t.TempDir(), text: textOptions{"application", "test", "", 1}}
	f.path = filepath.Join(f.dir, "app.log")
	f.api = api.New(slog.New(slog.DiscardHandler), nil, nil, &f.store, nil, testToken{})
	return f
}

func (f *fixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	f.keys, f.bodies = append(f.keys, r.Header.Get("Idempotency-Key")), append(f.bodies, string(body))
	f.requestedAt = append(f.requestedAt, time.Now())
	rec := httptest.NewRecorder()
	if f.intercept == nil {
		f.api.ServeHTTP(rec, r)
	} else if err := f.intercept(rec, r); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

func (f *fixture) statePath() string {
	return filepath.Join(f.dir, cmp.Or(f.stateName, "position.json"))
}

func (f *fixture) start() (stop func() error) {
	c := &collector{
		path: f.path, statePath: f.statePath(), text: f.text, format: f.format, client: &http.Client{Transport: f}, url: "http://test/api/v1/events/bulk", token: tokenValue,
		logger: slog.New(slog.NewJSONHandler(&f.logs, nil)),
	}
	ctx, cancel := context.WithCancel(f.t.Context())
	done := make(chan error, 1)
	go func() { done <- c.run(ctx, f.fromEnd) }()
	return func() error { cancel(); return <-done }
}

// during은 collector가 도는 동안 steps를 차례로 실행한다. 단계마다 더 할 일이 없을 때까지 기다린다.
func (f *fixture) during(steps ...func()) {
	f.t.Helper()
	stop := f.start()
	for _, step := range append([]func(){func() {}}, steps...) {
		func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			step()
		}()
		time.Sleep(time.Minute) // 가짜 시계다.
		synctest.Wait()         // 같은 시각에 깨어난 collector까지 멈춘 뒤에 결과를 본다.
	}
	if err := stop(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) append(path, text string) {
	f.t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = file.WriteString(text)
		err = errors.Join(err, file.Close())
	}
	f.must(err)
	f.touch(path)
}

// write는 파일의 내용을 통째로 바꾼다.
func (f *fixture) write(path, text string) {
	f.t.Helper()
	f.must(os.WriteFile(path, []byte(text), 0o600))
	f.touch(path)
}

// touch는 수정 시각을 가짜 시계에 맞춘다. 같은 시각에 바꾼 파일도 순서대로 조금씩 늦다.
func (f *fixture) touch(path string) {
	f.t.Helper()
	f.touched++
	at := time.Now().Add(-time.Millisecond + time.Duration(f.touched)*time.Microsecond)
	f.must(os.Chtimes(path, at, at))
}

// rotate는 app.log.1을 app.log.2로 밀고 app.log를 app.log.1로 바꾼다.
func (f *fixture) rotate() {
	f.t.Helper()
	if err := os.Rename(f.path+".1", f.path+".2"); !errors.Is(err, os.ErrNotExist) {
		f.must(err)
	}
	f.must(os.Rename(f.path, f.path+".1"))
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) want(messages ...string) {
	f.t.Helper()
	if got := f.store.messages(); !slices.Equal(got, messages) {
		f.t.Errorf("저장된 메시지\n got %.300q\nwant %.300q", got, messages)
	}
}

func (f *fixture) wantLog(text string, want bool) {
	f.t.Helper()
	if strings.Contains(f.logs.String(), text) != want {
		f.t.Errorf("로그에 %q가 있는지 = %v\n%.2000s", text, !want, f.logs.String())
	}
}

func inBubble(t *testing.T, name string, test func(t *testing.T, f *fixture)) {
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { test(t, newFixture(t)) })
	})
}

func jsonLine(message, id string) string {
	return fmt.Sprintf(`{%s"timestamp":"2000-01-01T00:00:00Z","source_type":"auth","source":"sshd","severity":3,"message":"%s"}`+"\n", id, message)
}

func TestLines(t *testing.T) {
	inBubble(t, "형식", func(t *testing.T, f *fixture) {
		f.append(f.path, "\ufeff첫 줄\r\n\r\n  \n  <a> & \\\"b\\\"\n"+jsonLine("json", "")+`{"message": 깨짐}`+"\n[1,2]\ncp949 \xb0\xa1\n끝나지 않은")
		f.during(func() {
			f.want("첫 줄", `  <a> & \"b\"`, "json", `{"message": 깨짐}`, "[1,2]", "cp949 \ufffd\ufffd")
		},
			func() { f.append(f.path, " 줄\n") })
		f.want("첫 줄", `  <a> & \"b\"`, "json", `{"message": 깨짐}`, "[1,2]", "cp949 \ufffd\ufffd", "끝나지 않은 줄")
		if ev := f.store.events[2]; ev.SourceType != "auth" || ev.Severity != 3 || string(ev.Raw) != strings.TrimSpace(jsonLine("json", "")) {
			t.Errorf("JSON 줄이 그대로 저장되지 않았다: %s", ev.Raw)
		}
		if ev := f.store.events[0]; ev.SourceType != "application" || ev.Source != "test" || ev.Severity != 1 || !ev.Timestamp.Equal(f.requestedAt[0]) {
			t.Errorf("%+v", ev)
		}
		if !strings.Contains(f.bodies[0], "<a> &") {
			t.Error("HTML 문자가 escape됐다")
		}
		f.wantLog(`"invalid UTF-8 replaced"`, true)
		f.wantLog(`"line rejected"`, false) // 빈 줄은 보내지 않는다.
		for _, content := range []string{"첫 줄", "깨짐", "cp949", "json\""} {
			f.wantLog(content, false)
		}
	})
	inBubble(t, "너무 긴 줄", func(t *testing.T, f *fixture) {
		longest := strings.Repeat("x", event.MaxEventBytes)
		f.append(f.path, "앞\n"+longest+"yyy\n가운데\n"+strings.Repeat("z", 3*maxBatchBytes))
		f.during(func() { f.want("앞", "가운데") })
		// 긴 줄의 가운데에서 다시 시작해도 나머지를 새 줄로 보지 않는다.
		f.during(func() { f.append(f.path, "zzz") }, func() { f.append(f.path, "zzz\n뒤\n") })
		f.want("앞", "가운데", "뒤")
		if n := strings.Count(f.logs.String(), "line too long"); n != 2 {
			t.Errorf("긴 줄 경고가 %d번이다", n)
		}
		f.wantLog("zzz", false)
	})
	inBubble(t, "일부 거부", func(t *testing.T, f *fixture) {
		var text strings.Builder
		var offsets []int
		for i := range 150 {
			offsets = append(offsets, text.Len())
			fmt.Fprintf(&text, "{\"secret%d\":1}\n정상 %d\n", i, i)
		}
		f.append(f.path, text.String())
		f.during()
		if len(f.store.events) != 150 {
			t.Errorf("%d건 저장", len(f.store.events))
		}
		// API가 이유를 알려 주는 100건 뒤의 줄도 남겨야 한다.
		for _, offset := range offsets {
			f.wantLog(fmt.Sprintf(`"msg":"line rejected","offset":%d,"reason":"timestamp: is required`, offset), true)
		}
		f.wantLog("secret", false)
	})
	inBubble(t, "모두 거부", func(t *testing.T, f *fixture) {
		f.append(f.path, "{}\n")
		f.during(func() { f.append(f.path, "정상\n") })
		f.want("정상")
		f.wantLog(`"line rejected"`, true)
	})
	inBubble(t, "건수와 크기 한도", func(t *testing.T, f *fixture) {
		// \x01은 JSON에서 6배로 늘어난다. 저장은 거부되지만 요청 전체가 거부되면 안 된다.
		f.append(f.path, strings.Repeat("a\n", event.MaxBulkEvents+1)+strings.Repeat(strings.Repeat("\x01", event.MaxEventBytes)+"\n", 40)+"끝\n")
		f.during()
		if n := len(f.store.events); n != event.MaxBulkEvents+2 || f.store.events[n-1].Message != "끝" {
			t.Errorf("%d건 저장", n)
		}
		if n := strings.Count(f.logs.String(), `"line rejected"`); n != 40 {
			t.Errorf("%d건 거부", n)
		}
	})
}

func TestLongLineMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), maxBatchBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := openFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	b, err := readBatch(file, state{}, maxBatchBytes, false, slog.New(slog.DiscardHandler))
	runtime.ReadMemStats(&after)
	if err != nil || !b.skipping || b.end != maxBatchBytes {
		t.Errorf("end %d, skipping %v, %v", b.end, b.skipping, err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 2*maxLineBytes {
		t.Errorf("4MiB인 줄을 건너뛰는 데 %d바이트를 썼다", used)
	}
}

// 보낸 뒤 위치를 기록하기 전에 꺼져도 다시 켜면 같은 이벤트를 보내야 한다.
func TestRestart(t *testing.T) {
	id := `"id":"11111111-2222-4333-8444-555555555555",`
	lines := "텍스트\n텍스트\n" + jsonLine("id 없음", "") + jsonLine("id 없음", "") + jsonLine("id 있음", id)
	want := []string{"텍스트", "텍스트", "id 없음", "id 없음", "id 있음"}
	for name, change := range map[string]func(f *fixture){
		"그대로":     func(*fixture) {},
		"줄 추가":    func(f *fixture) { f.append(f.path, "새 줄\n") },
		"옵션 변경":   func(f *fixture) { f.text = textOptions{"other", "other", "other", 5} },
		"이름 바뀜":   func(f *fixture) { f.must(os.Rename(f.path, f.path+".1")); f.append(f.path, "새 줄\n") },
		"복사 뒤 잘림": func(f *fixture) { f.copyTruncate(); f.append(f.path, "새 줄\n") },
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, lines)
			var atCrash []byte
			f.intercept = func(w http.ResponseWriter, r *http.Request) error {
				f.api.ServeHTTP(httptest.NewRecorder(), r) // 저장은 되고 응답은 잃는다.
				atCrash, _ = os.ReadFile(f.statePath())
				return errors.New("connection reset")
			}
			stop := f.start()
			synctest.Wait()
			f.must(stop())
			f.want(want...)
			f.must(os.WriteFile(f.statePath(), atCrash, 0o600))

			f.intercept = nil
			sent, restarted := len(f.keys), time.Now()
			change(f)
			f.during()
			if f.keys[sent] != f.keys[0] || f.bodies[sent] != f.bodies[0] {
				t.Errorf("다른 요청을 보냈다\n%s\n%s", f.bodies[0], f.bodies[sent])
			}
			if f.requestedAt[sent].Sub(restarted) < 5*time.Second {
				t.Error("이전 요청이 아직 저장 중일 수 있는데 바로 다시 보냈다")
			}
			if name == "그대로" || name == "옵션 변경" {
				f.want(want...)
			} else {
				f.want(append(want, "새 줄")...)
			}
			f.wantLog("may be lost", false)

			// 확인된 위치에서 이어 읽는다.
			f.append(f.path, "마지막\n")
			sent = len(f.keys)
			f.during()
			if got := f.store.messages(); len(f.keys) != sent+1 || got[len(got)-1] != "마지막" {
				t.Errorf("요청 %d번, %q", len(f.keys)-sent, got)
			}
		})
	}
}

func TestUnavailableAPI(t *testing.T) {
	for name, status := range map[string]int{"연결 오류": 0, "408": 408, "429": 429, "500": 500, "502": 502, "503": 503} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			stored := false
			f.intercept = func(w http.ResponseWriter, r *http.Request) error {
				if !stored { // 저장하고도 실패로 응답할 수 있다.
					stored = true
					f.api.ServeHTTP(httptest.NewRecorder(), r)
				}
				if status == 0 {
					return errors.New("connection refused")
				}
				w.WriteHeader(status)
				return nil
			}
			f.during(func() { f.append(f.path, "둘\n") }, func() {
				if len(f.keys) < 20 || len(slices.Compact(slices.Clone(f.keys))) != 1 || len(slices.Compact(slices.Clone(f.bodies))) != 1 {
					t.Errorf("요청 %d번의 키나 본문이 다르다", len(f.keys))
				}
				f.intercept = nil
			})
			f.want("하나", "둘")
			f.wantLog("send failed, retrying", true)
		})
	}
}

// 토큰이 틀리면 버리거나 넘기지 않고, 끝나지도 않고, 알리면서 기다린다. 토큰을 고쳐 다시 시작하면 같은 요청부터 이어 간다.
func TestUnauthorized(t *testing.T) {
	for name, status := range map[string]int{"401": 401, "403": 403} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n둘\n")
			f.intercept = func(w http.ResponseWriter, _ *http.Request) error {
				w.WriteHeader(status)
				return nil
			}
			f.during(func() { f.append(f.path, "셋\n") }, func() {}, func() {}, func() {}, func() {}, func() {}, func() {}, func() {}, func() {}, func() {})
			if len(f.keys) < 100 || len(slices.Compact(slices.Clone(f.keys))) != 1 || len(slices.Compact(slices.Clone(f.bodies))) != 1 {
				t.Errorf("요청 %d번의 키나 본문이 다르다", len(f.keys))
			}
			f.wantLog("check the ingest token in MINISIEM_INGEST_TOKEN", true)
			f.wantLog("batch confirmed", false)
			if n := strings.Count(f.logs.String(), "retrying"); n > len(f.keys)/2 {
				t.Errorf("요청 %d번에 로그 %d번", len(f.keys), n)
			}
			key := f.keys[0]
			f.intercept, f.keys = nil, nil
			f.during()
			if f.want("하나", "둘", "셋"); f.keys[0] != key {
				t.Errorf("키 %s, want %s", f.keys[0], key)
			}
			data, err := os.ReadFile(f.statePath())
			if f.must(err); strings.Contains(string(data)+f.logs.String(), tokenValue) {
				t.Error("상태 파일이나 로그에 토큰이 남았다")
			}
		})
	}
}

func TestRefusingAPI(t *testing.T) {
	for name, reply := range map[string]struct {
		status int
		body   string
	}{
		"400": {400, `{"code":"malformed_request"}`}, "404": {404, ""}, "413": {413, `{"code":"body_too_large"}`},
		"422": {422, `{"code":"storage_rejected","details":{"stored":1}}`}, "다른 서버": {200, "<html>"}, "건수가 다름": {200, `{"accepted":1}`},
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n둘\n")
			f.intercept = func(w http.ResponseWriter, r *http.Request) error {
				w.WriteHeader(reply.status)
				io.WriteString(w, reply.body)
				return nil
			}
			stop := f.start()
			time.Sleep(time.Minute)
			if err := stop(); !errors.Is(err, errRefused) || len(f.keys) != 1 {
				t.Errorf("요청 %d번, %v", len(f.keys), err)
			}
			f.intercept = nil
			f.during()
			f.want("하나", "둘")
		})
	}
}

// skipBatch는 상태 파일의 offset을 end로 바꾼다.
func (f *fixture) skipBatch() {
	f.t.Helper()
	data, err := os.ReadFile(f.statePath())
	f.must(err)
	var s map[string]any
	f.must(json.Unmarshal(data, &s))
	if s["offset"] == s["end"] {
		f.t.Fatalf("보내는 중인 batch가 없다: %s", data)
	}
	s["offset"] = s["end"]
	data, err = json.Marshal(s)
	f.must(err)
	f.must(os.WriteFile(f.statePath(), data, 0o600))
}

// README에 적은 대로 상태 파일의 offset을 end로 바꾸면 저장할 수 없는 batch만 건너뛴다.
func TestSkipRefusedBatch(t *testing.T) {
	inBubble(t, "건너뛰기", func(t *testing.T, f *fixture) {
		f.append(f.path, "저장할 수 없음\n")
		f.intercept = func(w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return nil
		}
		stop := f.start()
		synctest.Wait()
		if err := stop(); !errors.Is(err, errRefused) {
			t.Fatal(err)
		}
		f.skipBatch()
		f.intercept = nil
		f.append(f.path, "다음\n")
		f.during()
		f.want("다음")
	})
}

// copyTruncate는 logrotate의 copytruncate와 같다.
func (f *fixture) copyTruncate() {
	f.t.Helper()
	data, err := os.ReadFile(f.path)
	f.must(err)
	if err := os.Rename(f.path+".1", f.path+".2"); !errors.Is(err, os.ErrNotExist) {
		f.must(err)
	}
	f.write(f.path+".1", string(data))
	f.write(f.path, "")
}

func TestReplacedFile(t *testing.T) {
	inBubble(t, "실행 중 이름 변경", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() {
			f.must(os.Rename(f.path, f.path+".1"))
			f.append(f.path, "")
		}, func() {
			f.append(f.path+".1", "이전 파일에 늦게 쓴 줄\n줄바꿈 없음") // 프로그램이 새 파일을 열기 전이다.
		}, func() {
			f.want("하나", "이전 파일에 늦게 쓴 줄")
			f.append(f.path, "하나\n")
		}, func() { f.append(f.path, "둘\n") })
		f.want("하나", "이전 파일에 늦게 쓴 줄", "줄바꿈 없음", "하나", "둘")
	})
	// 새 파일의 같은 위치에 같은 줄이 있어도 이전 파일의 줄과 다른 이벤트다.
	inBubble(t, "같은 JSON으로 시작하는 새 파일", func(t *testing.T, f *fixture) {
		f.append(f.path, jsonLine("시작", ""))
		f.during(func() { f.must(os.Rename(f.path, f.path+".1")); f.append(f.path, jsonLine("시작", "")) })
		f.want("시작", "시작")
	})
	inBubble(t, "실행 중 삭제", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() { f.must(os.Remove(f.path)) }, func() { f.append(f.path, "둘\n") })
		f.want("하나", "둘")
	})
	inBubble(t, "실행 중 복사 뒤 잘림", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() {
			f.append(f.path, "둘\n")
			f.copyTruncate()
			f.append(f.path, "셋\n")
		})
		f.want("하나", "둘", "셋")
		f.wantLog("may be lost", false)
	})
	inBubble(t, "잘린 뒤 더 커짐", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during(func() { f.write(f.path, "전보다 긴 내용\n둘\n") })
		f.want("하나", "전보다 긴 내용", "둘")
		f.wantLog("may be lost", true)
	})
	inBubble(t, "전송 중 잘림", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.intercept = func(w http.ResponseWriter, r *http.Request) error {
			f.intercept = nil
			f.write(f.path, "새 내용\n")
			f.api.ServeHTTP(w, r)
			return nil
		}
		f.during()
		f.want("하나", "새 내용")
	})
	inBubble(t, "꺼진 동안 이름 변경", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.append(f.path, "둘\n")
		f.must(os.Rename(f.path, filepath.Join(f.dir, "app-20000101.log")))
		f.append(filepath.Join(f.dir, "app-other.log"), "관계없는 파일\n")
		f.append(f.path, "셋\n")
		f.during()
		f.want("하나", "둘", "셋")
		f.wantLog("may be lost", false)
	})
	inBubble(t, "꺼진 동안 이전 파일이 사라짐", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.during()
		f.must(os.Remove(f.path))
		f.append(f.path, "하나 다음 내용\n")
		f.during()
		f.want("하나", "하나 다음 내용")
		f.wantLog(`may be lost","offset":7`, true)
	})
}

func TestFileProblems(t *testing.T) {
	inBubble(t, "파일이 아직 없음", func(t *testing.T, f *fixture) {
		f.fromEnd = true // 없던 파일은 처음부터 읽는다.
		f.during(func() { f.append(f.path, "하나\n") })
		f.want("하나")
		if n := strings.Count(f.logs.String(), "file problem"); n != 1 {
			t.Errorf("같은 문제를 %d번 알렸다", n)
		}
	})
	inBubble(t, "열 수 없음", func(t *testing.T, f *fixture) {
		f.must(os.Mkdir(f.path, 0o700))
		f.during(func() { f.must(os.Remove(f.path)); f.append(f.path, "하나\n") })
		f.want("하나")
		f.wantLog("file problem", true)
	})
	inBubble(t, "끝에서 시작", func(t *testing.T, f *fixture) {
		f.fromEnd = true
		f.append(f.path, "이전\n쓰는 중")
		f.during(func() { f.append(f.path, "인 줄\n하나\n") })
		f.append(f.path, "둘\n")
		f.during() // 상태가 있으면 옵션과 관계없이 이어 읽는다.
		f.want("하나", "둘")
	})
	inBubble(t, "상태를 저장할 수 없음", func(t *testing.T, f *fixture) {
		f.during(func() {
			f.must(os.Mkdir(f.statePath()+tmpSuffix, 0o700))
			f.append(f.path, "하나\n")
		}, func() {
			if len(f.keys) != 0 {
				t.Error("진행 상태를 남기지 못했는데 보냈다")
			}
			f.must(os.Remove(f.statePath() + tmpSuffix))
		})
		f.want("하나")
	})
}

func TestStopWaitsForResponse(t *testing.T) {
	inBubble(t, "응답 대기", func(t *testing.T, f *fixture) {
		f.append(f.path, "하나\n")
		f.intercept = func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(3 * time.Second)
			f.api.ServeHTTP(w, r)
			return r.Context().Err()
		}
		stop := f.start()
		synctest.Wait()
		f.must(stop())
		f.want("하나")
		if s, err := loadState(f.statePath(), f.path); err != nil || s.Offset != 7 || s.End != 7 {
			t.Errorf("%+v, %v", s, err)
		}
	})
}

func TestBadState(t *testing.T) {
	const good = `{"file":%q,"id":"x","offset":0,"end":7,"fingerprint":"f","read_at":"2000-01-01T00:00:00Z","text":{"source_type":"a"}}`
	for name, change := range map[string]func(s string) string{
		"빈 파일":     func(string) string { return "" },
		"잘림":       func(s string) string { return s[:len(s)-9] },
		"다른 내용":    func(string) string { return "첫 줄\n" },
		"빈 객체":     func(string) string { return "{}" },
		"뒤집힌 범위":   func(s string) string { return strings.Replace(s, `"offset":0`, `"offset":8`, 1) },
		"음수":       func(s string) string { return strings.Replace(s, `"offset":0`, `"offset":-1`, 1) },
		"id 없음":    func(s string) string { return strings.Replace(s, `"id":"x",`, "", 1) },
		"지문 없음":    func(s string) string { return strings.Replace(s, `"fingerprint":"f",`, "", 1) },
		"읽은 시각 없음": func(s string) string { return strings.Replace(s, `"read_at":"2000-01-01T00:00:00Z",`, "", 1) },
		"다른 로그":    func(s string) string { return strings.Replace(s, "app.log", "other.log", 1) },
		"모르는 형식":   func(s string) string { return strings.Replace(s, `"id"`, `"format":"x","id"`, 1) },
		"시간대 없음":   func(s string) string { return strings.Replace(s, `"id"`, `"format":"linux-auth","id"`, 1) },
	} {
		inBubble(t, name, func(t *testing.T, f *fixture) {
			f.append(f.path, "하나\n")
			valid := fmt.Sprintf(good, f.path)
			f.must(os.WriteFile(f.statePath(), []byte(valid), 0o600))
			if _, err := loadState(f.statePath(), f.path); err != nil {
				t.Fatalf("고치기 전 상태: %v", err)
			}
			f.must(os.WriteFile(f.statePath(), []byte(change(valid)), 0o600))
			stop := f.start()
			time.Sleep(time.Minute)
			if err := stop(); err == nil || len(f.keys) != 0 {
				t.Errorf("요청 %d번, %v", len(f.keys), err)
			}
			if data, _ := os.ReadFile(f.statePath()); string(data) != change(valid) {
				t.Error("손상된 상태 파일을 덮어썼다")
			}
		})
	}
	inBubble(t, "두 프로세스", func(t *testing.T, f *fixture) {
		stop := f.start()
		synctest.Wait()
		if err := f.start()(); err == nil {
			t.Error("같은 상태 파일을 두 곳에서 쓴다")
		}
		f.must(stop())
		f.during() // 끝나면 잠금이 풀린다.
	})
}

func TestParseFlags(t *testing.T) {
	c, fromEnd, err := parseFlags([]string{"-file", "app.log", "-state", "s.json"}, io.Discard)
	if err != nil || fromEnd || !filepath.IsAbs(c.path) || c.url != "http://127.0.0.1:8080/api/v1/events/bulk" ||
		c.text != (textOptions{"application", "app.log", "", 1}) || c.format != "text" {
		t.Errorf("기본값 %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{}, {"-file=a"}, {"-state=s"}, {"-file=a", "-state=a"}, {"-file=a.tmp", "-state=a"}, {"-file=a.lock", "-state=a"},
		{"-file=a", "-state=s", "-url=127.0.0.1:8080"}, {"-file=a", "-state=s", "-url=http://user:secret@127.0.0.1"}, {"-file=a", "-state=s", "-severity=0"}, {"-file=a", "-state=s", "-severity=6"},
		{"-file=a", "-state=s", "-source-type="}, {"-file=a", "-state=s", "-host=" + strings.Repeat("x", 1025)}, {"-file=a", "-state=s", "extra"},
		{"-file=a", "-state=s", "-format=json"}, {"-file=a", "-state=s", "-format="},
	} {
		if _, _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("%q: 오류가 없다", args)
		}
	}
}
