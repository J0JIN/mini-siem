// Package clickhousetest는 실제 ClickHouse를 쓰는 테스트의 임시 database를 만든다.
package clickhousetest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Open은 테스트가 끝나면 삭제되는 database에 연결한다. CLICKHOUSE_DSN이 없으면 테스트를 건너뛴다.
func Open(t *testing.T) driver.Conn {
	t.Helper()
	dsn := os.Getenv("CLICKHOUSE_DSN")
	if dsn == "" {
		t.Skip("CLICKHOUSE_DSN is not set")
	}
	open := func(database string) driver.Conn {
		opts, err := clickhouse.ParseDSN(dsn)
		if err != nil {
			t.Fatal("invalid CLICKHOUSE_DSN")
		}
		opts.DialTimeout = 5 * time.Second
		opts.ReadTimeout = 30 * time.Second
		if database != "" {
			opts.Auth.Database = database
		}
		conn, err := clickhouse.Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}

	admin := open("")
	// 패키지마다 다른 프로세스로 동시에 돌아 시각만으로는 이름이 겹친다.
	name := "minisiem_test_" + strings.ToLower(rand.Text())
	Exec(t, t.Context(), admin, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		// t.Context()는 Cleanup 전에 취소된다.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		Exec(t, ctx, admin, "DROP DATABASE "+name)
	})
	return open(name)
}

// Exec는 실패하면 테스트를 중단한다.
func Exec(t *testing.T, ctx context.Context, conn driver.Conn, query string) {
	t.Helper()
	if err := conn.Exec(ctx, query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}
