// Command migrate applies ClickHouse and PostgreSQL schema migrations.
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

	// migrations/clickhouse, migrations/postgres 아래 .sql 파일들이
	// 아직 없다 (M1에서 작성 예정). 그 전까지는 이 커맨드가 할 일이
	// 없으므로, config가 정상적으로 읽혔다는 것만 로그로 남기고 끝낸다.
	//
	// ponytail: no migration files yet (M1), add when migrations/clickhouse
	// and migrations/postgres exist.
	slog.Info("migrate: nothing to run yet", "clickhouse_dsn", cfg.ClickHouseDSN, "postgres_dsn", cfg.PostgresDSN)
}
