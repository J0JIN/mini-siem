package metastore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// hit은 IP 하나가 임계치를 넘은 결과다. n은 그 그룹의 이벤트 수다.
func hit(ip string, n int64, evidence ...string) Detection {
	d := detection(n, evidence...)
	d.GroupKey, d.Title, d.Summary, d.DistinctCount = "src_ip="+ip, "r: src_ip="+ip, "서로 다른 값", n
	return d
}

func hits(from, n int) (detections []Detection) {
	for i := range n {
		detections = append(detections, hit(fmt.Sprintf("10.0.%d.%d", (from+i)/256, (from+i)%256), 1))
	}
	return detections
}

func singleSpec() RuleSpec {
	r := spec("r")
	r.SingleAlert = true
	return r
}

func singleRule(t *testing.T, ctx context.Context, s *Store) Rule {
	t.Helper()
	return must[Rule](t)(s.at(0).CreateRule(ctx, "tester", singleSpec()))
}

// run은 규칙을 offset에 맡아 결과를 기록한다. worker와 같은 길이다.
func (s *Store) run(t *testing.T, ctx context.Context, id string, offset time.Duration, detections ...Detection) {
	t.Helper()
	now := s.at(offset)
	if err := now.CompleteRule(ctx, must[Claim](t)(now.ClaimRuleByID(ctx, "tester", id, lease)), Result{Detections: detections}); err != nil {
		t.Fatal(err)
	}
}

// groupsOf는 Alert의 모든 그룹을 화면이 받는 순서로 "값=건수@더해진 초"로 읽는다.
func groupsOf(t *testing.T, ctx context.Context, s *Store, a Alert) (got []string) {
	t.Helper()
	for _, g := range must[[]AlertGroup](t)(s.ListAlertGroups(ctx, a.ID, a.GroupCount)) {
		got = append(got, fmt.Sprintf("%s:%d@%v", strings.TrimPrefix(g.GroupKey, "src_ip="), g.EventCount, g.AddedAt.Sub(base).Seconds()))
	}
	return got
}

func expect(t *testing.T, step string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", step, got, want)
	}
}

// 설계 3절의 예를 그대로 따른다.
func TestSingleAlertExample(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	const minute = time.Minute
	s.run(t, ctx, rule.ID, 0, hits(0, 9)...)
	a := alerts(t, ctx, s)[0]
	if a.GroupCount != 9 || a.ConfirmedGroupCount != 0 || a.Title != "r: src_ip 9개" || a.GroupKey != "src_ip" || a.Summary != "d" || a.EventCount != 9 || a.Status != StatusOpen {
		t.Fatalf("A = %+v", a)
	}
	s.run(t, ctx, rule.ID, minute, hits(9, 8)...)
	a = must[Alert](t)(s.at(2*minute).SetGroupedAlertStatus(ctx, "kim", a.ID, StatusInvestigating, 17))
	if a.GroupCount != 17 || a.ConfirmedGroupCount != 17 || a.Title != "r: src_ip 17개" {
		t.Fatalf("A = %+v", a)
	}
	// 있던 그룹만 바뀌면 새 그룹이 아니다.
	s.run(t, ctx, rule.ID, 2*minute+10*time.Second, hit("10.0.0.0", 5))
	expect(t, "있던 그룹만", must[int64](t)(s.CountNewGroupAlerts(ctx)), int64(0))
	s.run(t, ctx, rule.ID, 2*minute+30*time.Second, hits(17, 1)...)
	a = must[Alert](t)(s.GetAlert(ctx, a.ID))
	if a.GroupCount != 18 || a.ConfirmedGroupCount != 17 || a.Status != StatusInvestigating || a.EventCount != 22 {
		t.Fatalf("A = %+v", a)
	}
	expect(t, "새 그룹이 있는 Alert", must[int64](t)(s.CountNewGroupAlerts(ctx)), int64(1))
	expect(t, "맨 앞의 그룹", groupsOf(t, ctx, s, a)[0], "10.0.0.17:1@150")
	a = must[Alert](t)(s.SetGroupedAlertStatus(ctx, "kim", a.ID, StatusInvestigating, 18))
	expect(t, "확인한 뒤", must[int64](t)(s.CountNewGroupAlerts(ctx)), int64(0))
	must[Alert](t)(s.at(3*minute).SetGroupedAlertStatus(ctx, "kim", a.ID, StatusClosed, 18))
	closed := must[Alert](t)(s.GetAlert(ctx, a.ID))
	s.run(t, ctx, rule.ID, 4*minute, hit("10.0.0.3", 99))
	expect(t, "닫은 Alert의 그룹이 또 걸림", alerts(t, ctx, s), []Alert{closed})
	s.run(t, ctx, rule.ID, 5*minute, hit("10.0.0.3", 100), hit("10.9.9.9", 5))
	all := alerts(t, ctx, s)
	if len(all) != 2 || !sameAlert(all[1], closed) || all[0].GroupCount != 1 || all[0].Title != "r: src_ip=10.9.9.9" || all[0].Summary != "d" || all[0].Status != StatusOpen {
		t.Fatalf("B = %+v", all)
	}
}

