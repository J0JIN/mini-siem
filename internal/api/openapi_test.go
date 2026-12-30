package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/metastore"
	"minisiem/internal/search"
)

// openAPI는 docs/openapi.json에서 테스트가 읽는 부분이다.
type openAPI struct {
	Paths      map[string]map[string]json.RawMessage
	Components struct {
		Responses map[string]apiResponse
		Schemas   map[string]*schema
	}
	objects map[*schema]string // 응답에서 본 객체의 스키마와 처음 본 위치
}

type apiOperation struct {
	Parameters []struct {
		Name, In string
		Required bool
		Schema   *schema
		Example  any
	}
	RequestBody struct{ Content map[string]mediaType }
	Responses   map[string]apiResponse
}

type apiResponse struct {
	Ref     string `json:"$ref"`
	Headers map[string]any
	Content map[string]mediaType
}

type mediaType struct {
	Schema   *schema
	Examples map[string]struct{ Value any }
}

type schema struct {
	Ref          string `json:"$ref"`
	Type         any
	Enum         []string
	Required     []string
	Properties   map[string]*schema
	Items        *schema
	AllOf, AnyOf []*schema

	Minimum, Maximum, Default *int

	// 응답에서 본 객체의 수와, 그중 필드마다 나온 수다.
	seen    int
	present map[string]int
}

func TestOpenAPI(t *testing.T) {
	doc, ops := readOpenAPI(t)
	t.Run("경로", func(t *testing.T) { testOpenAPIRoutes(t, doc, ops) })
	t.Run("요청", func(t *testing.T) { testOpenAPIInputs(t, doc, ops) })
	complete := t.Run("응답", func(t *testing.T) { testOpenAPIResponses(t, doc, ops) })
	ran := false // DB가 없거나 -run으로 골랐으면 false다.
	complete = t.Run("예시", func(t *testing.T) { testOpenAPIExamples(t, doc, ops); ran = true }) && complete
	if !ran || !complete {
		return
	}
	// 필수인데 빠진 필드는 check가 찾는다. 여기서는 언제나 나왔는데 필수가 아닌 필드를 찾는다.
	for s, name := range doc.objects {
		for field, n := range s.present {
			if n == s.seen && !slices.Contains(doc.flatten(s).Required, field) {
				t.Errorf("%s: 언제나 나오는 %s가 required에 없다", name, field)
			}
		}
	}
}

func readOpenAPI(t *testing.T) (doc openAPI, ops map[string]apiOperation) {
	t.Helper()
	doc.objects = map[*schema]string{}
	data, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	ops = map[string]apiOperation{}
	for path, item := range doc.Paths {
		for method, raw := range item {
			if method == "parameters" {
				continue
			}
			var op apiOperation
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatal(err)
			}
			for status, res := range op.Responses {
				if name, ok := strings.CutPrefix(res.Ref, "#/components/responses/"); ok {
					if op.Responses[status], ok = doc.Components.Responses[name]; !ok {
						t.Fatalf("%s %s: 없는 참조 %s", method, path, name)
					}
				}
			}
			ops[strings.ToUpper(method)+" "+path] = op
		}
	}
	return doc, ops
}

// flatten은 참조와 allOf를 풀어 한 객체로 합친다.
func (doc openAPI) flatten(s *schema) schema {
	if s.Ref != "" {
		target := doc.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
		if target == nil {
			panic("없는 참조 " + s.Ref)
		}
		return doc.flatten(target)
	}
	if len(s.AllOf) == 0 {
		return *s
	}
	all := schema{Type: "object", Properties: map[string]*schema{}}
	for _, part := range s.AllOf {
		p := doc.flatten(part)
		all.Required = append(all.Required, p.Required...)
		maps.Copy(all.Properties, p.Properties)
	}
	return all
}

