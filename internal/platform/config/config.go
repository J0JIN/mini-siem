// Package config loads process configuration from environment variables
// using only the standard library.
package config

import (
	"fmt"
	"os"
	"time"
)

// Config holds settings shared by cmd/api and cmd/worker.
type Config struct {
	HTTPAddr        string
	ClickHouseDSN   string
	PostgresDSN     string
	LogLevel        string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
}

// Load reads Config from the process environment, applying defaults for
// any variable that is unset.
//
// Go 함수는 값을 여러 개 반환할 수 있다. 여기서는 (결과, 에러) 쌍을
// 반환하는데, 이게 Go에서 예외 대신 에러를 다루는 표준 방식이다.
// 호출하는 쪽은 매번 err != nil을 직접 확인해야 한다.
func Load() (Config, error) {
	// var cfg Config로 선언하면 Config의 "제로 값"(문자열은 "",
	// 숫자는 0 등 필드별 기본값)으로 채워진 구조체가 만들어진다.
	// new/malloc 없이 바로 쓸 수 있는 상태다.
	var cfg Config
	var err error

	cfg.HTTPAddr = getString("HTTP_ADDR", ":8080")
	cfg.ClickHouseDSN = getString("CLICKHOUSE_DSN", "clickhouse://localhost:9000/minisiem")
	cfg.PostgresDSN = getString("POSTGRES_DSN", "postgres://localhost:5432/minisiem?sslmode=disable")
	cfg.LogLevel = getString("LOG_LEVEL", "info")

	// Go의 대표적인 에러 처리 패턴: 함수 호출 결과를 조건문 안에서
	// 바로 대입(cfg.ReadTimeout, err = ...)하고, 그 자리에서 err를
	// 확인한다. try/catch가 없는 대신 이 패턴이 반복해서 등장한다.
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

// 이름이 소문자로 시작하는 함수/변수(getString, getDuration)는 이
// 패키지 밖에서는 보이지 않는다. Go는 private 키워드 대신 대문자/
// 소문자 구분으로 공개 범위를 정한다. Load처럼 대문자로 시작하면
// 다른 패키지에서 config.Load()로 호출할 수 있는 공개 API가 된다.
func getString(key, def string) string {
	// os.LookupEnv는 (값, 존재여부) 두 개를 반환하는 "comma-ok" 패턴이다.
	// 환경변수가 아예 없는 경우와 빈 문자열로 설정된 경우를 구분할 수 있다.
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
		// %w는 원본 에러를 감싸서(wrap) 반환한다. 나중에 errors.Is/As로
		// 이 에러가 어떤 원인에서 왔는지 추적할 수 있게 해준다.
		return 0, fmt.Errorf("config: invalid %s: %w", key, err)
	}
	return d, nil
}