// 억제는 그룹마다 더해진 때부터 센다. Alert는 만든 때부터 억제 시간까지만 새 그룹을 받는다.
func TestSingleAlertBoundary(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	const cooldown, tick = 600 * time.Second, time.Microsecond
	s.run(t, ctx, rule.ID, 0, hit("a", 1, eventA))
	s.run(t, ctx, rule.ID, 540*time.Second, hit("b", 1))
	s.run(t, ctx, rule.ID, cooldown-tick, hit("c", 1))
	if n := count(t, ctx, s, "alerts"); n != 1 {
		t.Fatalf("구간의 끝 바로 앞에서 Alert %d개", n)
	}
	// 600초에 a는 억제가 끝나 새 Alert에 들고, 540초에 더해진 b는 예전 Alert에서 갱신된다. 근거도 저마다의 것이다.
	s.run(t, ctx, rule.ID, cooldown, hit("a", 2, eventA), hit("b", 2, eventB), hit("d", 2))
	all := alerts(t, ctx, s)
	expect(t, "Alert", len(all), 2)
	expect(t, "예전 Alert", groupsOf(t, ctx, s, all[1]), []string{"c:1@599.999999", "b:2@540", "a:1@0"})
	expect(t, "새 Alert", groupsOf(t, ctx, s, all[0]), []string{"a:2@600", "d:2@600"})
	expect(t, "근거", [][]string{all[1].EvidenceEventIDs, all[0].EvidenceEventIDs}, [][]string{{eventB}, {eventA}})
	expect(t, "예전 Alert의 합", all[1].EventCount, int64(4))
	// b의 억제는 1,140초에 끝난다. 그때 새 Alert가 열려 있으므로 거기에 더해진다.
	s.run(t, ctx, rule.ID, 540*time.Second+cooldown-tick, hit("b", 3))
	expect(t, "b의 억제가 끝나기 전", groupsOf(t, ctx, s, alerts(t, ctx, s)[1])[1], "b:3@540")
	s.run(t, ctx, rule.ID, 540*time.Second+cooldown, hit("b", 4))
	all = alerts(t, ctx, s)
	expect(t, "b의 억제가 끝난 뒤", groupsOf(t, ctx, s, all[0]), []string{"b:4@1140", "a:2@600", "d:2@600"})
	expect(t, "Alert", len(all), 2)

	// 억제 시간을 늘려 b가 두 Alert에서 억제 중이면 나중에 더해진 쪽을 따른다.
	longer := singleSpec()
	longer.CooldownSeconds = 86400
	must[Rule](t)(s.UpdateRule(ctx, "tester", rule.ID, longer))
	s.run(t, ctx, rule.ID, 1200*time.Second, hit("b", 9))
	all = alerts(t, ctx, s)
	expect(t, "나중 것", []string{groupsOf(t, ctx, s, all[0])[0], groupsOf(t, ctx, s, all[1])[1]}, []string{"b:9@1140", "b:3@540"})
}

