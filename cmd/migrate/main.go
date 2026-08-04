// Command migrate applies database schema migrations.
package main

import (
	"log/slog"
	"os"

	"minisiem/internal/platform/config"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}

	// 마이그레이션 파일은 아직 없다.
	slog.Info("migrate: nothing to run yet", "clickhouse_dsn", cfg.ClickHouseDSN, "postgres_dsn", cfg.PostgresDSN)
}
