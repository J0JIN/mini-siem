package config

import (
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.HTTPAddr != "127.0.0.1:8080" {
		t.Errorf("HTTPAddr = %q, want 127.0.0.1:8080", cfg.HTTPAddr)
	}
	if cfg.ReadTimeout != 5*time.Second {
		t.Errorf("ReadTimeout = %v, want 5s", cfg.ReadTimeout)
	}
}

func TestLoadOverridesFromEnv(t *testing.T) {
	// t.Setenv는 os.Setenv와 달리 테스트가 끝나면 환경변수를 자동으로
	// 원래 값으로 되돌려준다. 다른 테스트에 값이 새어나가지 않는다.
	t.Setenv("HTTP_ADDR", ":9090")
	t.Setenv("HTTP_READ_TIMEOUT", "2s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.HTTPAddr != ":9090" {
		t.Errorf("HTTPAddr = %q, want :9090", cfg.HTTPAddr)
	}
	if cfg.ReadTimeout != 2*time.Second {
		t.Errorf("ReadTimeout = %v, want 2s", cfg.ReadTimeout)
	}
}

func TestLoadInvalidDuration(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "not-a-duration")

	// t.Fatal은 실패 시 그 자리에서 테스트 함수 실행을 중단한다(Errorf는
	// 기록만 하고 계속 진행). 이후 코드가 err를 전제로 하면 Fatal을 쓴다.
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want error for invalid SHUTDOWN_TIMEOUT")
	}
}
