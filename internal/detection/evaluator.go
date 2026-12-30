// Package detection은 탐지 규칙을 검증하고 평가한다. Preview, 수동 실행, worker가 같은 평가를 쓴다.
package detection

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/search"
)

const (
	// MaxGroups는 한 번의 평가에서 다루는 그룹 수다.
	MaxGroups = 1000

	// 평가는 실행 간격마다 window 전체를 다시 읽는다.
	maxWindow = 24 * time.Hour
	// 실행 간격은 schedule에 평가와 대기 시간을 더한 만큼이다. 그 여유를 scheduleSlack으로 잡는다.
	// window가 간격의 두 배면 실행이 한 번 실패해도 놓치는 이벤트가 없고, window의 절반 안에 몰린 이벤트는 한 구간에 함께 들어간다.
	scheduleSlack = 30 * time.Second
	maxSchedule   = maxWindow/2 - scheduleSlack
	// 이보다 오래 억제하면 Alert의 근거 이벤트가 먼저 지워진다.
	maxCooldown = event.Retention

	maxSeverity = 5

	maxGroupKeyBytes = 2048 // metastore의 상한과 같다.
	maxPreviewBytes  = 200
	maxSummaryBytes  = 4096 // metastore의 상한과 같다.
)

// ErrInvalidRule은 저장된 규칙을 해석할 수 없다는 뜻이다. API를 거치지 않고 바뀐 규칙에서만 나온다.
var ErrInvalidRule = errors.New("invalid_rule")

// EventStore는 평가가 쓰는 이벤트 저장소다. 계약은 eventstore.Store를 따른다.
type EventStore interface {
	MatchGroups(ctx context.Context, filter []search.Condition, by, distinct *search.Field, scope search.Scope, threshold, limit int) ([]eventstore.MatchedGroup, error)
}

// Problem은 규칙의 필드 하나에서 발견한 오류다. 입력값은 담지 않는다.
type Problem struct {
	Field    string `json:"field"`
	Message  string `json:"message"`
	Position int    `json:"position,omitempty"` // query의 문법 오류에서만, 1부터 세는 문자 위치
}

// Validate는 규칙을 저장하고 평가할 수 있는지 확인한다. 문제가 없으면 빈 값이다.
func Validate(spec metastore.RuleSpec) []Problem {
	var problems []Problem
	bad := map[string]bool{}
	add := func(p Problem) {
		if !bad[p.Field] { // 필드마다 먼저 발견한 것 하나만 알린다.
			bad[p.Field] = true
			problems = append(problems, p)
		}
	}
	var invalid event.ValidationError
	if errors.As(spec.Validate(), &invalid) {
		for _, e := range invalid {
			add(Problem{Field: e.Field, Message: e.Message})
		}
	}
	var syntax *search.SyntaxError
	if filter, err := search.ParseFilter(spec.Query); errors.As(err, &syntax) {
		add(Problem{"query", syntax.Message, syntax.Position})
	} else if len(filter) == 0 {
		add(Problem{Field: "query", Message: "must have at least one condition"})
	}
	if spec.GroupBy != "" {
		if _, err := search.ParseGroupField(spec.GroupBy); err != nil {
			add(Problem{Field: "group_by", Message: err.Error()})
		}
	}
	if spec.DistinctField != "" {
		if _, err := search.ParseGroupField(spec.DistinctField); err != nil {
			add(Problem{Field: "distinct_field", Message: err.Error()})
		} else if spec.DistinctField == spec.GroupBy {
			add(Problem{Field: "distinct_field", Message: "must differ from group_by, or every group has exactly one value"})
		} else if spec.DistinctField == "severity" && spec.Threshold > maxSeverity {
			add(Problem{Field: "threshold", Message: fmt.Sprintf("must be at most %d, because severity has no more distinct values", maxSeverity)})
		}
	}
	for _, f := range []struct {
		name  string
		value int32
		max   time.Duration
	}{
		{"window_seconds", spec.WindowSeconds, maxWindow}, {"cooldown_seconds", spec.CooldownSeconds, maxCooldown},
		{"schedule_seconds", spec.ScheduleSeconds, maxSchedule},
	} {
		if limit := int32(f.max / time.Second); f.value > limit {
			add(Problem{Field: f.name, Message: fmt.Sprintf("must be at most %d", limit)})
		}
	}
	window := time.Duration(spec.WindowSeconds) * time.Second
	if window < 2*(time.Duration(spec.ScheduleSeconds)*time.Second+scheduleSlack) {
		add(Problem{Field: "window_seconds", Message: fmt.Sprintf(
			"must be at least 2 * (schedule_seconds + %d), or events between runs can be missed", scheduleSlack/time.Second)})
	}
	if spec.CooldownSeconds < spec.WindowSeconds {
		add(Problem{Field: "cooldown_seconds", Message: "must not be less than window_seconds, or the same events raise alerts again"})
	}
	return problems
}

// Evaluation은 [From, To)의 이벤트로 규칙을 평가한 결과다.
type Evaluation struct {
	From, To   time.Time
	Detections []metastore.Detection // 건수가 많은 순
	Truncated  bool                  // 임계치를 넘은 그룹이 MaxGroups보다 많아 나머지를 뺐다.
}

