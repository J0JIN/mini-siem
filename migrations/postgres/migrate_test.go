package postgres

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"minisiem/internal/postgrestest"
)

func TestMigrate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := postgrestest.Open(t)

	// 뒤 파일이 앞 파일에 의존하므로 순서가 바뀌면 실패한다.
	good := fstest.MapFS{
		"0001_a.sql": {Data: []byte("CREATE TABLE a (id int); CREATE TABLE b (id int);")},
		"0002_b.sql": {Data: []byte("ALTER TABLE b ADD COLUMN name text")},
	}
	broken := fstest.MapFS{"0001_a.sql": good["0001_a.sql"], "0002_b.sql": {Data: []byte("CREATE TABLE broken")}}
	applied, err := migrate(ctx, pool, broken)
	if err == nil || err.Error() != "apply 0002_b.sql: sqlstate:42601" || applied != nil {
		t.Fatalf("broken: applied %v, err %v", applied, err)
	}
	// 실패하면 앞 파일도 남지 않아 고친 뒤 처음부터 적용된다.
	applied, err = migrate(ctx, pool, good)
	if err != nil || !slices.Equal(applied, []string{"0001_a.sql", "0002_b.sql"}) {
		t.Fatalf("after failure: applied %v, err %v", applied, err)
	}
	applied, err = migrate(ctx, pool, good)
	if err != nil || applied != nil {
		t.Fatalf("rerun: applied %v, err %v", applied, err)
	}
}

func TestMigrateConcurrently(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := postgrestest.Open(t)
	// DB의 기본 격리 수준이 달라도 안전해야 한다. 새 연결부터 적용된다.
	if _, err := pool.Exec(ctx, `DO $$ BEGIN
		EXECUTE format('ALTER DATABASE %I SET default_transaction_isolation = %L', current_database(), 'repeatable read');
	END $$`); err != nil {
		t.Fatal(err)
	}
	pool.Reset()

	var (
		wg      sync.WaitGroup
		applied [6][]string
		errs    [6]error
	)
	for i := range applied {
		wg.Go(func() { applied[i], errs[i] = Migrate(ctx, pool) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := slices.Concat(applied[:]...); !slices.Equal(got, []string{"0001_detection.sql", "0002_default_rules.sql"}) {
		t.Errorf("applied = %v, want each file once", got)
	}
}
