// Package postgres는 PostgreSQL 스키마 migration을 담고 적용한다.
package postgres

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/platform/database"
)

// 적용된 파일은 고치지 말고 새 번호로 추가한다. 모두 한 트랜잭션에서 실행하므로
// CREATE INDEX CONCURRENTLY처럼 트랜잭션 안에서 쓸 수 없는 문장은 넣을 수 없다.
//
//go:embed *.sql
var files embed.FS

// lockKey는 migration을 한 번에 하나만 실행하게 하는 advisory lock의 번호다. 값에 의미는 없다.
const lockKey = 5_140_001

// Migrate는 아직 적용하지 않은 migration을 이름순으로 모두 적용하고 적용한 파일 이름을 반환한다.
// 하나라도 실패하면 아무것도 적용하지 않는다. 동시에 실행하면 먼저 시작한 쪽이 끝나기를 기다린다.
// 오류에는 접속 정보가 없다.
func Migrate(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	return migrate(ctx, pool, files)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]string, error) {
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return nil, err
	}
	var applied []string
	step := "begin"
	// 잠금을 얻은 뒤의 문장이 먼저 끝난 쪽의 이력을 볼 수 있어야 한다.
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		step = "lock"
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey); err != nil {
			return err
		}
		step = "create schema_migrations"
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations
			(name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		step = "read schema_migrations"
		var done []string
		if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(name), '{}') FROM schema_migrations").Scan(&done); err != nil {
			return err
		}
		for _, name := range names {
			if slices.Contains(done, name) {
				continue
			}
			step = "apply " + name
			query, err := fs.ReadFile(fsys, name)
			if err != nil {
				return err
			}
			// 인자가 없으면 파일 하나에 든 여러 문장을 그대로 실행한다.
			if _, err := tx.Exec(ctx, string(query)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1)", name); err != nil {
				return err
			}
			applied = append(applied, name)
		}
		step = "commit"
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %s", step, database.ErrorKind(err))
	}
	return applied, nil
}