// check는 값이 스키마와 다른 곳을 찾는다. 이 문서가 쓰는 키워드만 알며, 스키마에 없는 필드도 오류로 본다.
func (doc openAPI) check(ref *schema, at string, value any) error {
	s := doc.flatten(ref)
	if len(s.AnyOf) > 0 {
		var errs []error
		for _, option := range s.AnyOf {
			err := doc.check(option, at, value)
			if err == nil {
				return nil
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	kind := "null"
	switch v := value.(type) {
	case bool:
		kind = "boolean"
	case float64:
		if kind = "number"; v == float64(int64(v)) {
			kind = "integer"
		}
	case string:
		kind = "string"
		if s.Enum != nil && !slices.Contains(s.Enum, v) {
			return fmt.Errorf("%s: %q는 %v에 없다", at, v, s.Enum)
		}
	case []any:
		kind = "array"
		for i, item := range v {
			if s.Items == nil {
				break
			}
			if err := doc.check(s.Items, fmt.Sprintf("%s[%d]", at, i), item); err != nil {
				return err
			}
		}
	case map[string]any:
		kind = "object"
		for _, name := range s.Required {
			if _, ok := v[name]; !ok {
				return fmt.Errorf("%s: %s가 없다", at, name)
			}
		}
		for name, item := range v {
			if s.Properties == nil { // 내용을 정하지 않은 객체
				break
			}
			if s.Properties[name] == nil {
				return fmt.Errorf("%s: 문서에 없는 필드 %s", at, name)
			}
			if err := doc.check(s.Properties[name], at+"."+name, item); err != nil {
				return err
			}
		}
		if s.Properties == nil {
			break
		}
		target := ref
		if ref.Ref != "" {
			target = doc.Components.Schemas[strings.TrimPrefix(ref.Ref, "#/components/schemas/")]
		}
		if doc.objects[target] == "" {
			doc.objects[target], target.present = at, map[string]int{}
		}
		target.seen++
		for name := range v {
			target.present[name]++
		}
	}
	types, ok := s.Type.([]any)
	if !ok {
		types = []any{s.Type}
	}
	if s.Type != nil && !slices.Contains(types, any(kind)) && !(kind == "integer" && slices.Contains(types, any("number"))) {
		return fmt.Errorf("%s: %s인데 문서는 %v다", at, kind, s.Type)
	}
	return nil
}

// checkResponse는 응답의 상태 코드, Content-Type, 본문이 문서와 같은지 본다.
func (doc openAPI) checkResponse(op apiOperation, rec *httptest.ResponseRecorder) error {
	res, ok := op.Responses[fmt.Sprint(rec.Code)]
	if !ok {
		return fmt.Errorf("문서에 없는 상태 코드 %d %.300s", rec.Code, rec.Body)
	}
	for _, name := range []string{"Retry-After", "Allow"} {
		if _, documented := res.Headers[name]; documented != (rec.Header().Get(name) != "") {
			return fmt.Errorf("%d: %s 헤더가 문서와 다르다", rec.Code, name)
		}
	}
	if rec.Body.Len() == 0 && res.Content == nil {
		return nil
	}
	contentType, _, _ := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	media, ok := res.Content[contentType]
	if !ok {
		return fmt.Errorf("%d: 문서에 없는 Content-Type %q", rec.Code, contentType)
	}
	if contentType != "application/json" {
		return nil
	}
	var body any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		return err
	}
	return doc.check(media.Schema, fmt.Sprint(rec.Code), body)
}

// requests는 문서의 예시로 요청을 만든다. id는 경로에 넣는다. 수집 예시의 날짜는 보관 기간에 들도록 어제로 바꾼다.
func (op apiOperation) requests(name, id string) (reqs []func() *http.Request) {
	method, path, _ := strings.Cut(name, " ")
	query := url.Values{}
	for _, p := range op.Parameters {
		if p.In == "query" && p.Example != nil {
			query.Set(p.Name, fmt.Sprint(p.Example))
		}
	}
	target := strings.Replace(path, "{id}", id, 1) + "?" + query.Encode()
	if len(op.RequestBody.Content) == 0 {
		return append(reqs, func() *http.Request { return httptest.NewRequest(method, target, nil) })
	}
	for contentType, media := range op.RequestBody.Content {
		for _, example := range media.Examples {
			body, ok := example.Value.(string)
			if !ok {
				data, _ := json.Marshal(example.Value)
				body = string(data)
			}
			reqs = append(reqs, func() *http.Request {
				yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02T")
				req := httptest.NewRequest(method, target, strings.NewReader(strings.ReplaceAll(body, "2026-12-24T", yesterday)))
				req.Header.Set("Content-Type", contentType)
				return req
			})
		}
	}
	return reqs
}

func testOpenAPIRoutes(t *testing.T, doc openAPI, ops map[string]apiOperation) {
	var documented, actual []string
	for name := range ops {
		documented = append(documented, name)
		if path, ok := strings.CutPrefix(name, "GET "); ok { // HEAD는 GET마다 적지 않고 설명에 한 번 적었다.
			documented = append(documented, "HEAD "+path)
		}
	}
	for _, r := range routes(slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil) {
		for _, method := range r.methods {
			actual = append(actual, method+" "+r.path)
		}
		rec := do(newAPI(nil), httptest.NewRequest("OPTIONS", strings.Replace(r.path, "{id}", testID, 1), nil))
		op := apiOperation{Responses: map[string]apiResponse{"405": doc.Components.Responses["MethodNotAllowed"]}}
		if err := doc.checkResponse(op, rec); err != nil {
			t.Errorf("OPTIONS %s: %v", r.path, err)
		}
	}
	slices.Sort(documented)
	slices.Sort(actual)
	if !slices.Equal(documented, actual) {
		t.Errorf("문서  %v\n라우터 %v", documented, actual)
	}
	for name, body := range map[string]any{"SearchRequest": searchRequest{}, "RuleInput": ruleRequest{}, "SavedSearchInput": savedSearchRequest{}, "Login": loginRequest{}} {
		var fields []string
		for f := range reflect.TypeOf(body).Fields() {
			fields = append(fields, f.Tag.Get("json"))
		}
		slices.Sort(fields)
		if got := slices.Sorted(maps.Keys(doc.Components.Schemas[name].Properties)); !slices.Equal(got, fields) {
			t.Errorf("%s: 문서 %v, 코드 %v", name, got, fields)
		}
	}
}

// docStore는 모든 저장소 호출에서 이름으로 call을 부른다.
type docStore struct {
	stubRules
	broken bool // 저장된 이벤트를 JSON으로 만들 수 없다.
	query  string
}

func (s docStore) Ping(ctx context.Context) error { return s.call(ctx, "ping") }

func (s docStore) WithoutDuplicates(_ context.Context, events []event.Event) ([]event.Event, error) {
	return events, nil
}
func (s docStore) Insert(ctx context.Context, events []event.Event) (int, error) {
	return len(events), s.call(ctx, "insert")
}
func (s docStore) event() event.Event {
	if s.broken {
		return event.Event{Attributes: []byte("{")}
	}
	return event.Event{Attributes: []byte("{}")}
}

var (
	noValues  = []eventstore.FacetValue{}
	noBuckets = eventstore.Histogram{Buckets: []eventstore.Bucket{}}
)

func (s docStore) Search(ctx context.Context, _ search.Query, _ search.Scope, _ search.Page) (eventstore.SearchResult, error) {
	return eventstore.SearchResult{Events: []event.Event{s.event()}, Histogram: noBuckets,
		Facets: eventstore.Facets{Severity: noValues, SourceType: noValues, Action: noValues}}, s.call(ctx, "search")
}
func (s docStore) Event(ctx context.Context, _ string, _ search.Scope) (event.Event, error) {
	return s.event(), s.call(ctx, "event")
}
func (s docStore) Events(ctx context.Context, _ []string, _ search.Scope) ([]event.Event, error) {
	return nil, s.call(ctx, "events")
}
func (s docStore) MatchGroups(ctx context.Context, _ []search.Condition, _, _ *search.Field, _ search.Scope, _, _ int) ([]eventstore.MatchedGroup, error) {
	return nil, s.call(ctx, "groups")
}
func (s docStore) Dashboard(ctx context.Context, _ search.Scope, _ time.Time) (eventstore.Dashboard, error) {
	return eventstore.Dashboard{Histogram: noBuckets, Severity: noValues, SourceType: noValues, SrcIP: noValues, Username: noValues}, s.call(ctx, "dashboard")
}
func (s docStore) GetRuleNow(ctx context.Context, id string) (metastore.Rule, time.Time, error) {
	rule, now, err := s.stubRules.GetRuleNow(ctx, id)
	rule.Query = s.query
	return rule, now, err
}
func (s docStore) ClaimRuleByID(ctx context.Context, by metastore.Actor, id string, lease time.Duration) (metastore.Claim, error) {
	claim, err := s.stubRules.ClaimRuleByID(ctx, by, id, lease)
	claim.Rule.Query = s.query
	return claim, err
}

// CompleteRule은 동시에 부를 수 있게 결과를 모으지 않는다.
func (s docStore) CompleteRule(ctx context.Context, _ metastore.Claim, _ metastore.Result) error {
	return s.call(ctx, "complete")
}

// inputStore는 저장소가 받은 페이지 크기를 남긴다.
type inputStore struct {
	docStore
	size *int
}

func (s inputStore) Search(ctx context.Context, q search.Query, scope search.Scope, page search.Page) (eventstore.SearchResult, error) {
	*s.size = page.Size
	return s.docStore.Search(ctx, q, scope, page)
}

func (s inputStore) ListAlerts(ctx context.Context, f metastore.AlertFilter) ([]metastore.Alert, error) {
	*s.size = f.Limit - 1 // 다음 페이지가 있는지 보려고 하나 더 읽는다.
	return s.docStore.ListAlerts(ctx, f)
}

// 문서의 제한값, 기본값, 필수 여부, 조건과 헤더의 이름이 실제로 받는 것과 같은지 본다.
func testOpenAPIInputs(t *testing.T, doc openAPI, ops map[string]apiOperation) {
	var size int
	store := inputStore{docStore{stubRules: okRules(), query: "host=a"}, &size}
	handler := withCredentials(New(slog.New(slog.DiscardHandler), store, store, store, store, store))
	// send는 상태 코드와, 요청마다 달라지지 않는 오류 내용을 돌려준다.
	send := func(req *http.Request) (int, string) {
		rec := do(handler, req)
		var body struct {
			Code    string
			Details json.RawMessage
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, fmt.Sprintf("%d %s %s", rec.Code, body.Code, body.Details)
	}
	// checkInteger는 한계값은 받고 하나라도 넘으면 거부하는지, 생략하면 기본값을 쓰는지 본다. set은 nil이면 값을 뺀다.
	checkInteger := func(at string, s *schema, hasDefault bool, set func(value any) *http.Request) {
		if s.Minimum == nil || s.Maximum == nil || (s.Default != nil) != hasDefault {
			t.Errorf("%s: 최솟값, 최댓값, 기본값 중 빠진 것이 있다", at)
			return
		}
		for value, ok := range map[int]bool{*s.Minimum - 1: false, *s.Minimum: true, *s.Maximum: true, *s.Maximum + 1: false} {
			if status, got := send(set(value)); (status < 300) != ok || !ok && status != 400 {
				t.Errorf("%s=%d: %s", at, value, got)
			}
		}
		if s.Default != nil {
			if _, got := send(set(nil)); size != *s.Default {
				t.Errorf("%s: 기본값 %d, 문서 %d (%s)", at, size, *s.Default, got)
			}
		}
	}

	names := map[string]bool{"zz": true} // 확인할 조건과 헤더의 이름. zz는 어디에도 없다.
	for _, in := range []string{"query status", "query severity", "query rule_id", "query from", "query to", "query page_size",
		"query cursor", "query timestamp", "header Idempotency-Key"} {
		names[in] = true
	}
	for _, op := range ops {
		for _, p := range op.Parameters {
			names[p.In+" "+p.Name] = true
		}
	}
	for name, op := range ops {
		good := op.requests(name, testID)[0]
		// 잘못된 값에 대한 응답이 없는 이름과 다르면 API가 읽는 이름이다.
		withBad := func(in, field string) string {
			req := good()
			if in == "header" {
				req.Header.Set(field, "")
			} else {
				query := req.URL.Query()
				query.Set(field, "x")
				req.URL.RawQuery = query.Encode()
			}
			_, got := send(req)
			return got
		}
		for full := range names {
			in, field, ok := strings.Cut(full, " ")
			if !ok {
				continue
			}
			documented := false
			for _, p := range op.Parameters {
				documented = documented || p.In == in && p.Name == field
			}
			if used := withBad(in, field) != withBad(in, "zz"); used != documented {
				t.Errorf("%s: %s를 읽는지 %v, 문서에 있는지 %v", name, full, used, documented)
			}
		}
		for _, p := range op.Parameters {
			if p.In != "query" {
				if p.Required {
					t.Errorf("%s: %s는 필수가 아니다", name, p.Name)
				}
				continue
			}
			set := func(value any) *http.Request {
				req := good()
				query := req.URL.Query()
				query.Del(p.Name)
				if value != nil {
					query.Set(p.Name, fmt.Sprint(value))
				}
				req.URL.RawQuery = query.Encode()
				return req
			}
			if status, got := send(set(nil)); (status == 400) != p.Required {
				t.Errorf("%s: %s를 빼면 %s, 문서의 required는 %v", name, p.Name, got, p.Required)
			}
			if p.Schema.Type == "integer" {
				checkInteger(name+" "+p.Name, p.Schema, p.Name == "page_size", set)
			}
		}

		media, ok := op.RequestBody.Content["application/json"]
		if !ok || doc.flatten(media.Schema).Type != "object" {
			continue
		}
		body := doc.flatten(media.Schema)
		for field, s := range body.Properties {
			set := func(value any) *http.Request {
				req := good()
				content := map[string]any{}
				if err := json.NewDecoder(req.Body).Decode(&content); err != nil {
					t.Fatal(err)
				}
				if _, ok := content["schedule_seconds"]; ok && value != nil {
					// 규칙의 세 시간은 서로 묶여 있다. 하나를 한계까지 바꿀 수 있게 나머지를 맞춘다.
					content["schedule_seconds"], content["window_seconds"], content["cooldown_seconds"] = 1, 62, 2_592_000
					if field == "schedule_seconds" {
						content["window_seconds"] = 86_400
					}
				}
				if content[field] = value; value == nil {
					delete(content, field)
				}
				data, _ := json.Marshal(content)
				req.Body = io.NopCloser(bytes.NewReader(data))
				return req
			}
			required := slices.Contains(body.Required, field)
			if status, got := send(set(nil)); (status == 400) != required {
				t.Errorf("%s: %s를 빼면 %s, 문서의 required는 %v", name, field, got, required)
			}
			if s.Type == "integer" {
				checkInteger(name+" "+field, s, field == "page_size", set)
			}
		}
	}
}

// 잘못된 요청과 저장소가 낼 수 있는 모든 오류를 경로마다 넣어, 실제로 나온 상태와 코드가 문서와 정확히 같은지 본다.
func testOpenAPIResponses(t *testing.T, doc openAPI, ops map[string]apiOperation) {
	other := errors.New("other")
	// 저장소의 호출마다 계약에 있는 오류다.
	failures := map[string][]error{
		"ping": {other}, "stats": {other},
		"insert":    {eventstore.ErrRejected, eventstore.ErrTimeout, other},
		"search":    {eventstore.ErrTimeout, eventstore.ErrMemoryLimit, eventstore.ErrResultTooLarge, search.ErrTimeRange, other},
		"event":     {eventstore.ErrTimeout, eventstore.ErrMemoryLimit, eventstore.ErrNotFound, search.ErrTimeRange, other},
		"events":    {eventstore.ErrTimeout, eventstore.ErrMemoryLimit, eventstore.ErrResultTooLarge, other},
		"groups":    {eventstore.ErrTimeout, eventstore.ErrMemoryLimit, eventstore.ErrResultTooLarge, other},
		"dashboard": {eventstore.ErrTimeout, eventstore.ErrMemoryLimit, other},
		"list":      {other}, "create": {other}, "list alerts": {other}, "count alerts": {other}, "count new groups": {other},
		"get": {metastore.ErrNotFound, other}, "update": {metastore.ErrNotFound, other}, "delete": {metastore.ErrNotFound, other},
		"claim":         {metastore.ErrNotFound, metastore.ErrRuleBusy, other},
		"complete":      {metastore.ErrLeaseLost, other},
		"get alert":     {metastore.ErrNotFound, other},
		"set status":    {metastore.ErrNotFound, metastore.ErrTransition, metastore.ErrNotGrouped, &metastore.GroupsChangedError{Alert: metastore.Alert{Status: metastore.StatusOpen}, Groups: []metastore.AlertGroup{{}}}, other},
		"set assignee":  {event.ValidationError{}, metastore.ErrNotFound, other},
		"add note":      {metastore.ErrNotFound, metastore.ErrNoteLimit, other},
		"list notes":    {other},
		"list searches": {other}, "create search": {metastore.ErrNameTaken, metastore.ErrSearchLimit, other},
		"delete search": {metastore.ErrNotFound, other},
		"session":       {metastore.ErrNotFound, other}, "token": {metastore.ErrNotFound, other}, "delete session": {other},
		"user password": {metastore.ErrNotFound, other}, "create session": {metastore.ErrNotFound, other},
	}
	huge := strings.Repeat(" ", 16<<20+1)
	bodies := []func() io.Reader{
		func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) },
		func() io.Reader { return iotest.ErrReader(os.ErrDeadlineExceeded) },
	}
	for _, body := range []string{"", "[", "{}", huge, strings.Repeat("{}\n", event.MaxBulkEvents+1), `{"x":1}`, `{"name":1}`, `{"status":"x"}`, `{"status":"closed","group_count":0}`, `{"body":""}`,
		searchBody(fields{"page_size": 0}), searchBody(fields{"cursor": "x"}), searchBody(fields{"query": "("}), searchBody(fields{"to": testFrom}),
		savedBody(fields{"name": ""}), savedBody(fields{"query": "("}), savedBody(fields{"range": "custom"}),
		savedBody(fields{"range": "custom", "from": testTo, "to": testFrom})} {
		bodies = append(bodies, func() io.Reader { return strings.NewReader(body) })
	}

	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				observed := map[string]bool{}
				send := func(store docStore, req *http.Request) {
					handler := withCredentials(New(slog.New(slog.DiscardHandler), store, store, store, store, store))
					record(t, doc, op, observed, &mu, handler, req)
				}
				okStore := docStore{stubRules: okRules(), query: "host=a"}
				broken, invalid := okStore, okStore
				broken.broken, invalid.query = true, "("
				var good func() *http.Request
				for _, good = range op.requests(name, testID) {
					send(okStore, good())
					send(broken, good())
					send(invalid, good())
				}
				for _, query := range []string{"x=1", "cursor=x", "timestamp=x", "from=x&to=x", "from=" + testTo + "&to=" + testFrom} {
					req := good()
					req.URL.RawQuery = query
					send(okStore, req)
				}
				req := good()
				req.URL.Path = strings.Replace(req.URL.Path, testID, "x", 1)
				send(okStore, req)
				req = good()
				req.Header.Set("Sec-Fetch-Site", "cross-site")
				send(okStore, req)
				if name == "POST /api/v1/login" {
					handler := New(slog.New(slog.DiscardHandler), okStore, okStore, okStore, okStore, okStore)
					for range maxLoginFailures + 1 {
						req = good()
						req.Body = io.NopCloser(strings.NewReader(`{"username":"a","password":"wrong"}`))
						record(t, doc, op, observed, &mu, handler, req)
					}
				}
				if op.RequestBody.Content != nil {
					req = good()
					req.Header.Set("Content-Type", "text/plain")
					send(okStore, req)
					req = good()
					req.Header.Set("Idempotency-Key", "")
					send(okStore, req)
					for _, body := range bodies {
						req = good()
						req.Body = io.NopCloser(body())
						send(okStore, req)
					}
				}
				for call, errs := range failures {
					failing := func(fail func(context.Context) error) docStore {
						store := okStore
						store.call = func(ctx context.Context, name string) error {
							if name == call {
								return fail(ctx)
							}
							return nil
						}
						return store
					}
					for _, err := range errs {
						send(failing(func(context.Context) error { return err }), good())
					}
					// 멈춘 저장소에 한꺼번에 보내면 시간 초과와 동시 실행 상한이 모두 나온다.
					store := failing(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
					handler := withCredentials(New(slog.New(slog.DiscardHandler), store, store, store, store, store))
					var wg sync.WaitGroup
					for range 40 {
						wg.Go(func() { record(t, doc, op, observed, &mu, handler, good()) })
					}
					wg.Wait()
				}

				documented := map[string]bool{}
				for status, res := range op.Responses {
					codes := []string{""}
					if media := res.Content["application/json"]; media.Schema != nil {
						if code := doc.flatten(media.Schema).Properties["code"]; code != nil {
							codes = code.Enum
						}
					}
					for _, code := range codes {
						documented[status+" "+code] = true
					}
				}
				if !maps.Equal(documented, observed) {
					t.Errorf("문서 %v\n실제 %v", slices.Sorted(maps.Keys(documented)), slices.Sorted(maps.Keys(observed)))
				}
			})
		})
	}
}

