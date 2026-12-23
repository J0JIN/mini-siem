package database

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrorKind는 DB 오류를 로그에 남겨도 안전한 분류로 바꾼다.
// 드라이버 오류 원문에는 주소와 계정이 들어 있어 그대로 기록하지 않는다.
func ErrorKind(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "sqlstate:" + pgErr.Code
	}
	var chErr *clickhouse.Exception
	if errors.As(err, &chErr) {
		return fmt.Sprintf("clickhouse:%d", chErr.Code)
	}
	if errors.Is(err, clickhouse.ErrAcquireConnTimeout) {
		return "pool_timeout"
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "connect"
}
