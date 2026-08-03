// Command worker runs the MiniSIEM detection rule scheduler.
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

	// 아직 규칙 스케줄러(M3)가 없어서, config가 실제로 로드됐다는 걸
	// 확인하는 겸 DSN을 로그로 찍어준다.
	slog.Info("worker starting", "clickhouse_dsn", cfg.ClickHouseDSN, "postgres_dsn", cfg.PostgresDSN)

	// select{} 안에 아무 case도 없으면 그 goroutine은 영원히 깨어나지
	// 않는다. Go에서 "이 goroutine을 여기서 무한정 멈춰 세운다"는 관용구다.
	// docker-compose 상에서 worker 컨테이너가 바로 종료돼버리지 않게
	// 막아주는 임시 자리이며, 실제 스케줄 루프가 생기면 지워질 코드다.
	//
	// ponytail: rule scheduler not implemented yet (M3), block so the
	// container stays up until then.
	select {}
}
