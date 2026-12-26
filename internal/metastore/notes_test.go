package metastore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestAlertAssigneeAndNotes(t *testing.T) {
	s, ctx := openStore(t)
	must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	two := detection(5)
	two.GroupKey = "b"
	if err := s.at(0).CompleteRule(ctx, mustClaim(t, ctx, s.at(0)), Result{Detections: []Detection{detection(5), two}}); err != nil {
		t.Fatal(err)
	}
	all := alerts(t, ctx, s)
	want, other := all[0], all[1]
	if want.Assignee != "" || len(must[[]AlertNote](t)(s.ListAlertNotes(ctx, want.ID))) != 0 {
		t.Errorf("처음 = %+v", want)
	}

	longest := strings.Repeat("가", 66) + "aa"
	for i, status := range []string{StatusOpen, StatusInvestigating, StatusClosed} {
		if status != StatusOpen {
			want = must[Alert](t)(s.at(0).SetAlertStatus(ctx, "tester", want.ID, status))
		}
		for j, name := range []string{"김하나", longest, ""} {
			at := time.Duration(i*10+j+1) * time.Minute
			got := must[Alert](t)(s.at(at).SetAlertAssignee(ctx, "tester", want.ID, name))
			want.Assignee, want.UpdatedAt = name, base.Add(at)
			if !sameAlert(got, want) || !sameAlert(must[Alert](t)(s.GetAlert(ctx, want.ID)), want) {
				t.Errorf("%s에서 담당자 %q = %+v", status, name, got)
			}
		}
		must[AlertNote](t)(s.at(time.Duration(i)*time.Second).AddAlertNote(ctx, "tester", want.ID, status))
	}
	if got := must[Alert](t)(s.GetAlert(ctx, other.ID)); !sameAlert(got, other) {
		t.Errorf("다른 Alert = %+v", got)
	}

	// 시간순이고, 시각이 같으면 넣은 순서다. 메모는 Alert의 행을 바꾸지 않는다.
	text := " 첫 줄\n\t<b>\x01\u202e" + strings.Repeat("n", 4000)
	must[AlertNote](t)(s.at(-time.Second).AddAlertNote(ctx, "tester", want.ID, text))
	must[AlertNote](t)(s.at(0).AddAlertNote(ctx, "tester", want.ID, "같은 시각"))
	var bodies []string
	for _, note := range must[[]AlertNote](t)(s.ListAlertNotes(ctx, want.ID)) {
		bodies = append(bodies, note.Body)
	}
	if !slices.Equal(bodies, []string{text, StatusOpen, "같은 시각", StatusInvestigating, StatusClosed}) {
		t.Errorf("메모 = %q", bodies)
	}
	if got := must[Alert](t)(s.GetAlert(ctx, want.ID)); !sameAlert(got, want) {
		t.Errorf("메모를 쓴 뒤 = %+v", got)
	}
	if notes := must[[]AlertNote](t)(s.ListAlertNotes(ctx, other.ID)); len(notes) != 0 {
		t.Errorf("다른 Alert의 메모 = %+v", notes)
	}

	must[AlertNote](t)(s.AddAlertNote(ctx, "tester", other.ID, strings.Repeat("n", 4096)))
	for _, name := range []string{strings.Repeat("a", 201), strings.Repeat("가", 67), "a\x00", "\xff"} {
		_, err := s.SetAlertAssignee(ctx, "tester", want.ID, name)
		expectInvalid(t, "담당자", err, "assignee")
	}
	for _, body := range []string{"", " \n\t\u3000", strings.Repeat("n", 4097), "a\x00", "\xff"} {
		_, err := s.AddAlertNote(ctx, "tester", want.ID, body)
		expectInvalid(t, "메모", err, "body")
	}
	for _, id := range []string{unknownID, "not-a-uuid"} {
		_, err := s.SetAlertAssignee(ctx, "tester", id, "a")
		expectErr(t, "담당자 "+id, err, ErrNotFound)
		_, err = s.AddAlertNote(ctx, "tester", id, "a")
		expectErr(t, "메모 "+id, err, ErrNotFound)
	}
}

