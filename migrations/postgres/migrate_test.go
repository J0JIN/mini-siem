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
			if applied, err := Migrate(ctx, pool); err != nil || !slices.Equal(applied, []string{"0003_distinct_count.sql", "0004_saved_searches.sql", "0005_alert_notes.sql", "0006_accounts_and_tokens.sql", "0007_audit_log.sql", "0008_single_alert.sql"}) {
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

// 0005는 있던 Alert를 다시 쓰거나 읽지 않아 표가 커도 잠금이 짧다. 이전 버전의 쓰기는 새 스키마에서도 된다.
func TestAlertNotesMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := postgrestest.Open(t)
	old := fstest.MapFS{}
	for _, name := range []string{"0001_detection.sql", "0002_default_rules.sql", "0003_distinct_count.sql", "0004_saved_searches.sql"} {
		data, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: data}
	}
	if _, err := migrate(ctx, pool, old); err != nil {
		t.Fatal(err)
	}
	// 이전 버전의 문장은 새 열을 모른다. 같은 구간이면 갱신한다.
	const insert = `INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT '00000000-0000-4000-8000-000000000000', 'r', 1, i::text, 1, 't', '', now(), now(), 1, '{}', now(), now() FROM generate_series(1, 1000) i
		ON CONFLICT (rule_id, group_key, episode) DO UPDATE SET event_count = alerts.event_count + 1`
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}

	migration, err := files.ReadFile("0005_alert_notes.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// 표의 파일이 바뀌면 다시 쓴 것이고, 전체를 훑은 수가 늘면 읽은 것이다. 이 연결의 앞 문장이 센 수도 남아 있어 차이를 본다.
	state := func() (file uint32, scans int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT pg_relation_filenode('alerts'),
			coalesce((SELECT seq_scan FROM pg_stat_xact_user_tables WHERE relname = 'alerts'), 0)`).Scan(&file, &scans); err != nil {
			t.Fatal(err)
		}
		return file, scans
	}
	file, scans := state()
	if _, err := tx.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	if newFile, newScans := state(); newFile != file || newScans != scans {
		t.Errorf("alerts를 다시 쓰거나(%v) %d번 읽었다", newFile != file, newScans-scans)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if applied, err := Migrate(ctx, pool); err != nil || !slices.Equal(applied, []string{"0005_alert_notes.sql", "0006_accounts_and_tokens.sql", "0007_audit_log.sql", "0008_single_alert.sql"}) {
		t.Fatalf("applied %v, err %v", applied, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE alerts SET assignee = '김하나' WHERE group_key = '1'"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert); err != nil {
		t.Fatal(err)
	}
	var kept, empty int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE assignee = '김하나'), count(*) FILTER (WHERE assignee = '')
		FROM alerts WHERE event_count = 2`).Scan(&kept, &empty); err != nil || kept != 1 || empty != 999 {
		t.Errorf("이전 버전이 갱신한 뒤 담당자가 있는 것 %d, 없는 것 %d, err %v", kept, empty, err)
	}
}

// 0008은 rules와 alerts를 다시 쓰지 않고, 이전 버전의 쓰기는 새 스키마에서도 된다. 이전 버전이 바꾼 묶음 Alert의 그룹 수도 남는다.
func TestSingleAlertMigration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := postgrestest.Open(t)
	old := fstest.MapFS{}
	names, err := files.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range names {
		if f.Name() < "0008" {
			data, err := files.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			old[f.Name()] = &fstest.MapFile{Data: data}
		}
	}
	if _, err := migrate(ctx, pool, old); err != nil {
		t.Fatal(err)
	}
	// 이전 버전의 문장은 새 열을 모른다.
	write := func(episode int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
				first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
			SELECT '00000000-0000-4000-8000-000000000000', 'r', 1, 'src_ip=10.0.0.8', $1, 't', '', now(), now(), 1, '{}', now(), now()
			ON CONFLICT (rule_id, group_key, episode) DO UPDATE SET event_count = alerts.event_count + 1`, episode); err != nil {
			t.Fatal(err)
		}
	}
	write(1)
	state := func() (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT concat_ws(' ', pg_relation_filenode('alerts'), pg_relation_filenode('rules'))").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	if applied, err := Migrate(ctx, pool); err != nil || !slices.Equal(applied, []string{"0008_single_alert.sql"}) {
		t.Fatalf("applied %v, err %v", applied, err)
	}
	if got := state(); got != before {
		t.Errorf("표를 다시 썼다: %s, %s", before, got)
	}
	write(1)
	write(2)
	if _, err := pool.Exec(ctx, "UPDATE alerts SET group_count = 3, confirmed_group_count = 2 WHERE episode = 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE alerts SET status = 'closed' WHERE status = ANY('{open,investigating}')"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `SELECT string_agg(concat_ws('/', status, event_count, group_count, confirmed_group_count), ' ' ORDER BY episode)
		|| ' ' || (SELECT bool_or(single_alert) FROM rules) FROM alerts`).Scan(&got); err != nil || got != "closed/2/0/0 closed/1/3/2 false" {
		t.Errorf("%q, %v", got, err)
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
	if got := slices.Concat(applied[:]...); !slices.Equal(got, []string{"0001_detection.sql", "0002_default_rules.sql", "0003_distinct_count.sql", "0004_saved_searches.sql", "0005_alert_notes.sql", "0006_accounts_and_tokens.sql", "0007_audit_log.sql", "0008_single_alert.sql"}) {
		t.Errorf("applied = %v, want each file once", got)
	}
}
