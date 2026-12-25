package detection

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/search"
)

func spec() metastore.RuleSpec {
	return metastore.RuleSpec{
		Name: "r", Description: "d", Enabled: true, Query: "action=failure", WindowSeconds: 300, Threshold: 5,
		GroupBy: "src_ip", Severity: 4, CooldownSeconds: 600, ScheduleSeconds: 15,
	}
}

func TestValidate(t *testing.T) {
	for _, tt := range []struct {
		change func(*metastore.RuleSpec)
		field  string // 비어 있으면 올바른 규칙이다.
	}{
		{func(*metastore.RuleSpec) {}, ""},
		{func(r *metastore.RuleSpec) { r.GroupBy = "" }, ""},
		{func(r *metastore.RuleSpec) { r.GroupBy = "attributes.http.status" }, ""},
		{func(r *metastore.RuleSpec) { r.WindowSeconds, r.ScheduleSeconds = 90, 15 }, ""},
		{func(r *metastore.RuleSpec) { r.CooldownSeconds = r.WindowSeconds }, ""},
		{func(r *metastore.RuleSpec) {
			r.WindowSeconds, r.ScheduleSeconds, r.CooldownSeconds = 86400, 43170, 86400
		}, ""},
		{func(r *metastore.RuleSpec) { r.WindowSeconds, r.CooldownSeconds = 86400, 30*86400 }, ""},
		{func(r *metastore.RuleSpec) { r.Name = "" }, "name"},
		{func(r *metastore.RuleSpec) { r.Query = "" }, "query"},
		{func(r *metastore.RuleSpec) { r.Query = " " }, "query"},
		{func(r *metastore.RuleSpec) { r.Query = "action=failure | stats count" }, "query"},
		{func(r *metastore.RuleSpec) { r.Query = "secret-value=1" }, "query"},
		{func(r *metastore.RuleSpec) { r.GroupBy = "message" }, "group_by"},
		{func(r *metastore.RuleSpec) { r.GroupBy = "secret-value" }, "group_by"},
		{func(r *metastore.RuleSpec) { r.DistinctField = "username" }, ""},
		{func(r *metastore.RuleSpec) { r.GroupBy, r.DistinctField = "", "src_ip" }, ""},
		{func(r *metastore.RuleSpec) { r.GroupBy, r.DistinctField = "attributes.a", "attributes.b" }, ""},
		{func(r *metastore.RuleSpec) { r.DistinctField, r.Threshold = "severity", 5 }, ""},
		{func(r *metastore.RuleSpec) { r.DistinctField, r.Threshold = "severity", 6 }, "threshold"},
		{func(r *metastore.RuleSpec) { r.DistinctField = r.GroupBy }, "distinct_field"},
		{func(r *metastore.RuleSpec) { r.DistinctField = "message" }, "distinct_field"},
		{func(r *metastore.RuleSpec) { r.DistinctField = "dc(username)" }, "distinct_field"},
		{func(r *metastore.RuleSpec) { r.DistinctField = "secret-value" }, "distinct_field"},
		{func(r *metastore.RuleSpec) { r.WindowSeconds = 89 }, "window_seconds"},
		{func(r *metastore.RuleSpec) { r.CooldownSeconds = r.WindowSeconds - 1 }, "cooldown_seconds"},
		{func(r *metastore.RuleSpec) { r.WindowSeconds, r.CooldownSeconds = 86401, 86401 }, "window_seconds"},
		{func(r *metastore.RuleSpec) { r.CooldownSeconds = 30*86400 + 1 }, "cooldown_seconds"},
		{func(r *metastore.RuleSpec) { r.Threshold = 0 }, "threshold"},
		{func(r *metastore.RuleSpec) { r.Severity = 6 }, "severity"},
	} {
		s := spec()
		tt.change(&s)
		problems := Validate(s)
		if tt.field == "" && len(problems) != 0 || tt.field != "" && (len(problems) != 1 || problems[0].Field != tt.field) ||
			strings.Contains(fmt.Sprint(problems), "secret-value") {
			t.Errorf("%+v: %+v, want %q", s, problems, tt.field)
		}
	}
	// 가장 큰 값에서도 계산이 넘치지 않는다.
	huge := spec()
	huge.WindowSeconds, huge.ScheduleSeconds, huge.CooldownSeconds = 1<<31-1, 1<<31-1, 1<<31-1
	if got := Validate(huge); len(got) != 3 {
		t.Errorf("가장 큰 값 = %+v", got)
	}
	huge.WindowSeconds, huge.CooldownSeconds = 300, 600
	if got := Validate(huge); len(got) != 2 || got[0].Field != "schedule_seconds" || got[1].Field != "window_seconds" {
		t.Errorf("가장 긴 간격 = %+v", got)
	}
	bad := spec()
	bad.Query, bad.GroupBy, bad.Severity = "host=a (", "tags", 0
	if got := Validate(bad); len(got) != 3 || got[1].Field != "query" || got[1].Position != 8 {
		t.Errorf("여러 오류 = %+v", got)
	}
}

