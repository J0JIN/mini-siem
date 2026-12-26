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
	"minisiem/internal/clickhousetest"
	"minisiem/internal/detection"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/postgrestest"
	chschema "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

var ecsOptions = textOptions{"application", "test", "text-host", 4}

// ecsJSON은 @timestamp와 message가 있는 줄을 만든다. fields는 쉼표로 이은 나머지 필드다.
func ecsJSON(at time.Time, fields string) string {
	return fmt.Sprintf(`{"@timestamp":%q,"message":"m",%s}`, at.UTC().Format(time.RFC3339Nano), fields)
}

func TestECSLine(t *testing.T) {
	now := time.Date(2026, 12, 26, 4, 0, 10, 0, time.UTC)
	long := strings.Repeat("가", 400) // 1,200바이트
	manyTags := strings.TrimSuffix(strings.Repeat(`"t",`, maxTags+1), ",")
	for _, tt := range []struct{ name, fields, want string }{
		// want는 정규화 필드와 attributes다. 시각, source, message, 기본값(application, 심각도 1)은 뺀다.
		{"중첩", `"host":{"name":"h"},"source":{"ip":"192.0.2.1","port":50000},"destination":{"ip":"2001:db8::1"},"user":{"name":"alice","id":"7"},"process":{"name":"sshd"},"event":{"code":"4625"},"tags":["a","b"]`,
			`{"host":"h","src_ip":"192.0.2.1","dst_ip":"2001:db8::1","username":"alice","process_name":"sshd","event_code":"4625","tags":["a","b"],"attributes":{"source.port":50000,"user.id":"7"}}`},
		{"점 이름", `"host.name":"h","source.ip":"192.0.2.1","source.port":50000,"event.code":4625,"tags":"a"`,
			`{"host":"h","src_ip":"192.0.2.1","event_code":"4625","tags":["a"],"attributes":{"source.port":50000}}`},
		{"섞임", `"source.ip":"192.0.2.1","source":{"port":1,"geo.name":"x"},"user":{"name":"a"},"user.name":"a"`,
			`{"src_ip":"192.0.2.1","username":"a","attributes":{"source.port":1,"source.geo.name":"x"}}`},
		{"부딪침", `"user":{"name":"a"},"user.name":"b","source.ip":["192.0.2.1"],"source":{"ip":"192.0.2.2"},"x":1,"x":[2,3],"x":1`,
			`{"attributes":{"user.name":["a","b"],"source.ip":["192.0.2.1","192.0.2.2"],"x":[1,2,3,1]}}`},
		{"값이면서 객체", `"a":1,"a.b":2,"user":"alice"`, `{"attributes":{"a":1,"a.b":2,"user":"alice"}}`},
		{"배열", `"host":{"name":["h"],"ip":["192.0.2.1","192.0.2.2"]},"user":[{"name":"a"},{"name":"b"}],"process.name":["a","b"]`,
			`{"host":"h","attributes":{"host.ip":["192.0.2.1","192.0.2.2"],"user":[{"name":"a"},{"name":"b"}],"process.name":["a","b"]}}`},
		{"빈 값", `"user.name":"","host":{"name":" ","os":{}},"source":null,"process.name":null,"tags":[],"event.code":""`,
			`{"attributes":{"user.name":"","host.name":" ","event.code":""}}`},
		{"배열 안의 null", `"user.name":[null,"a"],"source.ip":["192.0.2.1",null],"tags":["a",null,"b"],"host.name":[null],"host.hostname":"h","x":[null,1],"y":[null,null],"process.name":["p",null,true]`,
			`{"host":"h","src_ip":"192.0.2.1","username":"a","tags":["a","b"],"attributes":{"host.hostname":"h","x":[null,1],"process.name":["p",null,true]}}`},
		{"null뿐인 태그", `"tags":[null]`, `{}`},
		{"형식이 다른 값", `"source.ip":"web-1","destination.ip":1,"user.name":true,"process":{"name":{"x":1}},"tags":["a",""],"event.category":7`,
			`{"category":"7","attributes":{"source.ip":"web-1","destination.ip":1,"user.name":true,"process.name.x":1,"tags":["a",""],"event.category":7}}`},
		{"너무 많은 태그", `"tags":[` + manyTags + `]`, `{"attributes":{"tags":[` + manyTags + `]}}`},
		{"긴 값", `"user.name":"` + long + `"`, `{"username":"` + strings.Repeat("가", 341) + `","attributes":{"user.name":"` + long + `"}}`},
		{"IP의 zone", `"source.ip":"fe80::1%eth0"`, `{"src_ip":"fe80::1","attributes":{"source.ip":"fe80::1%eth0"}}`},
		{"큰 수", `"a":9007199254740993,"b":18446744073709551615,"c":18446744073709551616,"d":[1e999,-1],"e":1.50`,
			`{"attributes":{"a":9007199254740993,"b":18446744073709551615,"c":"18446744073709551616","d":["1e999",-1],"e":1.50}}`},
		{"host.hostname", `"host":{"hostname":"web-1"}`, `{"host":"web-1","attributes":{"host.hostname":"web-1"}}`},
		{"배열 안의 겹치는 이름", `"a":[{"b.c":1,"b":{"c":2}}]`, `{"attributes":{"a":[{"b.c":[1,2]}]}}`},
		{"우리 필드 이름", `"id":"x","severity":5,"category":"malware","action":"blocked","timestamp":"t","original":1`,
			`{"attributes":{"id":"x","severity":5,"category":"malware","action":"blocked","timestamp":"t","original":1}}`},
		{"추측하지 않는 값", `"event":{"severity":5,"action":"failure","module":"system","dataset":"system.auth","id":"9"},"log.level":"critical","agent.type":"filebeat"`,
			`{"attributes":{"event.severity":5,"event.action":"failure","event.module":"system","event.dataset":"system.auth","event.id":"9","log.level":"critical","agent.type":"filebeat"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			line := ecsJSON(now, tt.fields)
			out, lost, ok := ecsLine(ecsOptions, []byte(line))
			if !ok || lost != "" {
				t.Fatalf("%v, %q", ok, lost)
			}
			ev, err := event.Parse(out, now)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var got, want map[string]json.RawMessage
			if err := errors.Join(json.Unmarshal(out, &got), json.Unmarshal([]byte(tt.want), &want)); err != nil {
				t.Fatal(err)
			}
			if string(got["original"]) != line {
				t.Errorf("원문: %s", got["original"])
			}
			for name, value := range map[string]string{"timestamp": `"2026-12-26T04:00:10Z"`, "source_type": `"application"`, "source": `"test"`, "severity": "1", "message": `"m"`} {
				if string(got[name]) != value {
					t.Errorf("%s = %s, want %s", name, got[name], value)
				}
				delete(got, name)
			}
			delete(got, "original")
			a, _ := json.Marshal(sorted(t, got))
			b, _ := json.Marshal(sorted(t, want))
			if !bytes.Equal(a, b) {
				t.Errorf("\n got %s\nwant %s", a, b)
			}
			if !ev.Timestamp.Equal(now) {
				t.Error(ev.Timestamp)
			}
		})
	}
}

// sorted는 수의 표기를 유지하면서 키의 순서만 맞춘다.
func sorted(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// 기본 규칙이 쓰는 값은 ECS에 정해진 뜻이 있을 때만 채운다.
func TestECSCategorization(t *testing.T) {
	for _, tt := range []struct{ event, want string }{
		// source_type, category, action, severity
		{`"category":["authentication"],"type":["start"],"outcome":"failure","kind":"event"`, "auth authentication failure 3"},
		{`"category":["session","authentication"],"type":["info"],"outcome":"success"`, "auth authentication success 1"},
		{`"category":"authentication","outcome":["failure"]`, "auth authentication failure 3"},
		{`"category":"authentication","outcome":"unknown"`, "auth authentication  1"},
		{`"category":"authentication","outcome":["success","failure"]`, "auth authentication  1"},
		{`"category":"authentication","outcome":"Failure","action":"failure","severity":5`, "auth authentication  1"},
		{`"category":"authentication","type":"end","outcome":"success"`, "auth authentication  1"},
		{`"category":"authentication","type":["user","change"],"outcome":"failure"`, "auth authentication  1"},
		{`"category":"authentication","type":"creation","outcome":"failure"`, "auth authentication  1"},
		{`"category":"authentication","type":"deletion","outcome":"failure"`, "auth authentication  1"},
		{`"category":"authentication","type":"denied"`, "auth authentication  1"},
		{`"category":"authentication","type":["start","denied"],"outcome":"success"`, "auth authentication  1"},
		{`"category":"authentication","type":["start","denied"],"outcome":"failure"`, "auth authentication failure 3"},
		{`"category":"authentication","type":["start","allowed"],"outcome":"success"`, "auth authentication success 1"},
		{`"category":["authentication",null],"outcome":["failure",null],"kind":[null,"event"]`, "auth authentication failure 3"},
		{`"category":"authentication","type":["end",null],"outcome":"success"`, "auth authentication  1"},
		{`"category":"authentication","type":["change",null],"outcome":"failure"`, "auth authentication  1"},
		{`"category":"malware","type":["denied",null],"outcome":["failure",null]`, "application malware  1"},
		{`"category":"authentication","outcome":"failure","kind":"alert"`, "auth authentication  1"},
		{`"category":"authentication","outcome":"failure","kind":"signal"`, "auth authentication  1"},
		{`"category":"authentication","outcome":"failure","kind":["event","metric"]`, "auth authentication  1"},
		{`"category":["host","malware"],"type":["denied"],"kind":"alert"`, "application malware blocked 1"},
		{`"category":"malware","type":["info"],"action":"blocked","kind":"alert"`, "application malware  1"},
		{`"category":"malware","type":["denied"],"outcome":"failure"`, "application malware  1"},
		{`"category":"malware","type":["denied"],"kind":"signal"`, "application malware  1"},
		{`"category":["network"],"type":["connection","denied"],"outcome":"success","action":"dropped"`, "application network blocked 1"},
		{`"category":["network"],"type":["allowed"]`, "application network allowed 1"},
		{`"category":["network"],"type":["allowed","denied"]`, "application network  1"},
		{`"category":["intrusion_detection","network"],"type":["denied"]`, "application  blocked 1"},
		{`"category":["iam"],"type":["user","creation"],"outcome":"failure"`, "application iam  1"},
		{`"category":"Authentication","outcome":"failure"`, "application Authentication  1"},
		{`"outcome":"failure"`, "application   1"},
	} {
		now := time.Now()
		out, _, ok := ecsLine(ecsOptions, []byte(ecsJSON(now, `"event":{`+tt.event+`}`)))
		ev, err := event.Parse(out, now)
		if got := fmt.Sprintf("%s %s %s %d", ev.SourceType, ev.Category, ev.Action, ev.Severity); !ok || err != nil || got != tt.want {
			t.Errorf("%s: %q, %v, want %q", tt.event, got, err, tt.want)
		}
		// 바꾼 값의 원래 값은 모두 남는다.
		var fields, attributes map[string]any
		if err := errors.Join(json.Unmarshal([]byte("{"+tt.event+"}"), &fields), json.Unmarshal(ev.Attributes, &attributes)); err != nil || len(fields) != len(attributes) {
			t.Errorf("%s: attributes %s, %v", tt.event, ev.Attributes, err)
		}
	}
}

// null뿐인 배열은 null처럼 값이 없는 것이다. 있는 것으로 보면 kind나 outcome이 다른 값이라고 판단한다.
func TestECSNullArray(t *testing.T) {
	now := time.Now()
	for fields, want := range map[string]string{
		`"category":"authentication","outcome":"failure","kind":[null]`:      "authentication failure",
		`"category":"authentication","outcome":"failure","type":[null,null]`: "authentication failure",
		`"category":"malware","type":"denied","outcome":[null]`:              "malware blocked",
		`"category":[null],"outcome":"failure"`:                              " ",
	} {
		out, _, ok := ecsLine(ecsOptions, []byte(ecsJSON(now, `"event":{`+fields+`}`)))
		ev, err := event.Parse(out, now)
		if got := ev.Category + " " + ev.Action; !ok || err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", fields, got, err, want)
		}
	}
}

// 시각을 알 수 없는 줄은 다른 형식처럼 일반 텍스트로 보낸다.
func TestECSUnreadable(t *testing.T) {
	for _, line := range []string{
		"", "text", "[1]", `["@timestamp","2026-12-26T04:00:00Z"]`, `"x"`, `{"@timestamp":"2026-12-26T04:00:00Z"`, `{"@timestamp":"2026-12-26T04:00:00Z"} {}`, `{"message":"m"}`,
		`{"@timestamp":null}`, `{"@timestamp":"2026-12-26T04:00:00"}`, `{"@timestamp":"2026-12-26 04:00:00Z"}`, `{"@timestamp":"2026-02-30T04:00:00Z"}`,
		`{"@timestamp":1798257600000}`, `{"@timestamp":["2026-12-26T04:00:00Z","2026-12-26T04:00:01Z"]}`, `{"timestamp":"2026-12-26T04:00:00Z"}`,
		// 이름을 펼치면 원문보다 훨씬 커진다.
		`{"@timestamp":"2026-12-26T04:00:00Z","` + strings.Repeat("k", 100_000) + `":{"a":1,"b":1,"c":1` + strings.Repeat(`,"d":1`, 100) + `}}`,
	} {
		if out, _, ok := ecsLine(ecsOptions, []byte(line)); ok {
			t.Errorf("%.80s: %.200s", line, out)
		}
	}
	out, _, ok := ecsLine(ecsOptions, []byte(`{"@timestamp":"2026-12-26T13:00:00.123456789+09:00"}`))
	ev, err := event.Parse(out, time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC))
	if !ok || err != nil || !ev.Timestamp.Equal(time.Date(2026, 12, 26, 4, 0, 0, 123e6, time.UTC)) || ev.Message != `{"@timestamp":"2026-12-26T13:00:00.123456789+09:00"}` {
		t.Errorf("%+v, %v", ev, err)
	}
}

// 다 담을 수 없는 이벤트도 로그인 실패로 남고, 무엇을 뺐는지 알 수 있어야 한다.
func TestECSLimits(t *testing.T) {
	const login = `"event":{"category":"authentication","outcome":"failure"},"source.ip":"192.0.2.1","tags":["a"]`
	nested := func(n int) string { return strings.Repeat("[", n) + "1" + strings.Repeat("]", n) }
	now := time.Now()
	for _, tt := range []struct{ name, fields, lost string }{
		{"작은 것", `"x":1`, ""},
		{"올바르지 않은 UTF-8", "\"x\":\"\xff\"", ""},
		{"아주 긴 수", `"x":0.` + strings.Repeat("9", 1100), ""},
		{"HTML 문자", `"x":"` + strings.Repeat("<", 100<<10) + `"`, ""},
		{"원문을 함께 담을 수 없음", `"x":"` + strings.Repeat("x", 150<<10) + `"`, "original"},
		{"원문을 담기에는 깊음", strings.Repeat(`"x":{`, 40) + `"y":1` + strings.Repeat("}", 40), "original"},
		{"저장할 수 없는 attributes", `"x":[[-1,1],[18446744073709551615]]`, "attributes"},
		{"너무 깊음", `"x":` + nested(5000), "original, attributes, tags, end of message"},
		{"JSON으로 바꾸면 커지는 message", `"message":"` + strings.Repeat(" ", maxLongMessage) + strings.Repeat("a\u2028", 55<<10) + `"`, "original, attributes, tags, end of message"},
	} {
		line := ecsJSON(now, login+","+tt.fields)
		if strings.HasPrefix(tt.fields, `"message"`) {
			line = strings.Replace(line, `"message":"m",`, "", 1)
		}
		out, lost, ok := ecsLine(ecsOptions, []byte(line))
		if !ok || lost != tt.lost {
			t.Errorf("%s: %v, %q", tt.name, ok, lost)
			continue
		}
		ev, err := event.Parse(out, now)
		if err != nil || ev.Action != "failure" || ev.SrcIP.String() != "192.0.2.1" {
			t.Errorf("%s: %v, %.300s", tt.name, err, out)
		}
	}
}

func TestECSCollector(t *testing.T) {
	inBubble(t, "줄", func(t *testing.T, f *fixture) {
		f.format = formatECS
		now := time.Now() // 가짜 시계의 2000-01-01T00:00:00Z
		login := `"event":{"category":["authentication"],"outcome":"failure"},"source":{"ip":"192.0.2.1"}`
		lines := []string{
			ecsJSON(now, login),
			strings.TrimSpace(jsonLine("json", "")), // 수집 API의 형식이어도 그대로 보내지 않는다.
			ecsJSON(now.Add(-31*24*time.Hour), login),
			ecsJSON(now.Add(25*time.Hour), login),
			`{"@timestamp":"2000-01-01T00:00:00`,
			ecsJSON(now, "\"bad\":\"\xff\""),
			ecsJSON(now, `"x":[[-1,1],[18446744073709551615]]`),
			`{"x":"` + strings.Repeat("x", event.MaxEventBytes) + `"}`,
			ecsJSON(now, login),
		}
		f.append(f.path, "\ufeff"+strings.Join(lines, "\r\n")+"\r\n")
		f.during()
		f.want("m", lines[1], lines[4], "m", "m", "m")
		for _, i := range []int{0, 5} {
			if ev := f.store.events[i]; ev.SourceType != "auth" || ev.Action != "failure" || ev.SrcIP.String() != "192.0.2.1" {
				t.Errorf("%+v", ev)
			}
		}
		if ev := f.store.events[1]; ev.SourceType != "application" || !ev.Timestamp.Equal(f.requestedAt[0]) {
			t.Errorf("%+v", ev)
		}
		offset := func(i int) int { return len("\ufeff") + len(strings.Join(lines[:i], "\r\n")) + 2 }
		f.wantLog(fmt.Sprintf(`"msg":"line rejected","offset":%d,"reason":"timestamp: is older than`, offset(2)), true)
		f.wantLog(fmt.Sprintf(`"msg":"line rejected","offset":%d,"reason":"timestamp: is more than`, offset(3)), true)
		f.wantLog(fmt.Sprintf(`"msg":"event cannot be stored as is, parts dropped","offset":%d,"dropped":"attributes"`, offset(6)), true)
		f.wantLog(fmt.Sprintf(`"msg":"line too long, skipped","offset":%d`, offset(7)), true)
		f.wantLog(`"msg":"invalid UTF-8 replaced"`, true)
		f.wantLog("192.0.2.1", false)
	})
	inBubble(t, "재전송", func(t *testing.T, f *fixture) {
		f.format = formatECS
		f.append(f.path, ecsJSON(time.Now(), `"z":1,"a":{"c":1,"b":2},"tags":["x"]`)+"\nnot json\n")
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

		time.Sleep(time.Hour)
		f.format, f.text, f.intercept = formatText, textOptions{"other", "other", "other", 5}, nil
		sent := len(f.keys)
		f.during()
		if len(f.keys) != sent+1 || f.keys[sent] != f.keys[0] || f.bodies[sent] != f.bodies[0] || len(f.store.events) != 2 {
			t.Errorf("다른 요청을 보냈거나 중복 저장했다(%d건)\n%s\n%s", len(f.store.events), f.bodies[0], f.bodies[len(f.bodies)-1])
		}
	})
}

// 실제 프로세스, API, 두 DB를 거쳐 검색되고 기본 규칙이 맞게 판정해야 한다.
func TestECSDatabase(t *testing.T) {
	conn, pool := clickhousetest.Open(t), postgrestest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := chschema.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pgschema.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, store, store, testToken{})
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

	at := time.Now().Add(-time.Minute)
	login := func(ip, event string) string {
		return ecsJSON(at, fmt.Sprintf(`"event":{"kind":"event","category":["authentication"],"type":["start"],%s},"source":{"ip":%q,"port":50000},"user":{"name":"alice"},"host":{"name":"web-1"}`, event, ip))
	}
	failure := `"outcome":"failure","severity":5`
	lines := slices.Concat(
		slices.Repeat([]string{login("192.0.2.1", failure)}, 5),
		slices.Repeat([]string{login("192.0.2.2", failure)}, 4),
		// 아래는 실패로 세지 않는다.
		[]string{
			login("192.0.2.2", `"outcome":"success"`), login("192.0.2.2", `"outcome":"unknown"`), login("192.0.2.2", `"action":"failure"`),
			strings.Replace(login("192.0.2.2", failure), `"kind":"event"`, `"kind":"signal"`, 1),
		},
		slices.Repeat([]string{ecsJSON(at, `"event":{"kind":"alert","category":["malware"],"type":["denied"]},"host.name":"pc-1"`)}, 3),
		slices.Repeat([]string{ecsJSON(at, `"event":{"kind":"alert","category":["malware"],"type":["info"]},"host.name":"pc-2"`)}, 3),
		[]string{
			// 저장소가 받는지 확인하는 특이한 이름과 값
			ecsJSON(at, `"":1,".":2,"a.":3,".a":4,"b..c":5,"":{"":6},"n":1,"n.m":2,"o":[{"p.q":1,"p":{"q":"x"}},null,[2]],"big":9007199254740993,"huge":1e999,"\u0000":"\u0000","s":"\ud800"`),
			ecsJSON(at, `"deep":`+strings.Repeat("[", 28)+"1"+strings.Repeat("]", 28)),
			"not json",
		},
	)
	dir := t.TempDir()
	path, stateFile := filepath.Join(dir, "events.ndjson"), filepath.Join(dir, "state.json")
	text := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	start := func() *exec.Cmd {
		child := exec.Command(os.Args[0], "-file", path, "-state", stateFile, "-url", server.URL, "-format", "ecs")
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
	for { // 다시 보낸 batch까지 확인된 상태가 될 때까지 기다린다.
		if s, err := loadState(stateFile, path); err == nil && s.Offset == int64(len(text)) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("collector가 끝까지 보내지 못했다")
		case <-time.After(100 * time.Millisecond):
		}
	}

	count := func(query string) (total int, items []event.Event) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"query": query, "from": at.Add(-time.Hour).UTC(), "to": time.Now().Add(time.Hour).UTC()})
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/events/search", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "minisiem_session", Value: "any"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var res struct {
			Total int
			Items []event.Event
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		return res.Total, res.Items
	}
	for query, want := range map[string]int{
		"":                                       len(lines),
		"category=authentication action=failure": 9,
		"severity=5":                             0,
		"attributes.event.severity=5":            10,
		"src_ip=192.0.2.1 username=alice host=web-1 attributes.source.port=50000": 5,
		"category=malware action=blocked":                                         3,
		`attributes.event.type="['denied']"`:                                      3,
		"attributes.big=9007199254740993 attributes.huge=1e999":                   1,
	} {
		if got, _ := count(query); got != want {
			t.Errorf("%q: %d건, want %d", query, got, want)
		}
	}

	var raw string
	if err := conn.QueryRow(ctx, "SELECT raw FROM events WHERE host = 'pc-1' LIMIT 1").Scan(&raw); err != nil || !strings.HasSuffix(raw, `"original":`+lines[13]+"}") {
		t.Errorf("원문이 남지 않았다: %s, %v", raw, err)
	}

	rules, err := metastore.New(pool).ListRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	detected := []string{}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		res, err := detection.Evaluate(ctx, store, rule, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range res.Detections {
			detected = append(detected, fmt.Sprintf("%s %d", d.Title, d.EventCount))
		}
	}
	slices.Sort(detected)
	if want := []string{`같은 호스트의 반복 악성코드 차단: host="pc-1" 3`, "반복 로그인 실패: src_ip=192.0.2.1 5"}; !slices.Equal(detected, want) {
		t.Errorf("%q, want %q", detected, want)
	}
	_ = child.Process.Kill()
	_ = child.Wait() // 로그를 쓰는 프로세스가 끝난 뒤에 읽는다.
	if strings.Contains(logs.String(), "rejected\",\"offset") || strings.Contains(logs.String(), "dropped") {
		t.Errorf("로그: %s", logs.String())
	}
}