// 갱신하는 조건은 보통 Alert와 같다. 건수만 줄었으면 그대로 두고, 바뀐 것이 없으면 근거와 updated_at도 남는다.
func TestSingleAlertUpdate(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	s.run(t, ctx, rule.ID, 0, hit("a", 5, eventA), hit("b", 3))
	first := alerts(t, ctx, s)[0]
	s.run(t, ctx, rule.ID, time.Minute, hit("a", 4, eventB), hit("b", 2))
	expect(t, "건수만 줄음", alerts(t, ctx, s)[0], first)
	s.run(t, ctx, rule.ID, 2*time.Minute)
	expect(t, "걸린 그룹이 없음", alerts(t, ctx, s)[0], first)

	// b만 바뀌어도 근거는 이 평가에서 이 Alert에 든 그룹 모두의 것이다.
	later := hit("b", 1)
	later.FirstSeen, later.LastSeen = base, base.Add(90*time.Second)
	early := hit("c", 7)
	early.FirstSeen = base.Add(-time.Hour)
	s.run(t, ctx, rule.ID, 2*time.Minute, hit("a", 4, eventB), later, early)
	got := alerts(t, ctx, s)[0]
	if got.EventCount != 5+1+7 || !got.FirstSeen.Equal(base.Add(-time.Hour)) || !got.LastSeen.Equal(base.Add(90*time.Second)) || !slices.Equal(got.EvidenceEventIDs, []string{eventB}) ||
		!got.UpdatedAt.Equal(base.Add(2*time.Minute)) || !got.CreatedAt.Equal(base) {
		t.Errorf("%+v", got)
	}
	groups := must[[]AlertGroup](t)(s.ListAlertGroups(ctx, got.ID, 3))
	if b := groups[2]; b.GroupKey != "src_ip=b" || b.EventCount != 1 || b.DistinctCount != 1 || !b.FirstSeen.Equal(base.Add(-time.Minute)) || !b.LastSeen.Equal(got.LastSeen) || !b.AddedAt.Equal(base) {
		t.Errorf("b = %+v", b)
	}

	// 근거는 그룹마다 하나씩 돌아가며 100개까지다.
	id := func(group, i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%06d%06d", group, i) }
	var many []Detection
	for g := range 3 {
		d := hit(fmt.Sprint("m", g), 9)
		for i := range []int{100, 1, 100}[g] {
			d.EvidenceEventIDs = append(d.EvidenceEventIDs, id(g, i))
		}
		many = append(many, d)
	}
	s.run(t, ctx, rule.ID, 3*time.Minute, many...)
	picked := alerts(t, ctx, s)[0].EvidenceEventIDs
	if len(picked) != 100 || !slices.Equal(picked[:5], []string{id(0, 0), id(1, 0), id(2, 0), id(0, 1), id(2, 1)}) {
		t.Errorf("근거 %d개, %v", len(picked), picked[:5])
	}
}

// 규칙을 바꿔도 이미 만든 묶음 Alert는 그대로다.
func TestSingleAlertRuleChange(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	s.run(t, ctx, rule.ID, 0, hits(0, 3)...)
	first := alerts(t, ctx, s)[0]
	change := func(edit func(*RuleSpec)) {
		t.Helper()
		next := singleSpec()
		edit(&next)
		must[Rule](t)(s.UpdateRule(ctx, "tester", rule.ID, next))
	}
	same := func(step string, total int) {
		t.Helper()
		if got := alerts(t, ctx, s); len(got) != total || !sameAlert(got[len(got)-1], first) {
			t.Fatalf("%s: %+v", step, got)
		}
	}
	// 그룹이 없는 Alert의 group_key는 빈 문자열이다.
	change(func(r *RuleSpec) { r.GroupBy, r.SingleAlert = "", false })
	whole := detection(50)
	whole.GroupKey = ""
	s.run(t, ctx, rule.ID, time.Minute, whole)
	same("그룹 없는 규칙", 2)
	change(func(r *RuleSpec) { r.GroupBy = "username" })
	user := detection(50)
	user.GroupKey = `username="kim"`
	s.run(t, ctx, rule.ID, 2*time.Minute, user)
	same("다른 group_by", 3)
	// 끄면 억제 중이던 그룹이 보통 Alert로 한 번 더 나온다. 다시 켜면 앞의 묶음 Alert로 돌아간다.
	change(func(r *RuleSpec) { r.SingleAlert = false })
	s.run(t, ctx, rule.ID, 3*time.Minute, hits(0, 3)...)
	same("끔", 6)
	change(func(r *RuleSpec) {
		r.Query, r.Threshold, r.Name, r.Description = "host=a", 9, "새 이름", "새 설명"
	})
	s.run(t, ctx, rule.ID, 4*time.Minute, hits(2, 2)...)
	all := alerts(t, ctx, s)
	if got := all[len(all)-1]; len(all) != 6 || got.GroupCount != 4 || got.Title != "r: src_ip 4개" || got.Summary != "새 설명" {
		t.Errorf("%+v", got)
	}

	// 이전 버전이 켜진 규칙의 group_by를 비웠으면 보통 규칙으로 기록한다.
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "UPDATE rules SET group_by = '', single_alert = true"))
	s.run(t, ctx, rule.ID, 5*time.Minute, whole)
	if n := count(t, ctx, s, "alerts"); n != 6 {
		t.Errorf("Alert %d개", n)
	}
	bad := singleSpec()
	bad.GroupBy = ""
	_, err := s.CreateRule(ctx, "tester", bad)
	expectInvalid(t, "그룹 없이 켬", err, "single_alert")
}

