// Command api serves the MiniSIEM HTTP API.
package main

import (
	"log/slog"
	"net/http"
	"os"

	"minisiem/internal/platform/config"
)

func main() {
	// config.Load()도 (결과, 에러) 두 값을 반환한다. err가 nil이 아니면
	// 여기서 바로 로그를 남기고 os.Exit(1)로 비정상 종료한다. Go에는
	// panic/recover가 있지만 이런 "시작할 수 없음" 상황엔 잘 안 쓰고,
	// 이렇게 명시적으로 에러를 확인하고 종료하는 편이다.
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config load failed", "error", err)
		os.Exit(1)
	}

	// &http.Server{...}는 struct를 만들면서 바로 그 주소를 가져오는
	// 문법이다 (composite literal + &). 필드 이름을 지정해서 채우므로
	// 순서는 상관없고, 지정하지 않은 필드는 zero value로 남는다.
	// Handler에 http.NewServeMux()를 그냥 빈 채로 넣었는데, 실제 라우트
	// (/api/v1/health 등)는 다음 TODO 항목에서 등록할 예정이다.
	srv := &http.Server{
		Addr:         cfg.HTTPAddr,
		Handler:      http.NewServeMux(),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	slog.Info("api starting", "addr", cfg.HTTPAddr)

	// ListenAndServe는 서버가 떠 있는 동안 계속 블로킹되다가, 서버가
	// 멈추면 에러를 반환한다. 정상적으로 Shutdown()이 호출돼서 멈춘
	// 경우에도 http.ErrServerClosed라는 "성공을 뜻하는 에러"를 돌려주기
	// 때문에, 그 값과 비교해서 진짜 실패인지 걸러낸다. (지금은 아직
	// graceful shutdown을 안 붙여서 이 분기가 실제로 타지는 않는다.)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("api server failed", "error", err)
		os.Exit(1)
	}
}
