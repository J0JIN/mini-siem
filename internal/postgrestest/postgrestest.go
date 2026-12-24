// Package postgrestest는 실제 PostgreSQL을 쓰는 테스트의 임시 database를 만든다.
package postgrestest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/platform/database"
)

// Open은 테스트가 끝나면 삭제되는 database에 연결한다. POSTGRES_DSN이 없으면 테스트를 건너뛴다.
func Open(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_DSN is not set")
	}
	open := func(name string) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal("invalid POSTGRES_DSN")
		}
		cfg.ConnConfig.ConnectTimeout = 5 * time.Second
		cfg.MaxConns = 8 // 동시 실행을 확인하려면 CPU 수와 관계없이 연결이 여러 개 필요하다.
		if name != "" {
			cfg.ConnConfig.Database = name
		}
		pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal("invalid PostgreSQL pool options")
		}
		t.Cleanup(pool.Close)
		return pool
	}

	admin := open("")
	// 패키지마다 다른 프로세스로 동시에 돌아 시각만으로는 이름이 겹친다.
	name := "minisiem_test_" + strings.ToLower(rand.Text())
	exec(t, t.Context(), admin, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		// t.Context()는 Cleanup 전에 취소된다.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		exec(t, ctx, admin, "DROP DATABASE "+name+" WITH (FORCE)")
	})
	return open(name)
}

func exec(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string) {
	t.Helper()
	if _, err := pool.Exec(ctx, query); err != nil {
		// 접속 오류 원문에는 주소와 계정이 들어 있다.
		t.Fatalf("%s: %s", query, database.ErrorKind(err))
	}
}