// 동시에 쓴 메모는 모두 남고, 상한은 Alert마다 센다.
func TestAlertNotesConcurrently(t *testing.T) {
	const clients = 8 // 연결 수와 같다.
	s, ctx := openStore(t)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, `INSERT INTO alerts (rule_id, rule_name, severity, group_key, episode, title, summary,
			first_seen, last_seen, event_count, evidence_event_ids, created_at, updated_at)
		SELECT gen_random_uuid(), 'r', 1, '', 1, 't', '', $1, $1, 1, '{}', $1, $1 FROM generate_series(1, 2)`, base))
	all := alerts(t, ctx, s)
	id := all[0].ID
	add := func(from int) (errs [clients]error) {
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = s.AddAlertNote(ctx, "tester", id, fmt.Sprint(from+i)) })
		}
		wg.Wait()
		return errs
	}
	want := map[string]bool{}
	for from := 0; from < 5*clients; from += clients {
		for i, err := range add(from) {
			if err != nil {
				t.Error(err)
			}
			want[fmt.Sprint(from+i)] = true
		}
	}
	notes := must[[]AlertNote](t)(s.ListAlertNotes(ctx, id))
	for _, note := range notes {
		delete(want, note.Body)
	}
	if len(notes) != 5*clients || len(want) != 0 {
		t.Errorf("메모 %d개, 사라진 것 %v", len(notes), want)
	}

	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "INSERT INTO alert_notes (alert_id, body, created_at) SELECT $1, 'n', now() FROM generate_series(1, $2::int)",
		id, MaxAlertNotes-1-len(notes)))
	for _, err := range add(0) {
		if err != nil && !errors.Is(err, ErrNoteLimit) {
			t.Error(err)
		}
	}
	if n := count(t, ctx, s, "alert_notes"); n < MaxAlertNotes || n > MaxAlertNotes-1+clients {
		t.Errorf("마지막 자리에 동시에 쓴 뒤 %d개", n)
	}
	_, err := s.AddAlertNote(ctx, "tester", id, "더")
	expectErr(t, "상한", err, ErrNoteLimit)
	must[AlertNote](t)(s.AddAlertNote(ctx, "tester", all[1].ID, "다른 Alert"))
}

// 상태 변경, 담당자 변경, worker의 갱신이 같은 행을 기다렸다가 이어서 써도 서로의 값을 잃지 않는다. 메모는 기다리지 않는다.
func TestAlertChangesTogether(t *testing.T) {
	s, ctx := openStore(t)
	rule := must[Rule](t)(s.at(0).CreateRule(ctx, "tester", spec("r")))
	record := func(n int64) error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			return s.at(time.Minute).recordDetections(ctx, tx, rule, []Detection{detection(n)})
		})
	}
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.at(0).recordDetections(ctx, tx, rule, []Detection{detection(1)})
	}); err != nil {
		t.Fatal(err)
	}
	id := alerts(t, ctx, s)[0].ID
	for round := range 6 {
		must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "UPDATE alerts SET status = 'open'"))
		tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
		defer tx.Rollback(ctx)
		must[pgconn.CommandTag](t)(tx.Exec(ctx, "SELECT FROM alerts WHERE id = $1 FOR NO KEY UPDATE", id)) // UPDATE와 같은 잠금
		name, events := fmt.Sprint("담당 ", round), int64(round+2)
		changes := []func() error{
			func() error { _, err := s.SetAlertStatus(ctx, "tester", id, StatusInvestigating); return err },
			func() error { _, err := s.SetAlertAssignee(ctx, "tester", id, name); return err },
			func() error { return record(events) },
		}
		var wg sync.WaitGroup
		for i := range changes { // 기다리는 순서를 바꿔 가며
			wg.Go(func() {
				if err := changes[(i+round)%3](); err != nil {
					t.Error(err)
				}
			})
			waitForLocks(t, s, i+1)
		}
		must[AlertNote](t)(s.AddAlertNote(ctx, "tester", id, name))
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if got := must[Alert](t)(s.GetAlert(ctx, id)); got.Status != StatusInvestigating || got.Assignee != name || got.EventCount != events {
			t.Errorf("%d: 상태 %s, 담당자 %q, 이벤트 %d", round, got.Status, got.Assignee, got.EventCount)
		}
		if notes := must[[]AlertNote](t)(s.ListAlertNotes(ctx, id)); len(notes) != round+1 || notes[round].Body != name {
			t.Errorf("%d: 메모 = %+v", round, notes)
		}
	}
	if n := count(t, ctx, s, "alerts"); n != 1 {
		t.Errorf("Alert %d개", n)
	}
	// 담당자가 있어도 억제 구간이 끝나면 새 Alert가 되고, 담당자를 이어받지 않는다.
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.at(600*time.Second).recordDetections(ctx, tx, rule, []Detection{detection(9)})
	}); err != nil {
		t.Fatal(err)
	}
	if got := alerts(t, ctx, s); len(got) != 2 || got[0].Assignee != "" || got[1].Assignee != "담당 5" {
		t.Errorf("억제 구간이 끝난 뒤 = %+v", got)
	}
}

// waitForLocks는 잠금을 기다리는 연결이 n개가 될 때까지 기다린다. 기다려야 할 쪽이 실패했으면 그만둔다.
func waitForLocks(t *testing.T, s *Store, n int) {
	t.Helper()
	for waiting := 0; waiting < n && !t.Failed(); time.Sleep(10 * time.Millisecond) {
		if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
}