// 1,000개에 이른 Alert에는 더하지 않는다. 한 평가는 1,000개까지라 1,999개를 넘지 않는다. 기록의 제한 시간은 2초다.
func TestSingleAlertLimit(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	timed := func(step string, offset time.Duration, detections []Detection) {
		t.Helper()
		for i := range detections { // 값이 가장 긴 그룹과 근거가 가장 많은 그룹이다.
			seed := sha256.Sum256([]byte(detections[i].GroupKey)) // 압축되지 않아야 가장 느리다.
			random := make([]byte, 1536)
			_, _ = rand.NewChaCha8(seed).Read(random)
			detections[i].GroupKey = base64.StdEncoding.EncodeToString(random)
			detections[i].EvidenceEventIDs = slices.Repeat([]string{eventA}, 100)
		}
		now := s.at(offset)
		claim := must[Claim](t)(now.ClaimRuleByID(ctx, "tester", rule.ID, lease))
		start := time.Now()
		if err := now.CompleteRule(ctx, claim, Result{Detections: detections}); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s", step, time.Since(start).Round(time.Millisecond))
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("%s: %s 걸렸다", step, elapsed)
		}
	}
	timed("그룹 1,000개로 만들기", 0, hits(0, 1000))
	timed("1,000개 갱신", time.Second, hits(0, 1000))
	timed("1,000개일 때 새 그룹 1개", 2*time.Second, hits(1000, 1))
	all := alerts(t, ctx, s)
	expect(t, "가득 찬 뒤", []int32{all[0].GroupCount, all[1].GroupCount}, []int32{1, 1000})

	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM alerts"))
	timed("그룹 999개로 만들기", 0, hits(0, 999))
	timed("999개에 1,000개 더하기", time.Second, hits(999, 1000))
	timed("1,999개 가운데 1,000개 갱신", 2*time.Second, hits(500, 1000))
	all = alerts(t, ctx, s)
	expect(t, "Alert", []int32{int32(len(all)), all[0].GroupCount}, []int32{1, 1999})
	start := time.Now()
	groups := must[[]AlertGroup](t)(s.ListAlertGroups(ctx, all[0].ID, all[0].GroupCount))
	t.Logf("1,999개 읽기: %s", time.Since(start).Round(time.Millisecond))
	expect(t, "읽은 그룹", len(groups), 1999)
}

// DB의 시계가 뒤로 가거나 멈춰도, 뒤의 평가가 더한 그룹이 앞의 것보다 앞에 온다.
func TestSingleAlertClock(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	s.run(t, ctx, rule.ID, time.Hour, hit("a", 1), hit("z", 1))
	s.run(t, ctx, rule.ID, time.Hour, hit("y", 1), hit("b", 1))
	s.run(t, ctx, rule.ID, 0, hit("x", 1), hit("a", 2))
	a := alerts(t, ctx, s)[0]
	want := []string{"x:1@3600.000002", "b:1@3600.000001", "y:1@3600.000001", "a:2@3600", "z:1@3600"}
	expect(t, "순서", groupsOf(t, ctx, s, a), want)
	// 409의 그룹은 어떤 수를 보내도 상세의 앞부분과 같다.
	for seen := int32(1); seen < a.GroupCount; seen++ {
		_, err := s.SetGroupedAlertStatus(ctx, "kim", a.ID, StatusClosed, seen)
		var changed *GroupsChangedError
		if !errors.As(err, &changed) || !sameAlert(changed.Alert, a) || !slices.Equal(changed.Groups, must[[]AlertGroup](t)(s.ListAlertGroups(ctx, a.ID, 5))[:a.GroupCount-seen]) {
			t.Errorf("%d개를 보고 닫기 = %v, %+v", seen, err, changed)
		}
	}
	// 먼저 읽은 Alert의 수만큼만 읽으면 그사이 더해진 그룹은 빠진다.
	expect(t, "앞서 읽은 수", len(must[[]AlertGroup](t)(s.ListAlertGroups(ctx, a.ID, 2))), 2)
	expect(t, "앞서 읽은 그룹", must[[]AlertGroup](t)(s.ListAlertGroups(ctx, a.ID, 2))[0].GroupKey, "src_ip=a")
	// 억제도 더해진 시각으로 센다. x의 억제는 앞의 그룹보다 2마이크로초 늦게 끝난다.
	s.run(t, ctx, rule.ID, time.Hour+600*time.Second+time.Microsecond, hit("a", 3), hit("x", 3))
	all := alerts(t, ctx, s)
	expect(t, "억제", [][]string{groupsOf(t, ctx, s, all[0]), groupsOf(t, ctx, s, all[1])[:1]}, [][]string{{"a:3@4200.000001"}, {"x:3@3600.000002"}})
}

