package detection

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/platform/database"
	"minisiem/internal/postgrestest"
	"minisiem/internal/search"
	chschema "minisiem/migrations/clickhouse"
	pgschema "minisiem/migrations/postgres"
)

// workerEnv는 임시 database 두 개에 연결한 저장소다. 기본 규칙은 지운다.
type workerEnv struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	events  *eventstore.Store
	rules   *metastore.Store
	flakyCH *eventstore.Store // network를 거쳐 접속한다.
	flakyPG *metastore.Store
	network *network
}

func openWorkerEnv(t *testing.T) workerEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	conn, pool := clickhousetest.Open(t), postgrestest.Open(t)
	if _, err := chschema.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pgschema.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	env := workerEnv{ctx: ctx, pool: pool, events: eventstore.New(conn), rules: metastore.New(pool), network: &network{conns: map[net.Conn]bool{}}}
	env.exec(t, "DELETE FROM rules")

	opts, err := clickhouse.ParseDSN(os.Getenv("CLICKHOUSE_DSN"))
	if err != nil {
		t.Fatal("invalid CLICKHOUSE_DSN")
	}
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&opts.Auth.Database); err != nil {
		t.Fatal(err)
	}
	opts.DialContext = func(ctx context.Context, addr string) (net.Conn, error) { return env.network.dial(ctx, "tcp", addr) }
	flaky, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatal("invalid ClickHouse options")
	}
	t.Cleanup(func() { flaky.Close() })
	cfg := pool.Config()
	cfg.ConnConfig.DialFunc = env.network.dial
	flakyPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("invalid PostgreSQL options")
	}
	t.Cleanup(flakyPool.Close)
	env.flakyCH, env.flakyPG = eventstore.New(flaky), metastore.New(flakyPool)
	return env
}

// network는 끊을 수 있는 접속이다.
type network struct {
	mu    sync.Mutex
	down  bool
	conns map[net.Conn]bool
}

func (n *network) dial(ctx context.Context, protocol, addr string) (net.Conn, error) {
	n.mu.Lock()
	down := n.down
	n.mu.Unlock()
	if down {
		return nil, &net.OpError{Op: "dial", Err: errors.New("secret-value refused")}
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, protocol, addr)
	if err == nil {
		n.mu.Lock()
		n.conns[conn] = true
		n.mu.Unlock()
	}
	return conn, err
}

func (n *network) set(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = down
	if down {
		for conn := range n.conns {
			conn.Close()
		}
		clear(n.conns)
	}
}

func (env workerEnv) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := env.pool.Exec(env.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (env workerEnv) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := env.pool.QueryRow(env.ctx, "SELECT count(*) FROM "+query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wait은 query가 want개 이상을 셀 때까지 기다린다.
func (env workerEnv) wait(t *testing.T, limit time.Duration, want int, query string, args ...any) {
	t.Helper()
	for deadline := time.Now().Add(limit); env.count(t, query, args...) < want; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s 안에 %s가 %d개가 되지 않았다", limit, query, want)
		}
	}
}

