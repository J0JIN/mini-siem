package database

import (
	"context"
	"errors"
	"fmt"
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

func TestErrorKind(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{&pgconn.PgError{Code: "28P01", Message: "secret-value"}, "sqlstate:28P01"},
		{&clickhouse.Exception{Code: 516, Message: "secret-value"}, "clickhouse:516"},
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