// Alert를 만든 문장과 그룹을 넣는 문장 사이에 시계가 뒤로 가도, 그룹의 억제가 Alert보다 먼저 끝나지 않는다.
func TestSingleAlertClockWithinRun(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "CREATE SEQUENCE ticks"))
	back := s.at(0)
	back.clock = "(" + back.clock + " - nextval('ticks') * interval '1 second')" // 읽을 때마다 1초씩 뒤로 간다.
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return back.recordGroups(ctx, tx, rule, []Detection{hit("a", 1)})
	}); err != nil {
		t.Fatal(err)
	}
	a := alerts(t, ctx, s)[0]
	if g := must[[]AlertGroup](t)(s.ListAlertGroups(ctx, a.ID, 1))[0]; g.AddedAt.Before(a.CreatedAt) {
		t.Errorf("Alert는 %v, 그룹은 %v", a.CreatedAt, g.AddedAt)
	}
}

// 켜고 끈 것이 감사 로그에 앞뒤의 값으로 남는다.
func TestSingleAlertAudit(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	must[Rule](t)(s.UpdateRule(ctx, "kim", rule.ID, spec("r")))
	must[Rule](t)(s.UpdateRule(ctx, "lee", rule.ID, singleSpec()))
	got := entries(t, ctx, s)
	if len(got) != 3 || !strings.Contains(got[0], `"single_alert": true`) {
		t.Fatalf("%v", got)
	}
	expect(t, "켜고 끔", got[1:], []string{
		"kim rule.update " + rule.ID + ` {"name": "r", "changes": {"single_alert": [true, false]}}`,
		"lee rule.update " + rule.ID + ` {"name": "r", "changes": {"single_alert": [false, true]}}`,
	})
}

