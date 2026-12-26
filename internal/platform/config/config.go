// Package config는 환경변수에서 프로세스 설정을 읽는다.
package config

import (
	"fmt"
	"os"
	"time"
)

// Config는 API와 워커가 공유하는 설정이다.
type Config struct {
	HTTPAddr        string
	ClickHouseDSN   string
	PostgresDSN     string
	LogLevel        string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
}

// Load는 환경변수와 기본값으로 설정을 만든다.
func Load() (Config, error) {
	var cfg Config
	var err error

	// TLS가 없어 비밀번호와 토큰이 그대로 오가므로 기본값은 루프백이다. 컨테이너는 HTTP_ADDR로 바꾼다.
	cfg.HTTPAddr = getString("HTTP_ADDR", "127.0.0.1:8080")
	cfg.ClickHouseDSN = getString("CLICKHOUSE_DSN", "clickhouse://localhost:9000/minisiem")
	cfg.PostgresDSN = getString("POSTGRES_DSN", "postgres://localhost:5432/minisiem?sslmode=disable")
	cfg.LogLevel = getString("LOG_LEVEL", "info")

	if cfg.ReadTimeout, err = getDuration("HTTP_READ_TIMEOUT", 5*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.WriteTimeout, err = getDuration("HTTP_WRITE_TIMEOUT", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout, err = getDuration("SHUTDOWN_TIMEOUT", 15*time.Second); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func getString(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func getDuration(key string, def time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s: %w", key, err)
	}
	return d, nil
}