// group_key는 그룹의 이벤트를 다시 찾는 검색 조건이어야 하고, 저장할 수 없는 값도 서로 다른 key가 되어야 한다.
func TestGroupKey(t *testing.T) {
	seen := map[string]string{}
	describe := func(name string, g eventstore.MatchedGroup) (key string) {
		t.Helper()
		field, err := search.ParseGroupField(name)
		if err != nil {
			t.Fatal(err)
		}
		key, label := describeGroup(name, &field, g)
		for _, text := range []string{key, label} {
			if text == "" || len(text) > maxGroupKeyBytes || !utf8.ValidString(text) || strings.Contains(text, "\x00") {
				t.Errorf("%s %.40q: 저장할 수 없는 %.80q", name, g.Value, text)
			}
		}
		id := name + "|" + g.Value + "|" + g.Digest
		if other, ok := seen[key]; ok {
			t.Errorf("%.80q와 %.80q의 key가 같다", id, other)
		}
		seen[key] = id
		return key
	}

	for name, values := range map[string][]string{
		"username":               {"kim", "a b", `a"b`, `a\b`, `a\"b`, `\`, "AND", "10.0.0.8", "줄\n바꿈", "sha256:x", `x" host="y`, strings.Repeat("u", 1024)},
		"host":                   {"kim"},
		"src_ip":                 {"10.0.0.8", "2001:db8::1"},
		"dst_ip":                 {"10.0.0.8"},
		"severity":               {"3"},
		"attributes.http.status": {"404", "[1,2]", "true"},
	} {
		for _, value := range values {
			key := describe(name, eventstore.MatchedGroup{Value: value})
			filter, err := search.ParseFilter(key)
			if err != nil || len(filter) != 1 || filter[0].Op != search.OpEqual || fmt.Sprint(filter[0].Value) != value {
				t.Errorf("%.80q를 다시 검색하면 %+v, %v", key, filter, err)
			}
		}
	}

	nul := "a\x00b"
	for _, g := range []eventstore.MatchedGroup{
		{Value: nul}, {Value: "a\x00c"}, {Value: "a\uFFFDb"}, {Value: "a\xff"}, {Value: "a\xfe"},
		{Value: strings.Repeat(`"`, 1024)}, {Value: strings.Repeat(`"`, 1023) + `\`}, // 이스케이프하면 2,048바이트를 넘는다.
		{Value: strings.Repeat("가", 341) + "\xea", Digest: strings.Repeat("0", 64)}, {Value: strings.Repeat("가", 341) + "\xea", Digest: strings.Repeat("1", 64)},
	} {
		describe("username", g)
	}
	// 읽을 수 있는 값이 해시로 바꾼 key를 흉내 낼 수 없다.
	key := describe("process_name", eventstore.MatchedGroup{Value: nul})
	describe("process_name", eventstore.MatchedGroup{Value: key})
}

type fakeEvents func(ctx context.Context) ([]eventstore.MatchedGroup, error)

func (f fakeEvents) MatchGroups(ctx context.Context, _ []search.Condition, _, _ *search.Field, _ search.Scope, _, _ int) ([]eventstore.MatchedGroup, error) {
	return f(ctx)
}

type fakeRules func(ctx context.Context, result metastore.Result) error

func (f fakeRules) CompleteRule(ctx context.Context, _ metastore.Claim, result metastore.Result) error {
	return f(ctx, result)
}

// 평가나 기록이 어떻게 끝나도 실행 결과를 남겨 lease를 풀어야 한다.
func TestExecute(t *testing.T) {
	good := metastore.Result{Detections: []metastore.Detection{{GroupKey: "src_ip=10.0.0.8", Title: "r: src_ip=10.0.0.8", Summary: "d", EventCount: 5}}}
	found := func(context.Context) ([]eventstore.MatchedGroup, error) {
		return []eventstore.MatchedGroup{{Value: "10.0.0.8", EventCount: 5}}, nil
	}
	fail := func(err error) fakeEvents {
		return func(context.Context) ([]eventstore.MatchedGroup, error) {
			return nil, fmt.Errorf("match groups: %w", err)
		}
	}
	wait := func(ctx context.Context) ([]eventstore.MatchedGroup, error) { <-ctx.Done(); return nil, ctx.Err() }
	refused := errors.New("sqlstate:22021")
	for _, tt := range []struct {
		name    string
		events  fakeEvents
		query   string
		cancel  bool
		refuse  error // 첫 번째 기록의 오류
		want    []metastore.Result
		evalErr bool
		err     error
	}{
		{"성공", found, "", false, nil, []metastore.Result{good}, false, nil},
		{"DB 오류", fail(errors.New("clickhouse:47")), "", false, nil, []metastore.Result{{ErrorCode: "clickhouse:47"}}, true, nil},
		{"메모리", fail(eventstore.ErrMemoryLimit), "", false, nil, []metastore.Result{{ErrorCode: "memory_limit"}}, true, eventstore.ErrMemoryLimit},
		{"서버의 시간 초과", fail(eventstore.ErrTimeout), "", false, nil, []metastore.Result{{ErrorCode: "timeout"}}, true, eventstore.ErrTimeout},
		{"시간 초과", wait, "", false, nil, []metastore.Result{{ErrorCode: "timeout"}}, true, context.DeadlineExceeded},
		{"취소", wait, "", true, nil, []metastore.Result{{ErrorCode: "canceled"}}, true, context.Canceled},
		{"해석할 수 없는 규칙", found, "secret-value=1", false, nil, []metastore.Result{{ErrorCode: "invalid_rule"}}, true, ErrInvalidRule},
		{"기록 거부", found, "", false, refused, []metastore.Result{good, {ErrorCode: "record_failed"}}, false, refused},
		{"기록 시간 초과", found, "", false, context.DeadlineExceeded, []metastore.Result{good, {ErrorCode: "record_failed"}}, false, context.DeadlineExceeded},
		{"lease를 잃음", found, "", false, metastore.ErrLeaseLost, []metastore.Result{good}, false, metastore.ErrLeaseLost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tt.cancel {
					time.AfterFunc(time.Second, cancel)
				}
				var got []metastore.Result
				rules := fakeRules(func(ctx context.Context, result metastore.Result) error {
					want := completeTimeout
					if len(got) == 1 {
						want = failureTimeout
					}
					if deadline, ok := ctx.Deadline(); ctx.Err() != nil || !ok || time.Until(deadline) != want {
						t.Errorf("기록의 ctx: %v, %v", ctx.Err(), deadline)
					}
					got = append(got, result)
					if len(got) == 1 {
						if tt.refuse == context.DeadlineExceeded {
							<-ctx.Done()
						}
						return tt.refuse
					}
					return nil
				})
				claim := metastore.Claim{Rule: metastore.Rule{ID: "id", RuleSpec: spec()}, StartedAt: time.Now()}
				if tt.query != "" {
					claim.Query = tt.query
				}
				var logs bytes.Buffer
				start := time.Now()
				_, err := Execute(ctx, slog.New(slog.NewTextHandler(&logs, nil)), tt.events, rules, claim)
				if elapsed := time.Since(start); elapsed > EvaluateTimeout+completeTimeout {
					t.Errorf("%s 걸렸다", elapsed)
				}
				for i := range got { // 시각은 다른 테스트에서 확인한다.
					for j := range got[i].Detections {
						got[i].Detections[j].FirstSeen, got[i].Detections[j].LastSeen = time.Time{}, time.Time{}
					}
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("기록 = %+v, want %+v", got, tt.want)
				}
				var evaluation *EvaluationError
				if errors.As(err, &evaluation) != tt.evalErr || (err != nil) != (tt.evalErr || tt.err != nil) || tt.err != nil && !errors.Is(err, tt.err) {
					t.Errorf("err = %v", err)
				}
				if (logs.Len() > 0) != (err != nil) || strings.Contains(logs.String(), "secret-value") {
					t.Errorf("로그 = %s", logs.String())
				}
			})
		})
	}
	if Lease <= EvaluateTimeout+completeTimeout+failureTimeout {
		t.Error("lease가 평가와 기록보다 짧다")
	}
}

// 설명이 상한까지 길어도 서로 다른 값의 수가 남고 저장할 수 있어야 한다.
func TestDistinctSummary(t *testing.T) {
	rule := metastore.Rule{RuleSpec: spec()}
	group := eventstore.MatchedGroup{EventCount: 9, DistinctCount: 7}
	rule.Description = strings.Repeat("가", 1365) + "a" // 4,096바이트
	if got := summarize(rule, group); got != rule.Description {
		t.Errorf("이벤트 수로 세는 규칙 = %.80q", got)
	}
	rule.DistinctField = "username"
	const reason = "서로 다른 username 7개 (임계치 5개)."
	for _, description := range []string{"", "d", rule.Description, strings.Repeat("a", 4096)} {
		rule.Description = description
		got := summarize(rule, group)
		if !strings.HasPrefix(got, reason) || len(got) > maxSummaryBytes || !utf8.ValidString(got) || strings.HasSuffix(got, "…") != (len(description) > 4000) {
			t.Errorf("%d바이트의 설명 = %d바이트 %.80q", len(description), len(got), got)
		}
	}
	rule.Description = ""
	if got := summarize(rule, group); got != reason {
		t.Errorf("설명이 없을 때 = %q", got)
	}
	rule.DistinctField = "secret-value"
	if _, err := Evaluate(t.Context(), nil, rule, time.Now()); !errors.Is(err, ErrInvalidRule) {
		t.Errorf("err = %v", err)
	}
}

func TestEvaluateTruncates(t *testing.T) {
	groups := make([]eventstore.MatchedGroup, MaxGroups+1)
	for i := range groups {
		groups[i] = eventstore.MatchedGroup{Value: fmt.Sprintf("10.0.%d.%d", i/250, i%250), EventCount: 5}
	}
	for _, n := range []int{MaxGroups, MaxGroups + 1} {
		var logs bytes.Buffer
		res, err := Execute(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)),
			fakeEvents(func(context.Context) ([]eventstore.MatchedGroup, error) { return groups[:n], nil }),
			fakeRules(func(context.Context, metastore.Result) error { return nil }),
			metastore.Claim{Rule: metastore.Rule{RuleSpec: spec()}, StartedAt: time.Now()})
		over := n > MaxGroups
		if err != nil || len(res.Detections) != MaxGroups || res.Truncated != over || strings.Contains(logs.String(), "too many groups") != over {
			t.Errorf("%d개: %d개, %v, %v\n%s", n, len(res.Detections), res.Truncated, err, logs.String())
		}
	}
}