// 어떤 줄도 멈추게 하지 못하고, 바꾼 이벤트는 시각이 아닌 이유로 API에서 거부되지 않아야 한다.
func FuzzECSLine(f *testing.F) {
	now := time.Date(2026, 12, 26, 4, 0, 10, 0, time.UTC)
	for _, fields := range []string{
		`"event":{"category":["authentication"],"outcome":"failure"},"source.ip":"fe80::1%1","tags":["a"]`,
		`"a":[{"b.c":1,"b":{"c":[-1,[18446744073709551615]]}}],"a":1e999,"":null,"host":{"hostname":"\ud800"}`,
		"\"user\":{\"name\":\"\xff\"},\"user.name\":[true,null]", `"tags":["` + strings.Repeat("\u2028", 300) + `"]`,
	} {
		f.Add(ecsJSON(now, fields))
	}
	f.Fuzz(func(t *testing.T, line string) {
		out, lost, ok := ecsLine(ecsOptions, []byte(line))
		if !ok {
			return
		}
		if again, l, _ := ecsLine(ecsOptions, []byte(line)); l != lost || !bytes.Equal(out, again) {
			t.Errorf("같은 줄의 결과가 다르다\n%s\n%s", out, again)
		}
		_, err := event.Parse(out, now)
		var invalid event.ValidationError
		if errors.As(err, &invalid) && slices.ContainsFunc(invalid, func(e event.FieldError) bool { return e.Field != "timestamp" }) || err != nil && invalid == nil {
			t.Errorf("%v\n%s", err, out)
		}
		if bytes.Count(out, []byte("\n")) != 1 {
			t.Errorf("한 줄이 아니다: %s", out)
		}
	})
}