func (env workerEnv) rule(t *testing.T, name string, change func(*metastore.RuleSpec)) metastore.Rule {
	t.Helper()
	s := spec()
	s.Name, s.ScheduleSeconds = name, 1
	if change != nil {
		change(&s)
	}
	rule, err := env.rules.CreateRule(env.ctx, "tester", s)
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

// failLogins는 조금 전에 같은 IP에서 일어난 로그인 실패 n건을 저장한다.
func (env workerEnv) failLogins(t *testing.T, ip string, n int) {
	t.Helper()
	var events []event.Event
	for i := range n {
		at := time.Now().Add(-time.Duration(i+5) * time.Second)
		ev, err := event.Parse([]byte(fmt.Sprintf(`{"timestamp":%q,"source_type":"auth","source":"s","severity":3,"category":"authentication",
			"action":"failure","message":"m","src_ip":%q}`, at.UTC().Format(time.RFC3339Nano), ip)), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if _, err := env.events.Insert(env.ctx, events); err != nil {
		t.Fatal(err)
	}
}

func (env workerEnv) noLeases(t *testing.T) {
	t.Helper()
	if n := env.count(t, "rules WHERE lease_token IS NOT NULL"); n != 0 {
		t.Errorf("lease %d개가 남았다", n)
	}
}

// 완료 조건 1: worker 두 개가 같은 규칙을 계속 다퉈도 IP마다 Alert는 하나이고, 이벤트를 넣은 뒤 30초 안에 만든다.
func TestWorkersMakeOneAlert(t *testing.T) {
	env := openWorkerEnv(t)
	rule := env.rule(t, "r", nil)
	var mu sync.Mutex
	ran := map[int]int{}
	var workers []*workerRun
	for i := range 2 {
		events := hookedEvents{env.events, func(context.Context, string) error {
			mu.Lock()
			defer mu.Unlock()
			ran[i]++
			return nil
		}}
		workers = append(workers, startWorker(t, events, env.rules))
	}
	env.failLogins(t, "10.0.0.8", 5)
	env.failLogins(t, "10.0.0.9", 4)
	env.wait(t, 30*time.Second, 1, "alerts")
	bothRan := func() bool { mu.Lock(); defer mu.Unlock(); return ran[0] > 0 && ran[1] > 0 }
	for before := env.count(t, "rule_runs"); env.count(t, "rule_runs") < before+5 || !bothRan(); time.Sleep(50 * time.Millisecond) {
		if env.ctx.Err() != nil {
			t.Fatalf("두 worker가 함께 실행하지 않았다: %v", ran)
		}
	}
	for _, w := range workers {
		w.shutdown()
		if logs := w.logs.String(); strings.Contains(logs, "not recorded") {
			t.Errorf("로그 = %s", logs)
		}
	}
	alerts, err := env.rules.ListAlerts(env.ctx, metastore.AlertFilter{Limit: 10})
	if err != nil || len(alerts) != 1 || alerts[0].GroupKey != "src_ip=10.0.0.8" || alerts[0].EventCount != 5 || alerts[0].RuleID != rule.ID {
		t.Errorf("alerts = %+v, %v", alerts, err)
	}
	// 한 번에 한 worker만 실행했다면 실행 구간이 겹치지 않는다.
	if n := env.count(t, "rule_runs a JOIN rule_runs b ON a.id < b.id AND a.rule_id = b.rule_id AND a.finished_at > b.started_at"); n != 0 {
		t.Errorf("같은 규칙의 실행 %d쌍이 겹쳤다", n)
	}
	env.noLeases(t)
}

// 이벤트 수가 아니라 서로 다른 IP의 수로 탐지하고, 억제 구간에서 늘어난 수는 같은 Alert에 반영한다.
func TestWorkerCountsDistinctValues(t *testing.T) {
	env := openWorkerEnv(t)
	env.rule(t, "r", func(r *metastore.RuleSpec) { r.GroupBy, r.DistinctField, r.Threshold = "action", "src_ip", 3 })
	w := startWorker(t, env.events, env.rules)
	runs := func() {
		t.Helper()
		env.wait(t, 30*time.Second, env.count(t, "rule_runs")+2, "rule_runs") // 하나는 이벤트를 넣기 전에 시작했을 수 있다.
	}
	env.failLogins(t, "10.0.0.1", 9)
	env.failLogins(t, "::ffff:10.0.0.1", 1)
	env.failLogins(t, "10.0.0.2", 1)
	runs()
	if n := env.count(t, "alerts"); n != 0 {
		t.Errorf("이벤트 11건, IP 2개에서 Alert %d건", n)
	}
	env.failLogins(t, "10.0.0.3", 1)
	env.wait(t, 30*time.Second, 1, "alerts WHERE event_count = 12 AND summary = '서로 다른 src_ip 3개 (임계치 3개). d'")
	env.failLogins(t, "10.0.0.4", 1)
	env.wait(t, 30*time.Second, 1, "alerts WHERE event_count = 13 AND summary = '서로 다른 src_ip 4개 (임계치 3개). d'")
	runs()
	w.shutdown()
	if n := env.count(t, "alerts"); n != 1 {
		t.Errorf("Alert %d건", n)
	}
	if n := env.count(t, "rule_runs WHERE error_code NOT IN ('', 'canceled')"); n != 0 {
		t.Errorf("실패한 실행 %d건: %s", n, w.logs.String())
	}
}

// hookedEvents는 규칙의 첫 번째 조건 값으로 hook을 부른 뒤 실제로 평가한다.
type hookedEvents struct {
	*eventstore.Store
	hook func(ctx context.Context, name string) error
}

func (h hookedEvents) MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]eventstore.MatchedGroup, error) {
	if err := h.hook(ctx, fmt.Sprint(filter[0].Value)); err != nil {
		return nil, err
	}
	return h.Store.MatchGroups(ctx, filter, by, distinct, scope, threshold, limit)
}

// 완료 조건 2: 평가 중에 죽은 worker의 규칙은 lease가 끝난 뒤 다른 worker가 이어받는다.
func TestWorkerTakesOverDeadWorker(t *testing.T) {
	env := openWorkerEnv(t)
	rule := env.rule(t, "r", nil)
	env.failLogins(t, "10.0.0.8", 5)
	// 죽은 worker는 규칙을 맡은 상태만 남긴다. 기다리는 시간을 줄이려고 lease를 짧게 잡는다.
	dead, ok, err := env.rules.ClaimRule(env.ctx, 3*time.Second)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	w := startWorker(t, env.events, env.rules)
	env.wait(t, 30*time.Second, 1, "alerts")
	w.shutdown()
	if n := env.count(t, "rule_runs WHERE started_at < $1", dead.StartedAt.Add(3*time.Second)); n != 0 {
		t.Error("lease가 끝나기 전에 실행했다")
	}
	// 죽은 줄 알았던 worker가 늦게 끝내도 결과를 버린다.
	if err := env.rules.CompleteRule(env.ctx, dead, metastore.Result{}); !errors.Is(err, metastore.ErrLeaseLost) {
		t.Errorf("늦은 기록 = %v", err)
	}
	if n := env.count(t, "alerts WHERE rule_id = $1", rule.ID); n != 1 {
		t.Errorf("alerts = %d", n)
	}
	env.noLeases(t)
}

// 완료 조건 3: 실패, 시간 초과, panic이 나는 규칙은 실패로 남고 다른 규칙은 계속 실행된다.
func TestWorkerRecordsFailures(t *testing.T) {
	env := openWorkerEnv(t)
	named := func(name string) func(*metastore.RuleSpec) {
		return func(s *metastore.RuleSpec) { s.Query, s.Description = "host="+name, "secret-value" }
	}
	want := map[string]string{"panics": "panic", "fails": "clickhouse:47", "hangs": "timeout", "broken": "invalid_rule"}
	for name := range want {
		env.rule(t, name, named(name))
	}
	env.exec(t, "UPDATE rules SET query = 'secret-value=1' WHERE name = 'broken'")
	env.rule(t, "healthy", nil)
	env.failLogins(t, "10.0.0.8", 5)

	release := make(chan struct{})
	w := startWorker(t, hookedEvents{env.events, func(_ context.Context, name string) error {
		switch name {
		case "panics":
			panic("secret-value")
		case "fails":
			return errors.New("clickhouse:47")
		case "hangs":
			<-release // 기한을 무시한다.
		}
		return nil
	}}, env.rules)
	env.wait(t, 30*time.Second, 1, "alerts")
	for name, code := range want {
		env.wait(t, 30*time.Second, 1, "rule_runs r JOIN rules ON rules.id = r.rule_id WHERE name = $1 AND error_code = $2", name, code)
	}
	before := env.count(t, "rule_runs r JOIN rules ON rules.id = r.rule_id WHERE name = 'healthy' AND error_code = ''")
	env.wait(t, 30*time.Second, before+2, "rule_runs r JOIN rules ON rules.id = r.rule_id WHERE name = 'healthy' AND error_code = ''")
	w.shutdown()
	close(release)
	env.noLeases(t)
	if logs := w.logs.String(); containsAny(logs, "secret", "host=", "SELECT", "10.0.0.8") {
		t.Errorf("로그 = %s", logs)
	}
}

func containsAny(s string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(s, part) })
}

