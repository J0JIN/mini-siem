package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"minisiem/internal/api"
	"minisiem/internal/auth"
	"minisiem/internal/bulk"
	"minisiem/internal/clickhousetest"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/postgrestest"
	chschema "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

// 실제 프로세스와 두 DB에서 토큰이 틀리고, 도중에 꺼지고, 고친 뒤 이어 보내도 빠짐과 중복이 없어야 한다.
func TestTokenDatabase(t *testing.T) {
	conn, pool := clickhousetest.Open(t), postgrestest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, err := chschema.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pgschema.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := metastore.New(pool)
	newToken := func(name string) string {
		t.Helper()
		token := auth.NewSecret()
		if err := accounts.CreateIngestToken(ctx, metastore.AdminCommand, name, auth.Digest(token)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	var apiLogs bytes.Buffer
	handler := api.New(slog.New(slog.NewJSONHandler(&apiLogs, nil)), conn, pool, eventstore.New(conn), nil, accounts)
	var mu sync.Mutex
	statuses := map[int]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		mu.Lock() // apiLogs도 지킨다.
		defer mu.Unlock()
		handler.ServeHTTP(rec, r)
		statuses[rec.Code]++
		for name, values := range rec.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	defer server.Close()
	// waitFor는 그 상태로 답한 요청이 n번이 될 때까지 기다린다.
	waitFor := func(status, n int) {
		t.Helper()
		for {
			mu.Lock()
			got := statuses[status]
			mu.Unlock()
			if got >= n {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("HTTP %d를 %d번밖에 받지 못했다", status, got)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	dir := t.TempDir()
	path, stateFile := filepath.Join(dir, "app.log"), filepath.Join(dir, "state.json")
	total := 0
	// 거부할 때 읽지 않은 본문이 큰 요청이어도 401을 받아야 한다.
	add := func(n int) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for range n {
			fmt.Fprintf(f, "line-%06d %s\n", total, strings.Repeat("x", 1000))
			total++
		}
	}
	var logs bytes.Buffer
	run := func(token string, until func()) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-file", path, "-state", stateFile, "-url", server.URL)
		cmd.Env = append(os.Environ(), childEnv+"=1", bulk.TokenEnv+"="+token)
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		until()
	}
	sent := func() {
		t.Helper()
		for {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if s, err := loadState(stateFile, path); err == nil && s.Offset == info.Size() {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("끝까지 보내지 못했다: %s", logs.String())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	add(9000)
	run("WRONG-TOKEN", func() { waitFor(401, 2) })
	first := newToken("first")
	run(first, func() {
		sent()
		if err := accounts.DisableIngestToken(ctx, metastore.AdminCommand, "first"); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		refused := statuses[401]
		mu.Unlock()
		add(5000)
		waitFor(401, refused+2)
	})
	second := newToken("second")
	run(second, sent)

	var rows, unique uint64
	if err := conn.QueryRow(ctx, "SELECT count(), uniqExact(message) FROM events").Scan(&rows, &unique); err != nil || rows != uint64(total) || unique != rows {
		t.Errorf("%d건, 서로 다른 %d건, %v, want %d", rows, unique, err, total)
	}
	data, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "HTTP 401 invalid_token") {
		t.Errorf("토큰이 틀렸다고 알리지 않았다: %s", out)
	}
	for _, secret := range []string{"WRONG-TOKEN", first, second} {
		if strings.Contains(out+string(data)+apiLogs.String(), secret) {
			t.Error("로그나 상태 파일에 토큰이 남았다")
		}
	}
	t.Logf("%d줄, 응답 %v\n%s", total, statuses, out)
}

func TestTokenRequired(t *testing.T) {
	t.Setenv(bulk.TokenEnv, "")
	if _, _, err := parseFlags([]string{"-file", "app.log", "-state", "s.json"}, new(strings.Builder)); err == nil || !strings.Contains(err.Error(), bulk.TokenEnv) {
		t.Error(err)
	}
}
