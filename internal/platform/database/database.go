// Package database는 ClickHouse와 PostgreSQL 연결 풀을 연다.
package database

import (
	"context"
	"errors"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"
)

const dialTimeout = 5 * time.Second

// 트랜잭션에서 다음 문장을 기다리는 동안 프로세스가 멈추거나 네트워크가 끊기면 서버가 이 시간 뒤에 연결을 끊어 잠금을 푼다.
// 문장을 묶어 보낼 때 서버가 메시지를 하나 이상 온전히 받고 Sync를 받기 전에 멈추면 적용되지 않는다.
// 문장을 묶어 보내는 metastore의 CompleteRule은 transaction_timeout으로 막는다.
// 없으면 worker가 잠근 규칙을 다른 worker가 계속 건너뛴다.
const idleInTransactionTimeout = "10s"

// 두 드라이버 모두 풀을 만들 때 접속하지 않으므로 DB가 꺼져 있어도 성공한다.
// 파싱 오류에는 DSN 일부가 들어갈 수 있어 원인을 남기지 않는다.

// OpenClickHouse는 ClickHouse 연결 풀을 연다.
func OpenClickHouse(dsn string) (driver.Conn, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, errors.New("invalid CLICKHOUSE_DSN")
	}
	opts.DialTimeout = dialTimeout
	// DSN의 debug=true는 주소와 서버 오류 원문을 stdout에 남긴다.
	opts.Debug = false
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, errors.New("invalid ClickHouse options")
	}
	return conn, nil
}

// OpenPostgres는 PostgreSQL 연결 풀을 연다.
func OpenPostgres(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid POSTGRES_DSN")
	}
	cfg.ConnConfig.ConnectTimeout = dialTimeout
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = idleInTransactionTimeout
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL pool options")
	}
	return pool, nil
}

// PoolUsage는 연결 풀에서 쓰고 있는 자리(접속 중인 것 포함)와 한도를 구한다. DB에 접속하지 않는다. 연결 풀이 아니면 ok가 false다.
func PoolUsage(pool any) (inUse, limit int, ok bool) {
	switch pool := pool.(type) {
	case driver.Conn:
		stats := pool.Stats()
		return stats.Open, stats.MaxOpenConns, true
	case *pgxpool.Pool:
		stat := pool.Stat()
		return int(stat.TotalConns() - stat.IdleConns()), int(stat.MaxConns()), true
	}
	return 0, 0, false
}
