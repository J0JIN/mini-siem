package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"minisiem/internal/metastore"
)

// expectDoc은 응답을 openapi.json의 형식과 견준 뒤 읽는다.
func expectDoc[T any](t *testing.T, handler http.Handler, method, path, body string, status int) (got T) {
	t.Helper()
	doc, ops := readOpenAPI(t)
	name := "/api/v1/alerts"
	if id, action, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/"); strings.HasPrefix(path, "/") && id != "" {
		name += strings.TrimSuffix("/{id}/"+action, "/")
	}
	rec := callAlerts(handler, method, path, body)
	if err := doc.checkResponse(ops[method+" "+name], rec); err != nil || rec.Code != status {
		t.Fatalf("%s %s %s = %d %.600s, want %d, %v", method, path, body, rec.Code, rec.Body, status, err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

type conflict struct {
	Code    string
	Details struct {
		Alert  alertResponse
		Groups []metastore.AlertGroup
	}
}

// racingStore는 Alert를 읽은 바로 뒤에 after를 부른다.
type racingStore struct {
	*metastore.Store
	after func()
}

func (s racingStore) GetAlert(ctx context.Context, id string) (metastore.Alert, error) {
	alert, err := s.Store.GetAlert(ctx, id)
	s.after()
	return alert, err
}

// 규칙을 켜고, 실행하고, 그룹을 더 넣고, 닫는 데까지 API로만 한다.
func TestSingleAlertAPI(t *testing.T) {
	env := openRulesAPI(t)
	id := env.create(t, fields{"threshold": 1, "single_alert": true})
	if rule := call[ruleResponse](t, env, "GET", "/"+id, "", 200); !rule.SingleAlert {
		t.Errorf("규칙 = %+v", rule)
	}
	env.ingest(t, fields{"src_ip": "10.0.0.1"}, fields{"src_ip": "10.0.0.2"}, fields{"src_ip": "10.0.0.2"})
	// 미리보기는 걸린 그룹을 모두 보인다.
	if res := call[evaluationResponse](t, env, "POST", "/"+id+"/preview", "", 200); !slices.Equal(keys(res), []string{"src_ip=10.0.0.2 2", "src_ip=10.0.0.1 1"}) {
		t.Errorf("미리보기 = %v", keys(res))
	}
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	page := expectDoc[alertPage](t, env, "GET", "", "", 200)
	if len(page.Items) != 1 || page.Items[0].GroupCount != 2 || page.Items[0].Title != "반복 로그인 실패: src_ip 2개" || page.Items[0].EventCount != 3 {
		t.Fatalf("목록 = %+v", page.Items)
	}
	path := "/" + page.Items[0].ID
	detail := expectDoc[alertDetailResponse](t, env, "GET", path, "", 200)
	if len(detail.Groups) != 2 || detail.Groups[0].GroupKey != "src_ip=10.0.0.1" || detail.Groups[1].EventCount != 2 || detail.Groups[0].AddedAt.Location() != time.UTC ||
		len(detail.Evidence.Events) != 3 || !reflect.DeepEqual(detail.alertResponse, page.Items[0]) {
		t.Errorf("상세 = %+v", detail)
	}
	if body := callAlerts(env, "GET", path, "").Body.String(); !strings.Contains(body, `"distinct_count":0,"added_at":"`) {
		t.Errorf("상세 = %s", body)
	}

	// 상세가 Alert를 읽은 뒤 그룹이 더해져도 그 Alert의 수만큼만 보인다. 아니면 보지 못한 그룹까지 센 것처럼 보인다.
	racing := newHandler(slog.New(slog.DiscardHandler), nil, nil, env.events, env.events, racingStore{env.rules, func() {
		env.ingest(t, fields{"src_ip": "10.0.0.3"})
		call[any](t, env, "POST", "/"+id+"/run", "", 200)
	}})
	if got := expectDoc[alertDetailResponse](t, racing, "GET", path, "", 200); got.GroupCount != 2 || !reflect.DeepEqual(got.Groups, detail.Groups) {
		t.Errorf("읽는 사이 더해졌을 때 = %d개, %+v", got.GroupCount, got.Groups)
	}
	got := expectDoc[conflict](t, env, "PATCH", path+"/status", `{"status":"closed","group_count":2}`, 409)
	now := expectDoc[alertDetailResponse](t, env, "GET", path, "", 200)
	if got.Code != "groups_changed" || got.Details.Alert.GroupCount != 3 || !reflect.DeepEqual(got.Details.Alert, now.alertResponse) ||
		!reflect.DeepEqual(got.Details.Groups, now.Groups[:1]) || got.Details.Groups[0].GroupKey != "src_ip=10.0.0.3" || now.Status != "open" {
		t.Errorf("409 = %+v", got)
	}
	for body, code := range map[string]string{
		`{"status":"closed"}`: "invalid_group_count", `{"status":"investigating","group_count":4}`: "invalid_group_count",
		`{"status":"closed","group_count":0}`: "invalid_group_count", `{"status":"closed","group_count":null}`: "invalid_group_count",
		`{"status":"closed","group_count":"3"}`: "invalid_group_count", `{"status":"closed","group_count":2147483648}`: "invalid_group_count",
		`{"status":"closed","group_count":3,"x":1}`: "invalid_request",
	} {
		if got := expectDoc[errorBody](t, env, "PATCH", path+"/status", body, 400); got.Code != code || code == "invalid_group_count" && !strings.Contains(fmt.Sprint(got.Details), "field:group_count") {
			t.Errorf("%s = %+v", body, got)
		}
	}
	if got := expectDoc[errorBody](t, env, "PATCH", path+"/status", `{"status":"open"}`, 409); got.Code != "invalid_transition" {
		t.Errorf("open으로 = %+v", got)
	}

	newGroups := func() int64 {
		t.Helper()
		var body struct {
			Alerts struct {
				N *int64 `json:"investigating_new_groups"`
			}
		}
		if err := json.Unmarshal(getDashboard(env, dashboardQuery).Body.Bytes(), &body); err != nil || body.Alerts.N == nil {
			t.Fatal("investigating_new_groups가 없다", err)
		}
		return *body.Alerts.N
	}
	if n := newGroups(); n != 0 {
		t.Errorf("열린 Alert를 새 그룹으로 셌다: %d", n)
	}
	for i, tt := range []struct {
		body      string
		confirmed int32
		alerts    int64
	}{
		{`{"status":"investigating","group_count":2}`, 2, 1}, {`{"status":"investigating","group_count":3}`, 3, 0}, {`{"status":"closed","group_count":3}`, 3, 0},
	} {
		got := expectDoc[alertResponse](t, env, "PATCH", path+"/status", tt.body, 200)
		if n := newGroups(); got.ConfirmedGroupCount != tt.confirmed || got.GroupCount != 3 || n != tt.alerts {
			t.Errorf("%d: %+v, 새 그룹이 있는 Alert %d", i, got, n)
		}
	}

	// 그룹이 없는 규칙에는 켤 수 없고, 빼고 보내면 꺼진다.
	if got := call[errorBody](t, env, "PUT", "/"+id, ruleBody(fields{"group_by": "", "single_alert": true}), 400); !strings.Contains(fmt.Sprint(got.Details), "field:single_alert") {
		t.Errorf("그룹 없이 켬 = %+v", got)
	}
	if rule := call[ruleResponse](t, env, "PUT", "/"+id, ruleBody(fields{"threshold": 1}), 200); rule.SingleAlert {
		t.Error("빼고 보냈는데 켜져 있다")
	}
	// 끄면 억제 중이던 그룹이 보통 Alert로 나온다. 보통 Alert에는 group_count를 보낼 수 없다.
	call[any](t, env, "POST", "/"+id+"/run", "", 200)
	plain := expectDoc[alertPage](t, env, "GET", "?status=open", "", 200).Items
	if len(plain) != 3 || plain[0].GroupCount != 0 {
		t.Fatalf("보통 Alert = %+v", plain)
	}
	if got := expectDoc[errorBody](t, env, "PATCH", "/"+plain[0].ID+"/status", `{"status":"closed","group_count":1}`, 400); got.Code != "invalid_request" {
		t.Errorf("보통 Alert = %+v", got)
	}
	if got := expectDoc[alertDetailResponse](t, env, "GET", "/"+plain[0].ID, "", 200); got.Groups == nil || len(got.Groups) != 0 {
		t.Errorf("보통 Alert의 groups = %v", got.Groups)
	}
}

// 사람이 적은 조건이 ClickHouse가 묶어 저장한 그룹의 값과 만난다. 묶음 Alert와 보통 Alert를 함께 찾는다.
func TestAlertGroupFilter(t *testing.T) {
	env := openRulesAPI(t)
	long := strings.Repeat("긴", 500) // 1,500바이트. 값의 상한(1,024바이트)을 넘어 ClickHouse가 해시를 만든다.
	event := func(user, value string) fields {
		return fields{"src_ip": "::ffff:10.0.0.1", "username": user, "host": user, "attributes": fields{"k": value}}
	}
	quotes := strings.Repeat(`"`, 1020) // 이스케이프하면 key의 상한(2,048바이트)을 넘는다.
	env.ingest(t, event("alice", long), event("ws 13", "22"), event(quotes, `a\b`), event(quotes, long+"x"))
	var rules []string
	for _, by := range []string{"src_ip", "username", "attributes.k", "severity"} {
		for _, single := range []bool{true, false} {
			id := env.create(t, fields{"name": by, "threshold": 1, "group_by": by, "single_alert": single})
			call[any](t, env, "POST", "/"+id+"/run", "", 200)
			rules = append(rules, id)
		}
	}
	type page struct {
		Items []alertResponse
		Group *string
	}
	find := func(group string) page {
		t.Helper()
		return expectDoc[page](t, env, "GET", "?group="+url.QueryEscape(group), "", 200)
	}
	for _, tt := range []struct {
		group, stored string // stored가 비어 있으면 해시다.
	}{
		{"src_ip=10.0.0.1", "src_ip=10.0.0.1"}, {`src_ip="::ffff:10.0.0.1"`, "src_ip=10.0.0.1"}, {"severity=3", "severity=3"},
		{"username=alice", `username="alice"`}, {`username="alice"`, `username="alice"`}, {` ( username = alice ) `, `username="alice"`},
		{`username="ws 13"`, `username="ws 13"`}, {"attributes.k=22", `attributes.k="22"`}, {`attributes.k="a\\b"`, `attributes.k="a\\b"`},
		{"username=" + strconv.Quote(quotes), ""}, {"attributes.k=" + long, ""}, {"attributes.k=" + long + "x", ""},
	} {
		got := find(tt.group)
		if len(got.Items) != 2 || got.Items[0].GroupCount != 0 || got.Items[1].GroupCount == 0 || got.Items[0].GroupKey != *got.Group {
			t.Errorf("%.60s: %+v", tt.group, got.Items)
			continue
		}
		if tt.stored != *got.Group && (tt.stored != "" || !strings.Contains(*got.Group, " sha256:")) {
			t.Errorf("%.60s: 저장된 값 %s", tt.group, *got.Group)
		}
	}
	if got := find("username=nobody"); len(got.Items) != 0 || *got.Group != `username="nobody"` {
		t.Errorf("없는 그룹 = %+v", got)
	}
	if got := expectDoc[page](t, env, "GET", "?group=username%3Dalice&rule_id="+rules[2], "", 200); len(got.Items) != 1 || got.Items[0].GroupCount != 3 {
		t.Errorf("규칙과 함께 = %+v", got.Items)
	}
	if got := expectDoc[page](t, env, "GET", "", "", 200); got.Group != nil {
		t.Errorf("조건이 없는데 group = %q", *got.Group)
	}

	first := expectDoc[alertPage](t, env, "GET", "?page_size=1&group=username%3Dalice", "", 200)
	if first.NextCursor == nil {
		t.Fatal("다음 페이지가 없다")
	}
	expectDoc[alertPage](t, env, "GET", "?group=username%3D%22alice%22&cursor="+*first.NextCursor, "", 200)
	for _, group := range []string{"username%3Dbob", ""} {
		query := "?cursor=" + *first.NextCursor
		if group != "" {
			query += "&group=" + group
		}
		if got := expectDoc[errorBody](t, env, "GET", query, "", 400); got.Code != "invalid_cursor" {
			t.Errorf("%s: %+v", query, got)
		}
	}
	for _, group := range []string{"", "203.0.113.5", "src_ip", "src_ip=1.1.1.1 username=a", "src_ip=1.1.1.1 OR src_ip=1.1.1.2", "NOT src_ip=1.1.1.1", "src_ip!=1.1.1.1",
		"severity>=3", "src_ip=secret-value", "nofield=secret-value", "message=secret-value", "id=" + testID, "tags=secret-value", `username="secret-value`,
		"username=secret-value | stats count", "username sha256:abc", "attributes=secret-value",
		`src_ip=""`, `dst_ip=""`, `username=""`, `attributes.k=""`} {
		got := expectDoc[errorBody](t, env, "GET", "?group="+url.QueryEscape(group), "", 400)
		if text := fmt.Sprint(got); got.Code != "invalid_filter" || !strings.Contains(text, "field:group ") || strings.Contains(text, "secret-value") {
			t.Errorf("%q = %s", group, text)
		}
	}
}
