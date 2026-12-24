package database

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestOpenDoesNotConnect(t *testing.T) {
	// 1번 포트에는 서버가 없다. 접속 없이 풀만 만들어져야 API가 DB보다 먼저 뜰 수 있다.
	conn, err := OpenClickHouse("clickhouse://127.0.0.1:1/minisiem")
	if err != nil {
		t.Fatalf("OpenClickHouse() error = %v", err)
	}
	conn.Close()

	pool, err := OpenPostgres(context.Background(), "postgres://127.0.0.1:1/minisiem")
	if err != nil {
		t.Fatalf("OpenPostgres() error = %v", err)
	}
	pool.Close()
}

func TestOpenPostgresLimitsIdleTransaction(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_DSN is not set")
	}
	pool, err := OpenPostgres(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var got string
	if err := pool.QueryRow(t.Context(), "SHOW idle_in_transaction_session_timeout").Scan(&got); err != nil {
		t.Fatal(ErrorKind(err))
	}
	if got != "10s" {
		t.Errorf("idle_in_transaction_session_timeout = %q, want 10s", got)
	}
}

func TestOpenHidesDSNInError(t *testing.T) {
	const dsn = "bad://user:secret-value@db.example:port/minisiem"

	_, chErr := OpenClickHouse(dsn)
	_, pgErr := OpenPostgres(context.Background(), dsn)
	for name, err := range map[string]error{"clickhouse": chErr, "postgres": pgErr} {
		if err == nil {
			t.Errorf("%s: error = nil, want invalid DSN error", name)
		} else if strings.Contains(err.Error(), "secret-value") || strings.Contains(err.Error(), "db.example") {
			t.Errorf("%s: error exposes DSN", name)
		}
	}
}

// DSN의 debug=true는 서버 오류 원문과 주소를 stdout에 남긴다.
func TestOpenClickHouseIgnoresDebug(t *testing.T) {
	// 드라이버는 연결할 때의 os.Stdout에 기록한다.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if c, err := listener.Accept(); err == nil {
			c.Close()
		}
	}()
	conn, err := OpenClickHouse("clickhouse://" + listener.Addr().String() + "/minisiem?debug=true")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Ping(t.Context()); err == nil {
		t.Error("Ping() error = nil")
	}
	w.Close()
	if out, _ := io.ReadAll(r); len(out) > 0 {
		t.Errorf("드라이버 로그가 남았다: %s", out)
	}
}

func TestErrorKind(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{&pgconn.PgError{Code: "28P01", Message: "secret-value"}, "sqlstate:28P01"},
		{&clickhouse.Exception{Code: 516, Message: "secret-value"}, "clickhouse:516"},
		{clickhouse.ErrAcquireConnTimeout, "pool_timeout"},
		{context.DeadlineExceeded, "timeout"},
		{&net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, "timeout"},
		{&net.OpError{Op: "dial", Err: errors.New("secret-value refused")}, "connect"},
	}
	for _, tt := range tests {
		// 드라이버가 오류를 감싸 반환해도 분류가 같아야 한다.
		if got := ErrorKind(fmt.Errorf("wrapped: %w", tt.err)); got != tt.want {
			t.Errorf("ErrorKind(%T) = %q, want %q", tt.err, got, tt.want)
		}
	}
}
