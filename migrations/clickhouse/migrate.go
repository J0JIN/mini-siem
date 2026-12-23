// Package clickhouse는 ClickHouse 스키마 migration을 담고 적용한다.
package clickhouse

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// ClickHouse DDL은 트랜잭션이 아니다. DDL과 이력 기록 사이에서 실패해도 다시 실행할 수 있도록
// 파일마다 IF NOT EXISTS를 쓴 문장 하나만 둔다. 적용된 파일은 고치지 말고 새 번호로 추가한다.
//
//go:embed *.sql
var files embed.FS

// Migrate는 아직 적용하지 않은 migration을 이름순으로 적용하고 적용한 파일 이름을 반환한다.
func Migrate(ctx context.Context, conn driver.Conn) ([]string, error) {
	return migrate(ctx, conn, files)
}

func migrate(ctx context.Context, conn driver.Conn, fsys fs.FS) ([]string, error) {
	if err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations
		(name String, applied_at DateTime64(3, 'UTC') DEFAULT now64(3))
		ENGINE = MergeTree ORDER BY name`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	var done []string
	if err := conn.QueryRow(ctx, "SELECT groupUniqArray(name) FROM schema_migrations").Scan(&done); err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}

	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return nil, err
	}
	var applied []string
	for _, name := range names {
		if slices.Contains(done, name) {
			continue
		}
		query, err := fs.ReadFile(fsys, name)
		if err != nil {
			return applied, err
		}
		if err := conn.Exec(ctx, string(query)); err != nil {
			return applied, fmt.Errorf("apply %s: %w", name, err)
		}
		if err := conn.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES (?)", name); err != nil {
			return applied, fmt.Errorf("record %s: %w", name, err)
		}
		applied = append(applied, name)
	}
	return applied, nil
}