func TestGroupedAlertStatus(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	s.run(t, ctx, rule.ID, 0, hits(0, 3)...)
	id := alerts(t, ctx, s)[0].ID
	set := func(status string, seen int32) (Alert, error) {
		return s.SetGroupedAlertStatus(ctx, "kim", id, status, seen)
	}
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM audit_log"))

	_, err := s.SetGroupedAlertStatus(ctx, "kim", unknownID, StatusClosed, 99)
	expectErr(t, "없는 Alert", err, ErrNotFound)
	_, err = set(StatusOpen, 99)
	expectErr(t, "전이를 수보다 먼저 본다", err, ErrTransition)
	_, err = s.SetAlertStatus(ctx, "kim", id, StatusOpen)
	expectErr(t, "전이를 빠진 수보다 먼저 본다", err, ErrTransition)
	for _, status := range []string{StatusClosed, StatusInvestigating} {
		_, err = s.SetAlertStatus(ctx, "kim", id, status)
		expectInvalid(t, "수 없이 "+status, err, "group_count")
		for _, seen := range []int32{-1, 0, 4} {
			_, err = set(status, seen)
			expectInvalid(t, fmt.Sprint(seen, status), err, "group_count")
		}
	}
	if got := must[Alert](t)(s.GetAlert(ctx, id)); got.Status != StatusOpen || got.ConfirmedGroupCount != 0 {
		t.Fatalf("거부한 뒤 = %+v", got)
	}

	step := func(name, status string, seen, confirmed int32) {
		t.Helper()
		if got, err := set(status, seen); err != nil || got.Status != status || got.ConfirmedGroupCount != confirmed || got.GroupCount != 3 {
			t.Fatalf("%s = %+v, %v", name, got, err)
		}
	}
	step("덜 보고 조사", StatusInvestigating, 2, 2)
	step("새 그룹 확인", StatusInvestigating, 3, 3)
	step("다시 확인", StatusInvestigating, 3, 3)
	step("오래된 화면의 확인", StatusInvestigating, 1, 3)
	_, err = set(StatusClosed, 2)
	if changed := (*GroupsChangedError)(nil); !errors.As(err, &changed) || len(changed.Groups) != 1 || changed.Alert.GroupCount != 3 {
		t.Fatalf("덜 보고 닫기 = %v", err)
	}
	expect(t, "덜 보고 닫은 뒤", must[Alert](t)(s.GetAlert(ctx, id)).Status, StatusInvestigating)
	step("닫기", StatusClosed, 3, 3)
	_, err = s.SetAlertStatus(ctx, "kim", id, StatusInvestigating)
	expectInvalid(t, "수 없이 다시 열기", err, "group_count")
	step("다시 열기", StatusInvestigating, 1, 3)
	must[Alert](t)(s.SetAlertAssignee(ctx, "lee", id, "김하나"))

	line := func(action, first, last string) string {
		return fmt.Sprintf(`%s %s {%s"rule_id": "%s", %s"group_key": "src_ip", "rule_name": "r", "group_count": 3}`, action, id, first, rule.ID, last)
	}
	expect(t, "감사 로그", entries(t, ctx, s), []string{
		line("kim alert.status", `"status": ["open", "investigating"], `, ""),
		line("kim alert.status", `"status": ["investigating", "investigating"], `, ""),
		line("kim alert.status", `"status": ["investigating", "closed"], `, ""),
		line("kim alert.status", `"status": ["closed", "investigating"], `, ""),
		line("lee alert.assignee", "", `"assignee": ["", "김하나"], `),
	})

	// 보통 Alert는 본 수를 받지 않고, 같은 상태도 거부한다.
	must[pgconn.CommandTag](t)(s.pool.Exec(ctx, "DELETE FROM alerts"))
	must[Rule](t)(s.UpdateRule(ctx, "tester", rule.ID, spec("r")))
	s.run(t, ctx, rule.ID, 0, hits(0, 1)...)
	id = alerts(t, ctx, s)[0].ID
	_, err = set(StatusInvestigating, 1)
	expectErr(t, "보통 Alert", err, ErrNotGrouped)
	must[Alert](t)(s.SetAlertStatus(ctx, "kim", id, StatusInvestigating))
	_, err = s.SetAlertStatus(ctx, "kim", id, StatusInvestigating)
	expectErr(t, "보통 Alert의 같은 상태", err, ErrTransition)
}