// 완료 조건 4: DB가 없는 채로 시작하거나 중간에 끊겨도 끝나지 않고, 돌아오면 탐지한다.
func TestWorkerSurvivesOutage(t *testing.T) {
	env := openWorkerEnv(t)
	env.network.set(true)
	env.rule(t, "r", nil)
	pgDown := startWorker(t, env.events, env.flakyPG)
	time.Sleep(3 * time.Second)
	if n := env.count(t, "rule_runs"); n != 0 {
		t.Fatalf("끊긴 동안 %d번 실행했다", n)
	}
	env.failLogins(t, "10.0.0.8", 5)
	env.network.set(false)
	env.wait(t, 30*time.Second, 1, "alerts WHERE group_key = 'src_ip=10.0.0.8'")

	env.network.set(true) // 쓰던 연결도 끊는다.
	time.Sleep(3 * time.Second)
	env.failLogins(t, "10.0.0.9", 5)
	env.network.set(false)
	env.wait(t, 40*time.Second, 1, "alerts WHERE group_key = 'src_ip=10.0.0.9'") // 끊길 때 맡고 있었다면 lease가 끝나야 한다.
	pgDown.shutdown()
	env.noLeases(t)

	// ClickHouse만 끊기면 실패로 기록하고, 돌아오면 다음 실행에서 탐지한다.
	env.network.set(true)
	chDown := startWorker(t, env.flakyCH, env.rules)
	env.wait(t, 30*time.Second, 2, "rule_runs WHERE error_code = 'connect'")
	env.failLogins(t, "10.0.0.10", 5)
	env.network.set(false)
	env.wait(t, 30*time.Second, 1, "alerts WHERE group_key = 'src_ip=10.0.0.10'")
	chDown.shutdown()
	env.noLeases(t)
	if n := env.count(t, "alerts"); n != 3 {
		t.Errorf("alerts = %d", n)
	}
	for _, w := range []*workerRun{pgDown, chDown} {
		if logs := w.logs.String(); !strings.Contains(logs, "connect") || containsAny(logs, "secret", "SELECT", "10.0.0", "authentication") {
			t.Errorf("로그 = %s", logs)
		}
	}
}