// Evaluate는 at에서 끝나는 window의 이벤트로 규칙을 평가한다. 아무것도 저장하지 않는다.
func Evaluate(ctx context.Context, events EventStore, rule metastore.Rule, at time.Time) (Evaluation, error) {
	at = at.UTC().Truncate(time.Millisecond) // 이벤트를 저장하는 정밀도
	res := Evaluation{From: at.Add(-time.Duration(rule.WindowSeconds) * time.Second), To: at}
	filter, err := search.ParseFilter(rule.Query)
	if err != nil {
		return res, ErrInvalidRule
	}
	by, err := optionalField(rule.GroupBy)
	if err != nil {
		return res, ErrInvalidRule
	}
	distinct, err := optionalField(rule.DistinctField)
	if err != nil {
		return res, ErrInvalidRule
	}
	scope := search.Scope{TenantID: event.DefaultTenant, From: res.From, To: res.To}
	groups, err := events.MatchGroups(ctx, filter, by, distinct, scope, int(rule.Threshold), MaxGroups+1)
	if err != nil {
		return res, err
	}
	if len(groups) > MaxGroups {
		groups, res.Truncated = groups[:MaxGroups], true
	}
	for _, g := range groups {
		key, label := describeGroup(rule.GroupBy, by, g)
		title := rule.Name
		if label != "" {
			title += ": " + label
		}
		res.Detections = append(res.Detections, metastore.Detection{
			// title은 억제 구간에서 갱신되지 않으므로 건수를 넣지 않는다. summary는 event_count와 함께 갱신된다.
			GroupKey: key, Title: title, Summary: summarize(rule, g), DistinctCount: int64(g.DistinctCount),
			FirstSeen: g.FirstSeen.UTC(), LastSeen: g.LastSeen.UTC(), EventCount: int64(g.EventCount), EvidenceEventIDs: g.EventIDs,
		})
	}
	return res, nil
}

// optionalField는 name이 비어 있으면 nil이다.
func optionalField(name string) (*search.Field, error) {
	if name == "" {
		return nil, nil
	}
	field, err := search.ParseGroupField(name)
	return &field, err
}

// summarize는 규칙의 설명이다. 서로 다른 값을 세는 규칙이면 event_count만 보고는 탐지한 이유를 알 수 없어 그 수를 앞에 적는다.
func summarize(rule metastore.Rule, g eventstore.MatchedGroup) string {
	if rule.DistinctField == "" {
		return rule.Description
	}
	summary := strings.TrimSpace(fmt.Sprintf("서로 다른 %s %d개 (임계치 %d개). %s", rule.DistinctField, g.DistinctCount, rule.Threshold, rule.Description))
	if len(summary) > maxSummaryBytes { // 설명이 이미 상한까지 길 수 있다. 넘으면 실행 결과 전체를 저장하지 못한다.
		summary = strings.ToValidUTF8(summary[:maxSummaryBytes-len("…")], "") + "…"
	}
	return summary
}

// ParseGroupKey는 검색식의 조건 하나(src_ip=10.0.0.8, username=kim)를 그 그룹에 저장되는 key로 바꾼다.
// 오류에는 입력값이 없다.
func ParseGroupKey(condition string) (string, error) {
	errOne := errors.New("must be exactly one condition written as field=value, such as src_ip=203.0.113.5")
	filter, err := search.ParseFilter(condition)
	if syntax := (*search.SyntaxError)(nil); errors.As(err, &syntax) {
		return "", errors.New(syntax.Message)
	}
	if err != nil || len(filter) != 1 || filter[0].Op != search.OpEqual {
		return "", errOne
	}
	if value := filter[0].Value; value == "" || value == (netip.Addr{}) {
		return "", errors.New("the value must not be empty, because events without a value are not grouped")
	}
	name := filter[0].Field.Name
	if path := filter[0].Field.Path; path != "" {
		name += "." + path
	}
	by, err := search.ParseGroupField(name)
	if err != nil {
		return "", errors.New("this field cannot be used to group events")
	}
	g := eventstore.MatchedGroup{Value: fmt.Sprint(filter[0].Value)} // string, uint8, netip.Addr 중 하나다.
	if len(g.Value) > eventstore.MaxGroupValueBytes {                // eventstore가 해시로 구분하는 길이다.
		g.Digest = digestOf(g.Value)
	}
	key, _ := describeGroup(name, &by, g)
	return key, nil
}

func digestOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// describeGroup은 그룹의 key와 사람이 읽을 이름을 만든다.
//
// key는 그룹의 이벤트를 다시 찾는 검색 조건이다(src_ip=10.0.0.8, username="kim"). 저장할 수 없는 값은
// 전체 값의 해시로 바꾼다(username sha256:...). 이 형식은 검색 조건이 아니어서 다른 key와 겹치지 않는다.
func describeGroup(name string, by *search.Field, g eventstore.MatchedGroup) (key, label string) {
	if by == nil {
		return "", ""
	}
	switch by.Name {
	case "src_ip", "dst_ip", "severity":
		key = name + "=" + g.Value
		return key, key
	}
	key = name + `="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(g.Value) + `"`
	if g.Digest == "" && len(key) <= maxGroupKeyBytes && utf8.ValidString(key) && !strings.Contains(key, "\x00") {
		return key, key
	}
	digest := g.Digest
	if digest == "" {
		digest = digestOf(g.Value)
	}
	preview := strings.ToValidUTF8(g.Value[:min(len(g.Value), maxPreviewBytes)], "\uFFFD")
	return name + " sha256:" + digest, name + "=" + strings.ReplaceAll(preview, "\x00", "\uFFFD") + "…"
}
