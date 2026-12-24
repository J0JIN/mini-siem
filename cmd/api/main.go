// Command api serves the MiniSIEM HTTP API.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"minisiem/internal/api"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/config"
	"minisiem/internal/platform/database"
	"minisiem/internal/platform/logging"
)

func main() {
	// 환경변수를 읽어 서버 설정을 준비한다.
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}

	// JSON 형식의 애플리케이션 로그를 사용한다.
	logger := logging.New(cfg.LogLevel)
	slog.SetDefault(logger)

	// 풀만 만들고 접속은 하지 않는다. DB가 꺼져 있어도 API는 시작하고 health가 상태를 알린다.
	clickhouse, err := database.OpenClickHouse(cfg.ClickHouseDSN)
	if err != nil {
		logger.Error("clickhouse setup failed", "error", err)
		os.Exit(1)
	}
	defer clickhouse.Close()
	postgres, err := database.OpenPostgres(context.Background(), cfg.PostgresDSN)
	if err != nil {
		logger.Error("postgres setup failed", "error", err)
		os.Exit(1)
	}
	defer postgres.Close()

	events := eventstore.New(clickhouse)
	// API 라우터와 시간 제한을 포함한 HTTP 서버를 만든다.
	srv := &http.Server{
		Addr:         cfg.HTTPAddr,
		Handler:      api.New(logger, clickhouse, postgres, events, events, metastore.New(postgres)),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	// Ctrl+C(SIGINT) 또는 SIGTERM을 받으면 ctx.Done()이 준비된다.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 서버 실행 결과를 메인 고루틴으로 전달할 채널이다.
	serveErr := make(chan error, 1)
	go func() {
		logger.Info("api starting", "addr", cfg.HTTPAddr)
		// ListenAndServe는 서버가 멈출 때까지 실행된 뒤 error를 반환한다.
		serveErr <- srv.ListenAndServe()
	}()

	// 서버 오류 또는 종료 신호 중 먼저 발생한 이벤트를 처리한다.
	select {
	case err := <-serveErr:
		// Shutdown으로 인한 ErrServerClosed는 정상 종료로 취급한다.
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api server failed", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("api shutting down")
		// 새 요청은 받지 않고, 진행 중인 요청이 끝날 때까지 제한 시간만 기다린다.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("api shutdown failed", "error", err)
			os.Exit(1)
		}
	}
}
