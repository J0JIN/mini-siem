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

// 0003은 0002가 넣은 그대로인 규칙만 고친다. 그 밖의 규칙은 새 열이 빈 것 말고는 바뀌지 않는다.
func TestDistinctCountMigration(t *testing.T) {
	old := fstest.MapFS{}
	for _, name := range []string{"0001_detection.sql", "0002_default_rules.sql"} {
		data, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: data}
	}
	const target = " WHERE name LIKE '여러 IP%'"
	for name, tt := range map[string]struct {
		change  string
		changes bool
	}{
		"처음 그대로":       {"", true},
		"실행 중":         {"UPDATE rules SET lease_token = gen_random_uuid(), lease_expires_at = now() + interval '1 minute'" + target, true},
		"켬":            {"UPDATE rules SET enabled = true, updated_at = now()" + target, false},
		"켰다 끔":         {"UPDATE rules SET updated_at = now()" + target, false},
		"DB에서 켬":       {"UPDATE rules SET enabled = true" + target, false},
		"DB에서 이름을 고침":  {"UPDATE rules SET name = '여러 IP'" + target, false},
		"DB에서 설명을 고침":  {"UPDATE rules SET description = ''" + target, false},
		"DB에서 검색식을 고침": {"UPDATE rules SET query = 'a'" + target, false},
		"DB에서 임계치를 고침": {"UPDATE rules SET threshold = 4" + target, false},
		"DB에서 그룹을 고침":  {"UPDATE rules SET group_by = 'host'" + target, false},
		"DB에서 구간을 고침":  {"UPDATE rules SET window_seconds = 601" + target, false},
		"DB에서 심각도를 고침": {"UPDATE rules SET severity = 4" + target, false},
		"DB에서 억제를 고침":  {"UPDATE rules SET cooldown_seconds = 601" + target, false},
		"DB에서 간격을 고침":  {"UPDATE rules SET schedule_seconds = 16" + target, false},
		"지움":           {"DELETE FROM rules" + target, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			pool := postgrestest.Open(t)
			if _, err := migrate(ctx, pool, old); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, tt.change); err != nil {
				t.Fatal(err)
			}
			// 이전 버전이 보는 열
			const columns = `SELECT coalesce(string_agg(concat_ws('|', id, name, description, enabled, query, window_seconds, threshold, group_by,
				severity, cooldown_seconds, schedule_seconds, next_run_at, lease_token, created_at, updated_at), E'\n' ORDER BY id), '') FROM rules`
			read := func(query string) (s string) {
				t.Helper()
				if err := pool.QueryRow(ctx, query).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			const others = " WHERE name NOT LIKE '여러 IP%'"
			before, rest := read(columns), read(columns+others)
			if applied, err := Migrate(ctx, pool); err != nil || !slices.Equal(applied, []string{"0003_distinct_count.sql", "0004_saved_searches.sql"}) {
				t.Fatalf("applied %v, err %v", applied, err)
			}
			if got := read(columns + others); got != rest {
				t.Errorf("다른 기본 규칙이 바뀌었다\n%s\n%s", rest, got)
			}
			if got := read(columns); (got != before) != tt.changes {
				t.Errorf("바뀜 = %v\n%s\n%s", got != before, before, got)
			}
			got := read(`SELECT coalesce(string_agg(concat_ws('|', distinct_field, enabled, threshold, group_by, lease_token IS NULL, updated_at > created_at), ','), '')
				FROM rules WHERE distinct_field <> ''`)
			if want := map[bool]string{true: "src_ip|f|3|username|t|t"}[tt.changes]; got != want {
				t.Errorf("서로 다른 값을 세는 규칙 = %q, want %q", got, want)
			}
			// 이전 버전의 INSERT는 새 열을 모른다.
			if _, err := pool.Exec(ctx, `INSERT INTO rules (name, description, enabled, query, window_seconds, threshold, group_by, severity,
				cooldown_seconds, schedule_seconds, next_run_at, created_at, updated_at) VALUES ('old', '', true, 'a', 300, 5, '', 1, 600, 15, now(), now(), now())`); err != nil {
				t.Error(err)
			}
			if got := read("SELECT 'x' || distinct_field FROM rules WHERE name = 'old'"); got != "x" {
				t.Errorf("이전 버전이 만든 규칙 = %q", got)
			}
		})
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
	if got := slices.Concat(applied[:]...); !slices.Equal(got, []string{"0001_detection.sql", "0002_default_rules.sql", "0003_distinct_count.sql", "0004_saved_searches.sql"}) {
		t.Errorf("applied = %v, want each file once", got)
	}
}
