// Command worker runs the MiniSIEM detection rule scheduler.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"minisiem/internal/platform/config"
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

	// 현재는 규칙 스케줄러가 없어, 설정이 로드됐는지만 로그로 확인한다.
	logger.Info("worker starting", "clickhouse_dsn", cfg.ClickHouseDSN, "postgres_dsn", cfg.PostgresDSN)

	// Ctrl+C(SIGINT) 또는 SIGTERM을 받으면 ctx.Done()이 준비된다.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// main이 끝날 때 신호 감지를 정리한다.
	defer stop()
	// 종료 신호가 올 때까지 대기한다.
	<-ctx.Done()

	logger.Info("worker stopping")
}
