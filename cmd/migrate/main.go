// Command migrate applies database schema migrations.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/platform/config"
	schema "minisiem/migrations/clickhouse"
)

const (
	dialTimeout    = 5 * time.Second
	migrateTimeout = time.Minute
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}
	applied, err := run(cfg.ClickHouseDSN)
	if err != nil {
		slog.Error("clickhouse migration failed", "applied", applied, "error", err)
		os.Exit(1)
	}
	slog.Info("clickhouse migration done", "applied", applied)
}

func run(dsn string) ([]string, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		// 파싱 오류에는 DSN 일부가 들어갈 수 있어 원인을 남기지 않는다.
		return nil, errors.New("invalid CLICKHOUSE_DSN")
	}
	opts.DialTimeout = dialTimeout
	opts.ReadTimeout = migrateTimeout
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), migrateTimeout)
	defer cancel()
	return schema.Migrate(ctx, conn)
}