// record는 요청의 응답이 문서와 맞는지 보고 상태와 오류 코드를 observed에 남긴다.
func record(t *testing.T, doc openAPI, op apiOperation, observed map[string]bool, mu *sync.Mutex, handler http.Handler, req *http.Request) {
	rec := do(handler, req)
	var body struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	mu.Lock()
	defer mu.Unlock()
	observed[fmt.Sprintf("%d %s", rec.Code, body.Code)] = true
	if err := doc.checkResponse(op, rec); err != nil {
		t.Errorf("%s: %v", req.URL, err)
	}
}

// 문서의 예시 요청은 실제 두 DB에서 모두 성공하고, 응답은 문서의 형식과 같다.
func testOpenAPIExamples(t *testing.T, doc openAPI, ops map[string]apiOperation) {
	ops, all := maps.Clone(ops), ops
	env := openRulesAPI(t)
	handler := newHandler(slog.New(slog.DiscardHandler), env.conn, env.pool, env.events, env.events, env.rules)
	if err := metastore.New(env.pool).CreateUser(env.ctx, metastore.AdminCommand, "analyst", examplePassword); err != nil {
		t.Fatal(err)
	}
	// 규칙 예시가 바로 Alert를 만들 이벤트다.
	attack := fields{"src_ip": "192.0.2.10"}
	env.ingest(t, attack, attack, attack, attack, attack)

	ids := map[string]string{} // 앞에서 만든 이벤트, 규칙, Alert의 id
	for _, name := range []string{
		"GET /api/v1/health", "GET /metrics", "POST /api/v1/login", "GET /api/v1/me", "POST /api/v1/logout",
		"POST /api/v1/events", "POST /api/v1/events/bulk", "POST /api/v1/events/search", "GET /api/v1/events/{id}",
		"POST /api/v1/rules", "PUT /api/v1/rules/{id}", "POST /api/v1/rules/{id}/preview", "POST /api/v1/rules/{id}/run",
		"GET /api/v1/rules", "GET /api/v1/rules/{id}",
		"GET /api/v1/alerts", "GET /api/v1/alerts/{id}", "PATCH /api/v1/alerts/{id}/status",
		"PATCH /api/v1/alerts/{id}/assignee", "POST /api/v1/alerts/{id}/notes", "GET /api/v1/dashboard/summary",
		"DELETE /api/v1/rules/{id}",
		"POST /api/v1/saved-searches", "GET /api/v1/saved-searches", "DELETE /api/v1/saved-searches/{id}",
	} {
		op, ok := ops[name]
		if !ok {
			t.Errorf("%s가 문서에 없다", name)
			continue
		}
		delete(ops, name)
		resource, _, _ := strings.Cut(strings.TrimPrefix(name[strings.Index(name, " ")+1:], "/api/v1/"), "/")
		for _, req := range op.requests(name, ids[resource]) {
			rec := do(handler, req())
			if rec.Code >= 300 {
				t.Errorf("%s = %d %s", name, rec.Code, rec.Body)
			}
			if err := doc.checkResponse(op, rec); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			var created struct{ ID string }
			_ = json.Unmarshal(rec.Body.Bytes(), &created)
			if created.ID != "" {
				ids[resource] = created.ID
			}
		}
		if strings.HasSuffix(name, "/run") {
			alerts := env.alerts(t)
			if len(alerts) == 0 {
				t.Fatal("규칙 예시가 Alert를 만들지 않았다")
			}
			ids["alerts"] = alerts[0].ID
		}
	}
	if len(ops) > 0 {
		t.Errorf("실행하지 않은 예시 %v", slices.Collect(maps.Keys(ops)))
	}
	// 조건을 비우면 방금 만든 Alert와 대시보드의 값까지 형식을 확인한다.
	now := url.Values{"from": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, "to": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}
	for name, query := range map[string]string{"GET /api/v1/alerts": "page_size=1", "GET /api/v1/alerts/{id}": "", "GET /api/v1/dashboard/summary": now.Encode()} {
		rec := do(handler, httptest.NewRequest("GET", strings.Replace(strings.TrimPrefix(name, "GET "), "{id}", ids["alerts"], 1)+"?"+query, nil))
		if err := doc.checkResponse(all[name], rec); err != nil || !strings.Contains(rec.Body.String(), ids["alerts"]) {
			t.Errorf("%s: %v %s", name, err, rec.Body)
		}
	}
}