// 기록과 닫기가 겹치면 뒤에 온 쪽이 기다렸다가 앞의 결과를 보고 정한다. 어느 순서에서도 그룹이 닫힌 Alert에 조용히 들지 않는다.
func TestSingleAlertRaces(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	// begin은 규칙을 맡은 기록처럼 rules 행을 잠그고 기록한 뒤 commit하지 않는다.
	begin := func(detections ...Detection) pgx.Tx {
		t.Helper()
		tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		must[pgconn.CommandTag](t)(tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", rule.ID))
		if err := s.at(time.Minute).recordGroups(ctx, tx, rule, detections); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	// after는 call이 잠금을 기다리게 된 뒤에 tx를 commit하고 call의 결과를 돌려준다.
	after := func(tx pgx.Tx, call func() error) error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- call() }()
		waitForLock(t, ctx, s.pool)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return <-done
	}
	record := func(detections ...Detection) error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT FROM rules WHERE id = $1 FOR UPDATE", rule.ID); err != nil {
				return err
			}
			return s.at(time.Minute).recordGroups(ctx, tx, rule, detections)
		})
	}

	// 동시에 만들면 Alert는 하나이고 두 쪽의 그룹이 모두 든다.
	if err := after(begin(hit("a", 1), hit("b", 1)), func() error { return record(hit("b", 2), hit("c", 1)) }); err != nil {
		t.Fatal(err)
	}
	all := alerts(t, ctx, s)
	expect(t, "동시에 만들기", len(all), 1)
	expect(t, "그룹", groupsOf(t, ctx, s, all[0]), []string{"c:1@60.000001", "a:1@60", "b:2@60"})
	a := all[0]

	// 기록이 먼저면 닫기는 거절되고 더해진 그룹을 받는다.
	err := after(begin(hit("d", 1)), func() error {
		_, err := s.SetGroupedAlertStatus(ctx, "kim", a.ID, StatusClosed, 3)
		return err
	})
	var changed *GroupsChangedError
	if !errors.As(err, &changed) || changed.Alert.GroupCount != 4 || changed.Alert.Title != "r: src_ip 4개" || changed.Alert.Status != StatusOpen ||
		len(changed.Groups) != 1 || changed.Groups[0].GroupKey != "src_ip=d" {
		t.Fatalf("기록 뒤의 닫기 = %v, %+v", err, changed)
	}
	expect(t, "닫히지 않음", must[Alert](t)(s.GetAlert(ctx, a.ID)).Status, StatusOpen)

	// 닫기가 먼저면 기록은 닫힌 것을 보고 새 Alert를 만든다. 닫은 Alert에 있던 그룹은 나오지 않는다.
	tx := must[pgx.Tx](t)(s.pool.Begin(ctx))
	defer tx.Rollback(ctx)
	must[pgconn.CommandTag](t)(tx.Exec(ctx, "UPDATE alerts SET status = 'closed', confirmed_group_count = 4 WHERE id = $1", a.ID))
	if err := after(tx, func() error { return record(hit("a", 9), hit("e", 1)) }); err != nil {
		t.Fatal(err)
	}
	all = alerts(t, ctx, s)
	expect(t, "닫은 뒤의 Alert", len(all), 2)
	i := slices.IndexFunc(all, func(x Alert) bool { return x.ID == a.ID })
	expect(t, "닫은 Alert", groupsOf(t, ctx, s, all[i])[3], "b:2@60")
	expect(t, "닫은 Alert의 수", all[i].GroupCount, int32(4))
	expect(t, "새 Alert", groupsOf(t, ctx, s, all[1-i]), []string{"e:1@60"})
	b := all[1-i]

	// 담당자와 메모도 기록과 엇갈려 멈추지 않는다. 메모는 기다리지 않는다.
	tx = begin(hit("f", 1))
	if _, err := s.AddAlertNote(ctx, "kim", b.ID, "n"); err != nil {
		t.Fatal(err)
	}
	if err := after(tx, func() error { _, err := s.SetAlertAssignee(ctx, "kim", b.ID, "김"); return err }); err != nil {
		t.Fatal(err)
	}
	if got := must[Alert](t)(s.GetAlert(ctx, b.ID)); got.Assignee != "김" || got.GroupCount != 2 {
		t.Errorf("%+v", got)
	}
	// 규칙을 지우는 쪽은 기록을 기다리고, 지운 뒤에도 묶음 Alert와 그룹은 남는다.
	if err := after(begin(hit("g", 1)), func() error { return s.DeleteRule(ctx, "kim", rule.ID) }); err != nil {
		t.Fatal(err)
	}
	expect(t, "규칙을 지운 뒤", groupsOf(t, ctx, s, must[Alert](t)(s.GetAlert(ctx, b.ID))), []string{"g:1@60.000002", "f:1@60.000001", "e:1@60"})
}

// 그룹으로 찾으면 보통 Alert와 그 그룹이 든 묶음 Alert가 함께 나온다.
func TestListAlertsByGroup(t *testing.T) {
	s, ctx := openStore(t)
	rule := singleRule(t, ctx, s)
	s.run(t, ctx, rule.ID, 0, hit("a", 1), hit("b", 1))
	must[Rule](t)(s.UpdateRule(ctx, "tester", rule.ID, spec("r")))
	s.run(t, ctx, rule.ID, time.Minute, hit("a", 1), hit("c", 1))
	for key, want := range map[string][]string{
		"src_ip=a": {"r: src_ip=a", "r: src_ip 2개"}, "src_ip=b": {"r: src_ip 2개"}, "src_ip=c": {"r: src_ip=c"}, "src_ip=d": {},
	} {
		got := []string{}
		for _, a := range must[[]Alert](t)(s.ListAlerts(ctx, AlertFilter{GroupKey: key, Limit: 10})) {
			got = append(got, a.Title)
		}
		expect(t, key, got, want)
	}
}
