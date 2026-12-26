package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/bulk"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/eventstore"
	migrations "minisiem/migrations/clickhouse"
)

const childEnv = "MINISIEM_TEST_COLLECTOR"

// TestMain은 이 테스트 파일을 collector 프로그램으로도 쓴다. 따로 빌드하지 않고 실제 프로세스를 강제로 끝낼 수 있다.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		main()
		return
	}
	os.Setenv(bulk.TokenEnv, tokenValue) // 자식 프로세스도 이어받는다.
	os.Exit(m.Run())
}

// 실제 프로세스, API, ClickHouse에서 강제 종료, API 중단, 파일 교체가 있어도 빠짐과 중복이 없어야 한다.
func TestCollectorDatabase(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	handler := api.New(slog.New(slog.DiscardHandler), nil, nil, eventstore.New(conn), nil, testToken{})

	var mu sync.Mutex
	var fault func(w http.ResponseWriter, r *http.Request) // 다음 요청 하나를 대신 처리한다.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		f := fault
		fault = nil
		mu.Unlock()
		if f == nil {
			f = handler.ServeHTTP
		}
		f(w, r)
	}))
	defer server.Close()
	setFault := func(f func(http.ResponseWriter, *http.Request)) {
		mu.Lock()
		defer mu.Unlock()
		fault = f
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	var logs bytes.Buffer
	start := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-file", path, "-state", filepath.Join(dir, "state.json"), "-url", server.URL)
		cmd.Env = append(os.Environ(), childEnv+"=1")
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd
	}

	var want []string
	// add는 텍스트, id 없는 JSON, id 있는 JSON을 섞어 n줄 쓴다.
	add := func(path string, n int) {
		t.Helper()
		var out strings.Builder
		for range n {
			message := fmt.Sprintf("line-%06d", len(want))
			switch at := time.Now().UTC().Format(time.RFC3339Nano); len(want) % 3 {
			case 0:
				fmt.Fprintln(&out, message)
			case 1:
				fmt.Fprintf(&out, `{"timestamp":%q,"source_type":"auth","source":"test","severity":1,"message":%q}`+"\n", at, message)
			case 2:
				fmt.Fprintf(&out, `{"id":"00000000-0000-4000-8000-%012d","timestamp":%q,"source_type":"auth","source":"test","severity":1,"message":%q}`+"\n", len(want), at, message)
			}
			want = append(want, message)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = f.WriteString(out.String())
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// check는 모든 줄이 저장될 때까지 기다린 뒤 한 번씩만 있는지 확인한다.
	check := func(step string) {
		t.Helper()
		for {
			var got []string
			rows, err := conn.Query(ctx, "SELECT message FROM events ORDER BY message")
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			for rows.Next() {
				var message string
				if err := rows.Scan(&message); err != nil {
					t.Fatal(err)
				}
				got = append(got, message)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			if slices.Equal(got, want) {
				return
			}
			if unique := len(slices.Compact(slices.Clone(got))); unique < len(got) {
				t.Fatalf("%s: 중복 %d건", step, len(got)-unique)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s: %d건 중 %d건 저장", step, len(want), len(got))
			case <-time.After(200 * time.Millisecond):
			}
		}
	}

	// 저장한 직후, collector가 응답을 받기 전에 강제로 끝낸다.
	add(path, 12_000)
	var child *exec.Cmd
	ready := make(chan struct{})
	setFault(func(_ http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(httptest.NewRecorder(), r)
		<-ready
		_ = child.Process.Kill()
	})
	child = start()
	close(ready)
	_ = child.Wait()
	add(path, 10)
	child = start()
	check("강제 종료")

	// 저장은 됐지만 503으로 응답한다.
	setFault(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(httptest.NewRecorder(), r)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	add(path, 10)
	check("503")

	// 실행 중 이름을 바꾼다.
	add(path, 10)
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	add(path+".1", 10)
	add(path, 10)
	check("이름 변경")

	// 실행 중 복사하고 자른다.
	data, err := os.ReadFile(path)
	if err == nil {
		err = errors.Join(os.WriteFile(path+".2", data, 0o600), os.Truncate(path, 0))
	}
	if err != nil {
		t.Fatal(err)
	}
	add(path, 10)
	check("복사 뒤 잘림")

	// 꺼져 있는 동안 이름을 바꾼다.
	if runtime.GOOS == "windows" { // 다른 프로세스에 Ctrl+C를 보낼 수 없다.
		_ = child.Process.Kill()
		_ = child.Wait()
	} else {
		if err := errors.Join(child.Process.Signal(os.Interrupt), child.Wait()); err != nil {
			t.Fatalf("Ctrl+C: %v\n%s", err, logs.String())
		}
	}
	add(path, 10)
	if err := os.Rename(path, path+".3"); err != nil {
		t.Fatal(err)
	}
	add(path, 10)
	child = start()
	check("꺼진 동안 이름 변경")
	_ = child.Process.Kill()
	_ = child.Wait()
	if strings.Contains(logs.String(), "may be lost") {
		t.Errorf("빠진 줄이 없는데 경고했다: %s", logs.String())
	}

	// 꺼져 있는 동안 두 번 바뀌면 가운데 파일은 읽지 않고 알린다. 실제 파일 시스템의 수정 시각을 쓴다.
	add(path, 10)
	if err := os.Rename(path, path+".4"); err != nil {
		t.Fatal(err)
	}
	older, err := os.Stat(path + ".4")
	if err != nil {
		t.Fatal(err)
	}
	for { // 수정 시각의 눈금이 거친 파일 시스템에서는 같은 시각이 될 수 있다.
		if err := os.WriteFile(path, []byte("line-missed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.ModTime().After(older.ModTime()) {
			break
		}
	}
	if err := os.Rename(path, path+".5"); err != nil {
		t.Fatal(err)
	}
	add(path, 10)
	child = start()
	check("꺼진 동안 두 번 변경")
	_ = child.Process.Kill()
	_ = child.Wait()
	if n := strings.Count(logs.String(), "may be lost"); n != 1 || !strings.Contains(logs.String(), `app.log.5"`) {
		t.Errorf("가운데 파일 경고 %d번: %s", n, logs.String())
	}

	var total uint64
	if err := conn.QueryRow(ctx, "SELECT sum(events) FROM events_per_minute").Scan(&total); err != nil || total != uint64(len(want)) {
		t.Errorf("분 집계 %d건, %v, want %d", total, err, len(want))
	}
	if strings.Contains(logs.String(), "line-0") {
		t.Errorf("로그: %s", logs.String())
	}
	t.Logf("%d줄 저장, 중복과 빠짐 없음\n%s", len(want), logs.String())
}