// 완료 조건 4: 평가 중과 기록 중에 종료 신호를 받아도 결과가 남고 lease가 풀린다.
func TestWorkerShutdownReleasesLeases(t *testing.T) {
	env := openWorkerEnv(t)
	env.rule(t, "r", nil)
	started := make(chan struct{}, 1)
	w := startWorker(t, hookedEvents{env.events, func(ctx context.Context, _ string) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}, env.rules)
	<-started
	w.shutdown()
	if n := env.count(t, "rule_runs WHERE error_code = 'canceled'"); n != 1 {
		t.Errorf("취소로 기록된 실행 = %d", n)
	}
	env.noLeases(t)

	// 기록이 잠금을 기다리는 동안 신호를 받는다.
	env.failLogins(t, "10.0.0.8", 5)
	tx, err := env.pool.Begin(env.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(env.ctx)
	if _, err := tx.Exec(env.ctx, "LOCK TABLE alerts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	w = startWorker(t, env.events, env.rules)
	env.wait(t, 30*time.Second, 1, "pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'")
	w.stop()
	if err := tx.Rollback(env.ctx); err != nil {
		t.Fatal(err)
	}
	<-w.stopped
	// 잠금이 풀리는 것과 기록의 제한 시간 중 무엇이 먼저든 실행은 기록되고 lease는 풀린다.
	if n := env.count(t, "rule_runs"); n != 2 {
		t.Errorf("실행 이력 = %d", n)
	}
	env.noLeases(t)
}

// 접속은 되지만 응답하지 않는 DB에서도 실제 드라이버로 제한 시간이 지켜진다. ClickHouse 드라이버는 handshake 중에 ctx를 무시한다.
func TestWorkerWithSilentDatabases(t *testing.T) {
	env := openWorkerEnv(t)
	env.rule(t, "r", nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 100)
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			accepted <- struct{}{}
		}
	}()
	t.Cleanup(func() { // 풀을 닫기 전에 끊어야 Close가 기다리지 않는다.
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	addr := listener.Addr().String()

	silentCH, err := database.OpenClickHouse("clickhouse://" + addr + "/minisiem")
	if err != nil {
		t.Fatal(err)
	}
	defer silentCH.Close()
	w := startWorker(t, eventstore.New(silentCH), env.rules)
	env.wait(t, Lease, 1, "rule_runs WHERE error_code <> ''")
	w.shutdown()
	if n := env.count(t, "rule_runs WHERE finished_at - started_at > $1", Lease); n != 0 {
		t.Error("실행이 lease보다 길었다")
	}
	env.noLeases(t)

	silentPG, err := database.OpenPostgres(env.ctx, "postgres://"+addr+"/minisiem?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	for len(accepted) > 0 {
		<-accepted
	}
	w = startWorker(t, env.events, metastore.New(silentPG))
	<-accepted
	if got := w.shutdown(); got > 10*time.Second {
		t.Errorf("종료에 %s 걸렸다", got)
	}
}
