package eventstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/search"
)

// match는 검색식과 group_by를 받아 이벤트 수로 MatchGroups를 실행한다.
func match(t *testing.T, ctx context.Context, s *Store, query, by string, scope search.Scope, threshold, limit int) []MatchedGroup {
	t.Helper()
	return matchDistinct(t, ctx, s, query, by, "", scope, threshold, limit)
}

func matchDistinct(t *testing.T, ctx context.Context, s *Store, query, by, distinct string, scope search.Scope, threshold, limit int) []MatchedGroup {
	t.Helper()
	filter, err := search.ParseFilter(query)
	if err != nil {
		t.Fatal(err)
	}
	var fields [2]*search.Field
	for i, name := range []string{by, distinct} {
		if name == "" {
			continue
		}
		f, err := search.ParseGroupField(name)
		if err != nil {
			t.Fatal(err)
		}
		fields[i] = &f
	}
	groups, err := s.MatchGroups(ctx, filter, fields[0], fields[1], scope, threshold, limit)
	if err != nil {
		t.Fatalf("%s by %s, distinct %s: %v", query, by, distinct, err)
	}
	return groups
}

func TestMatchGroups(t *testing.T) {
	store, conn, ctx := openStore(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	scope := search.Scope{TenantID: "default", From: base, To: base.Add(time.Minute)}
	long := strings.Repeat("가", 1000) // 3,000바이트. 1,024바이트에서 문자 중간이 잘린다.
	insert := func(host, tenant, ip, attributes string, severity int, offsets ...time.Duration) {
		t.Helper()
		batch, err := conn.PrepareBatch(ctx, "INSERT INTO events (id, tenant_id, timestamp, source_type, host, severity, src_ip, message, attributes)")
		if err != nil {
			t.Fatal(err)
		}
		defer batch.Close()
		for i, offset := range offsets {
			var src any
			if ip != "" {
				src = ip
			}
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", offset.Milliseconds()+int64(i)+1)
			if err := batch.Append(id, tenant, base.Add(offset), "auth", host, uint8(severity), src, "Failed login", attributes); err != nil {
				t.Fatal(err)
			}
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert("a", "default", "10.0.0.8", `{"n":7,"v":"`+long+`x"}`, 3, 0, time.Second, 2*time.Second)
	insert("b", "default", "2001:db8::1", `{"n":"7","v":"`+long+`y"}`, 4, time.Second, time.Minute-time.Millisecond)
	insert("", "default", "", `{}`, 5, time.Second)
	insert("a", "default", "10.0.0.8", `{}`, 3, -time.Millisecond, time.Minute) // 구간의 바로 앞과 끝
	insert("a", "other", "10.0.0.8", `{"n":7}`, 3, slices.Repeat([]time.Duration{time.Second}, 9)...)

	digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	for _, tt := range []struct {
		by               string
		threshold, limit int
		want             []string // 값|해시|건수
	}{
		{"host", 1, 10, []string{"a||3", "b||2"}},
		{"host", 3, 10, []string{"a||3"}},
		{"host", 4, 10, nil},
		{"host", 1, 1, []string{"a||3"}},
		{"src_ip", 1, 10, []string{"10.0.0.8||3", "2001:db8::1||2"}},
		{"dst_ip", 1, 10, nil},
		{"severity", 1, 10, []string{"3||3", "4||2", "5||1"}},
		{"attributes.n", 1, 10, []string{"7||5"}}, // 검색처럼 수와 문자열을 같은 값으로 본다.
		{"attributes.none", 1, 10, nil},
		{"attributes.v", 1, 10, []string{long[:1024] + "|" + digest(long+"x") + "|3", long[:1024] + "|" + digest(long+"y") + "|2"}},
		{"", 6, 10, []string{"||6"}},
		{"", 7, 10, nil},
	} {
		var got []string
		for _, g := range match(t, ctx, store, "FAILED", tt.by, scope, tt.threshold, tt.limit) {
			got = append(got, fmt.Sprintf("%s|%s|%d", g.Value, g.Digest, g.EventCount))
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%q %d건 이상: %.200q, want %.200q", tt.by, tt.threshold, got, tt.want)
		}
	}
	if got := match(t, ctx, store, "host=none", "", scope, 1, 1); got != nil {
		t.Errorf("맞는 이벤트가 없을 때 %+v", got)
	}

	b := match(t, ctx, store, "host=b", "host", scope, 1, 1)[0]
	if !b.FirstSeen.Equal(base.Add(time.Second)) || !b.LastSeen.Equal(base.Add(time.Minute-time.Millisecond)) ||
		!slices.Equal(b.EventIDs, []string{"00000000-0000-4000-8000-000000060001", "00000000-0000-4000-8000-000000001001"}) {
		t.Errorf("b = %+v", b)
	}

	// 연결 설정이 달라도 대소문자를 무시하고 건수가 맞아야 한다.
	for _, settings := range []clickhouse.Settings{{"use_skip_indexes": 0}, {"group_by_use_nulls": 1}, {"compatibility": "24.8"}} {
		if got := match(t, ctx, storeWith(t, ctx, conn, settings), "failed", "src_ip", scope, 3, 10); len(got) != 1 || got[0].EventCount != 3 {
			t.Errorf("%v: %+v", settings, got)
		}
	}
	if _, err := store.MatchGroups(ctx, nil, &search.Field{Name: "message"}, nil, scope, 1, 1); err == nil {
		t.Error("묶을 수 없는 필드에서 오류가 없다")
	}
	if _, err := store.MatchGroups(ctx, nil, nil, &search.Field{Name: "message"}, scope, 1, 1); err == nil {
		t.Error("서로 다른 값을 셀 수 없는 필드에서 오류가 없다")
	}
}

// 서로 다른 값의 수는 규칙과 검색이 같고, 무작위 이벤트를 하나씩 =로 나눈 결과와 정확히 맞아야 한다.
func TestDistinctCount(t *testing.T) {
	store, conn, ctx := openStore(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed = %d", seed)
	r := rand.New(rand.NewPCG(seed, 0))
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	scope := search.Scope{TenantID: "default", From: base, To: base.Add(time.Minute)}
	long := strings.Repeat("가", 1000)
	// 같은 줄의 값은 =로 같다. 빈 문자열과 nil은 값이 없는 것이다.
	ips := [][]any{{nil}, {"10.0.0.8", "::ffff:10.0.0.8", "::ffff:a00:8"}, {"10.0.0.9"}, {"2001:db8::1", "2001:DB8:0::1"}, {"::a00:8"}}
	names := [][]any{{""}, {"kim"}, {"Kim"}, {"kim "}, {"a\x00b"}, {"a\x00c"}, {long + "1"}, {long + "2"}, {"\xff"}, {"\xfe"}}
	values := [][]any{{`{}`, `{"v":""}`, `{"v":null}`, `{"v":{"x":1}}`}, {`{"v":443}`, `{"v":"443"}`}, {`{"v":"0443"}`}, {`{"v":true}`, `{"v":"true"}`},
		{`{"v":"` + long + `1"}`}, {`{"v":"` + long + `2"}`}, {`{"v":" "}`}}
	severities := [][]any{{}, {uint8(1)}, {uint8(2)}, {uint8(3)}, {uint8(4)}, {uint8(5)}}
	pick := func(classes [][]any) (int, any) {
		class := r.IntN(len(classes))
		for len(classes[class]) == 0 {
			class = r.IntN(len(classes))
		}
		return class, classes[class][r.IntN(len(classes[class]))]
	}

	type counted struct {
		events uint64
		seen   map[string]map[int]bool
	}
	want := map[string]*counted{}
	fields := []string{"src_ip", "username", "attributes.v", "severity"}
	batch, err := conn.PrepareBatch(ctx, "INSERT INTO events (id, tenant_id, timestamp, source_type, host, src_ip, username, attributes, severity)")
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	for i := range 400 {
		host := fmt.Sprintf("h%d", min(r.IntN(60), 49)) // 호스트마다 이벤트가 몇 건뿐이라 값의 수가 제각각이다.
		var class [4]int
		row := []any{fmt.Sprintf("00000000-0000-4000-8000-%012d", i), "default", base.Add(time.Duration(i) * time.Millisecond), "auth", host}
		for f, classes := range [][][]any{ips, names, values, severities} {
			var value any
			class[f], value = pick(classes)
			row = append(row, value)
		}
		for _, key := range []string{host, ""} {
			c := want[key]
			if c == nil {
				c = &counted{seen: map[string]map[int]bool{}}
				want[key] = c
			}
			for f, name := range fields {
				if c.seen[name] == nil {
					c.seen[name] = map[int]bool{}
				}
				if class[f] > 0 {
					c.seen[name][class[f]] = true
				}
			}
			c.events += uint64(i%3 + 1)
		}
		for range i%3 + 1 { // 같은 이벤트가 여러 번 저장돼도 서로 다른 값의 수는 같다.
			if err := batch.Append(row...); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	// 다른 tenant와 기간 밖의 값은 세지 않는다.
	clickhousetest.Exec(t, ctx, conn, `INSERT INTO events (id, tenant_id, timestamp, source_type, host, src_ip, username, attributes, severity)
		SELECT generateUUIDv4(), scope.1, timestamp + INTERVAL scope.2 MINUTE, source_type, host, toIPv6('10.9.9.9'), 'other', '{"v":"other"}', 9
		FROM events ARRAY JOIN [('other', 0), ('default', 1), ('default', -1)] AS scope`)

	for _, s := range []*Store{store, storeWith(t, ctx, conn, clickhouse.Settings{"count_distinct_implementation": "uniq"}),
		storeWith(t, ctx, conn, clickhouse.Settings{"group_by_use_nulls": 1}), storeWith(t, ctx, conn, clickhouse.Settings{"max_threads": 1})} {
		for _, name := range fields {
			for _, threshold := range []int{1, 2, 3} {
				groups := matchDistinct(t, ctx, s, "", "host", name, scope, threshold, 100)
				expected := 0
				for key, c := range want {
					if key != "" && len(c.seen[name]) >= threshold {
						expected++
					}
				}
				if len(groups) != expected {
					t.Errorf("%s %d개 이상: 그룹 %d개, want %d", name, threshold, len(groups), expected)
				}
				last := ^uint64(0)
				for _, g := range groups {
					c := want[g.Value]
					if g.DistinctCount != uint64(len(c.seen[name])) || g.EventCount != c.events || g.DistinctCount > last {
						t.Errorf("%s의 %s = %d개, 이벤트 %d건, want %d개, %d건", g.Value, name, g.DistinctCount, g.EventCount, len(c.seen[name]), c.events)
					}
					last = g.DistinctCount
				}
			}
			whole := matchDistinct(t, ctx, s, "", "", name, scope, 1, 1)
			if len(whole) != 1 || whole[0].DistinctCount != uint64(len(want[""].seen[name])) || whole[0].EventCount != want[""].events {
				t.Errorf("전체 %s = %+v", name, whole)
			}
			single, err := s.Search(ctx, mustParse(t, "| stats dc("+name+")"), scope, search.Page{Size: 1})
			if err != nil || single.Distinct != uint64(len(want[""].seen[name])) || single.Total != want[""].events {
				t.Errorf("stats dc(%s) = %d, 전체 %d, %v", name, single.Distinct, single.Total, err)
			}
			res, err := s.Search(ctx, mustParse(t, "| stats dc("+name+") by host"), scope, search.Page{Size: 100})
			if err != nil || len(res.Groups) != len(want)-1 || res.Total != want[""].events {
				t.Errorf("stats dc(%s) by host: 그룹 %d개, 전체 %d, %v", name, len(res.Groups), res.Total, err)
			}
			for _, g := range res.Groups { // 값이 하나도 없는 그룹은 0이다.
				if g.Count != uint64(len(want[g.Key.(string)].seen[name])) {
					t.Errorf("stats dc(%s) by host: %v = %d", name, g.Key, g.Count)
				}
			}
			// 서로 다른 값의 수는 =로 하나씩 묶은 그룹의 수와 같다.
			if by := match(t, ctx, s, "", name, scope, 1, 100); len(by) != len(want[""].seen[name]) {
				t.Errorf("%s로 묶은 그룹 %d개", name, len(by))
			}
		}
	}
}

// 근거는 저장 순서와 관계없이 최근 이벤트 100개이고, 많은 이벤트와 그룹도 검색과 같은 메모리 상한 안에서 센다.
func TestMatchGroupsEvidence(t *testing.T) {
	_, conn, ctx := openStore(t)
	const events = 200_000
	base := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	// 시각은 1ms마다 하나이고 저장 순서는 섞여 있다. 마지막 이벤트는 두 번 저장된다.
	clickhousetest.Exec(t, ctx, conn, fmt.Sprintf(`INSERT INTO events (id, tenant_id, timestamp, source_type, host, username)
		SELECT toUUID('00000000-0000-4000-8000-' || leftPad(toString(n), 12, '0')), 'default', fromUnixTimestamp64Milli(%d + n), ['a', 'b'][n %% 2 + 1], 'h', 'user' || toString(n)
		FROM (SELECT number * 7919 %% %d AS n FROM numbers(%[2]d) UNION ALL SELECT %[2]d - 1)`, base.UnixMilli(), events))
	scope := search.Scope{TenantID: "default", From: base, To: base.Add(time.Hour)}
	tagged := storeWith(t, ctx, conn, clickhouse.Settings{"log_comment": "groups"})

	got := match(t, ctx, tagged, "host=h", "host", scope, 1, 10)
	if len(got) != 1 || got[0].EventCount != events+1 || !got[0].LastSeen.Equal(base.Add((events-1)*time.Millisecond)) {
		t.Fatalf("%+v", got)
	}
	var want []string
	for n := events - 1; n > events-100; n-- { // 두 번 저장된 이벤트가 한 자리를 더 쓴다.
		want = append(want, fmt.Sprintf("00000000-0000-4000-8000-%012d", n))
	}
	if !slices.Equal(got[0].EventIDs, want) {
		t.Errorf("근거 %d개: %v", len(got[0].EventIDs), got[0].EventIDs)
	}
	if got := match(t, ctx, tagged, "host=h", "username", scope, 1, 1001); len(got) != 1001 || got[0].Value != "user199999" || got[0].EventCount != 2 {
		t.Errorf("그룹 %d개", len(got))
	}
	clickhousetest.Exec(t, ctx, conn, "SYSTEM FLUSH LOGS query_log")
	var queries, memory uint64
	if err := conn.QueryRow(ctx, `SELECT count(), max(memory_usage) FROM system.query_log WHERE type = 'QueryFinish'
		AND current_database = currentDatabase() AND log_comment = 'groups' AND Settings['max_execution_time'] = ? AND Settings['max_memory_usage'] = ?`,
		fmt.Sprint(maxSearchSeconds), fmt.Sprint(maxSearchMemory)).Scan(&queries, &memory); err != nil || queries != 2 {
		t.Errorf("상한이 적용된 쿼리 = %d, %v", queries, err)
	}
	t.Logf("최대 메모리 %d MiB", memory>>20)
}

func TestMatchGroupsErrors(t *testing.T) {
	conn := clickhousetest.Open(t)
	// 상한의 세 배인 배열을 만든다.
	clickhousetest.Exec(t, t.Context(), conn, `CREATE VIEW events AS SELECT 'default' AS tenant_id, now64(3, 'UTC') AS timestamp,
		generateUUIDv4() AS id, toString(length(range(toUInt64(100000000 + number)))) AS action FROM numbers(1)`)
	field := search.Field{Name: "action"}
	for _, by := range [][2]*search.Field{{&field, nil}, {nil, &field}} {
		if _, err := New(conn).MatchGroups(t.Context(), nil, by[0], by[1], recent(), 1, 1); !errors.Is(err, ErrMemoryLimit) {
			t.Errorf("err = %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := New(conn).MatchGroups(ctx, nil, &field, nil, recent(), 1, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
