// Command worker runs the MiniSIEM detection rule scheduler.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"minisiem/internal/detection"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/config"
	"minisiem/internal/platform/database"
	"minisiem/internal/platform/logging"
)

func main() {
	// 환경변수를 읽어 워커 설정을 준비한다.
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}

	logger := logging.New(cfg.LogLevel)
	slog.SetDefault(logger)

	// 풀만 만들고 접속은 하지 않는다. DB가 꺼져 있어도 시작하고 접속될 때까지 다시 시도한다.
	// 풀은 닫지 않는다. PostgreSQL이 응답하지 않으면 pgxpool의 Close가 15초까지 기다려 종료가 늦어진다.
	clickhouse, err := database.OpenClickHouse(cfg.ClickHouseDSN)
	if err != nil {
		logger.Error("clickhouse setup failed", "error", err)
		os.Exit(1)
	}
	postgres, err := database.OpenPostgres(context.Background(), cfg.PostgresDSN)
	if err != nil {
		logger.Error("postgres setup failed", "error", err)
		os.Exit(1)
	}

	// Ctrl+C(SIGINT) 또는 SIGTERM을 받으면 ctx가 끝나고, 실행 중인 규칙의 결과를 기록한 뒤 RunWorker가 반환한다.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("worker starting")
	detection.RunWorker(ctx, logger, eventstore.New(clickhouse), metastore.New(postgres))
	logger.Info("worker stopped")
}
