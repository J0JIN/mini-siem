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
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL pool options")
	}
	return pool, nil
}
