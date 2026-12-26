package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"minisiem/internal/clickhousetest"
	"minisiem/internal/event"
	"minisiem/internal/eventstore"
	"minisiem/internal/platform/database"
	migrations "minisiem/migrations/clickhouse"
)

// insertFunc는 중복이 없는 저장소다.
type insertFunc func(context.Context, []event.Event) (int, error)

func (f insertFunc) Insert(ctx context.Context, events []event.Event) (int, error) {
	return f(ctx, events)
}

func (insertFunc) WithoutDuplicates(_ context.Context, events []event.Event) ([]event.Event, error) {
	return events, nil
}

func saveAll(_ context.Context, events []event.Event) (int, error) { return len(events), nil }

func newAPI(store EventStore) http.Handler {
	return newHandler(slog.New(slog.DiscardHandler), nil, nil, store, nil, nil)
}

func eventJSON(fields string) string {
	return fmt.Sprintf(`{"timestamp":%q,"source_type":"auth","source":"test","severity":1,"message":"m"%s}`,
		time.Now().UTC().Format(time.RFC3339Nano), fields)
}

func newRequest(path, contentType string, body io.Reader, key ...string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/"+path, body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Request-ID", "req-1")
	for _, k := range key {
		req.Header.Add("Idempotency-Key", k)
	}
	return req
}

func do(handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestIngestResponses(t *testing.T) {
	const jsonType, ndjson = "application/json", "application/x-ndjson"
	good, bad := eventJSON(""), `{"secret-value":1}`
	pad := func(s string, size int) string { return s + strings.Repeat(" ", size-len(s)) }
	big := func(size int) string {
		return strings.Replace(good, `"m"`, `"`+strings.Repeat("m", size-len(good)+1)+`"`, 1)
	}
	handler := newAPI(insertFunc(saveAll))

	for _, tt := range []struct {
		name, path, contentType, body string
		keys                          []string
		status                        int
		want                          string // 응답에 있어야 하는 내용
	}{
		{"단건", "events", jsonType, good, nil, 200, `"duplicate":false`},
		{"charset", "events", "application/json; charset=utf-8", good, nil, 200, ""},
		{"단건 검증 실패", "events", jsonType, bad, nil, 400, `"code":"invalid_event"`},
		{"단건 빈 본문", "events", jsonType, "", nil, 400, `"code":"invalid_event"`},
		{"단건 잘못된 JSON", "events", jsonType, "{", nil, 400, `"message":"invalid JSON"`},
		{"단건 크기 한도", "events", jsonType, big(event.MaxEventBytes), nil, 200, ""},
		{"단건 크기 초과", "events", jsonType, big(event.MaxEventBytes + 1), nil, 413, `"details":{"max_bytes":262144}`},
		{"단건에 NDJSON", "events", ndjson, good, nil, 415, `"code":"unsupported_media_type"`},
		{"form", "events", "application/x-www-form-urlencoded", good, nil, 415, ""},
		{"text", "events/bulk", "text/plain", good, nil, 415, ""},
		{"JSON처럼 보이는 text", "events/bulk", "text/plain; application/json", good, nil, 415, ""},
		{"Content-Type 없음", "events/bulk", "", good, nil, 415, `"details":{"supported":["application/json","application/x-ndjson"]}`},

		{"배열", "events/bulk", jsonType, "[" + good + "," + good + "]", nil, 200, `{"accepted":2,"rejected":0,"duplicates":0,"errors":[]}`},
		{"NDJSON", "events/bulk", ndjson, good + "\n\n" + good + "\n", nil, 200, `"accepted":2`},
		{"부분 실패", "events/bulk", ndjson, good + "\n\n" + bad + "\n" + good, nil, 200, `{"accepted":2,"rejected":1,"duplicates":0,"errors":[{"index":1,`},
		{"모두 거부", "events/bulk", jsonType, "[" + bad + ",1]", nil, 400, `"code":"all_events_rejected","message":"저장할 수 있는 이벤트가 없습니다.","details":{"accepted":0,"rejected":2,`},
		{"빈 본문", "events/bulk", jsonType, " \n", nil, 400, `"code":"empty_request"`},
		{"빈 배열", "events/bulk", jsonType, "[]", nil, 400, `"code":"empty_request","message":"요청에 이벤트가 없습니다.","details":{},"request_id":"req-1"`},
		{"닫히지 않은 배열", "events/bulk", jsonType, "[" + good, nil, 400, `"code":"malformed_request"`},
		{"건수 한도", "events/bulk", ndjson, strings.Repeat(good+"\n", event.MaxBulkEvents), nil, 200, `"accepted":10000`},
		{"건수 초과", "events/bulk", ndjson, strings.Repeat(good+"\n", event.MaxBulkEvents+1), nil, 413, `"code":"too_many_events"`},
		{"본문 한도", "events/bulk", jsonType, pad("["+good+"]", int(bulkRoute.maxBody)), nil, 200, `"accepted":1`},
		{"본문 초과", "events/bulk", jsonType, pad("["+good+"]", int(bulkRoute.maxBody)+1), nil, 413, `"code":"body_too_large"`},

		{"긴 키", "events", jsonType, good, []string{strings.Repeat("k", 255)}, 200, ""},
		{"너무 긴 키", "events", jsonType, good, []string{strings.Repeat("k", 256)}, 400, `"code":"invalid_idempotency_key"`},
		{"빈 키", "events", jsonType, good, []string{""}, 400, `"code":"invalid_idempotency_key"`},
		{"키 두 개", "events", jsonType, good, []string{"a", "b"}, 400, `"code":"invalid_idempotency_key"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(handler, newRequest(tt.path, tt.contentType, strings.NewReader(tt.body), tt.keys...))
			body := rec.Body.String()
			if rec.Code != tt.status || !strings.Contains(body, tt.want) {
				t.Errorf("%d %.300s, want %d %s", rec.Code, body, tt.status, tt.want)
			}
			if rec.Code != 200 && !strings.Contains(body, `"request_id":"req-1"`) {
				t.Errorf("공통 오류 형식이 아니다: %.300s", body)
			}
			if strings.Contains(body, "secret-value") || rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("응답에 입력값이나 CORS 허용이 있다: %.300s", body)
			}
		})
	}
}

// 모든 이벤트가 여러 필드에서 거부돼도 응답은 작아야 한다.
func TestIngestErrorSize(t *testing.T) {
	var fields []string
	for _, name := range strings.Fields("id timestamp source_type source host category action message src_ip dst_ip username process_name event_code severity tags") {
		fields = append(fields, `"`+name+`":{}`)
	}
	bad := "{" + strings.Join(fields, ",") + "}\n"
	for _, body := range []string{strings.Repeat(bad, event.MaxBulkEvents), eventJSON("") + "\n" + strings.Repeat(bad, event.MaxBulkEvents-1)} {
		rec := do(newAPI(insertFunc(saveAll)), newRequest("events/bulk", "application/x-ndjson", strings.NewReader(body)))
		if got := strings.Count(rec.Body.String(), `"index"`); got != maxReportedRejections || rec.Body.Len() > 256<<10 {
			t.Errorf("%d: 오류 %d개, 응답 %d바이트", rec.Code, got, rec.Body.Len())
		}
	}
}

func TestIngestStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		err         error
		status      int
		code, retry string
	}{
		{eventstore.ErrRejected, 422, "storage_rejected", "no"},
		{eventstore.ErrTimeout, 503, "storage_timeout", "yes"},
		{eventstore.ErrPoolTimeout, 503, "storage_timeout", "yes"},
		{context.DeadlineExceeded, 503, "storage_timeout", "yes"},
		{errors.New("connect"), 503, "storage_failed", "unknown"},
		{errors.New("clickhouse:241"), 503, "storage_failed", "unknown"},
	} {
		store := insertFunc(func(context.Context, []event.Event) (int, error) { return 1, fmt.Errorf("insert events: %w", tt.err) })
		rec := do(newAPI(store), newRequest("events/bulk", "application/json",
			strings.NewReader("["+eventJSON("")+","+eventJSON("")+",{}]")))
		var got struct {
			Code    string
			Details storeFailure
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if want := (storeFailure{Stored: 1, Rejected: 1, Retry: tt.retry}); rec.Code != tt.status || got.Code != tt.code || got.Details != want {
			t.Errorf("%v: %d %s", tt.err, rec.Code, rec.Body)
		}
		if hasHeader := rec.Header().Get("Retry-After") != ""; hasHeader != (tt.retry != "no") {
			t.Errorf("%v: Retry-After = %v", tt.err, hasHeader)
		}
	}
}

// 저장할 자리가 없으면 잠깐 기다린 뒤 429를 주고, 자리가 나면 다시 받는다.
func TestIngestLimitsStoring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler := newAPI(insertFunc(func(ctx context.Context, events []event.Event) (int, error) {
			<-release
			return len(events), nil
		}))
		send := func() *httptest.ResponseRecorder {
			return do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON(""))))
		}
		codes := make(chan int, maxStoring)
		for range maxStoring {
			go func() { codes <- send().Code }()
		}
		synctest.Wait()

		start := time.Now()
		rec := send()
		if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || time.Since(start) != slotWait {
			t.Errorf("자리가 없을 때 %d %s (%s)", rec.Code, rec.Body, time.Since(start))
		}
		close(release)
		for range maxStoring {
			if code := <-codes; code != 200 {
				t.Errorf("먼저 온 요청 = %d", code)
			}
		}
		// 검증에 실패한 요청도 자리를 돌려줘야 한다.
		for range maxStoring + 1 {
			do(handler, newRequest("events", "application/json", strings.NewReader("{}")))
		}
		if rec := send(); rec.Code != 200 {
			t.Errorf("자리가 난 뒤 %d", rec.Code)
		}
	})
}

// 본문을 천천히 보내는 요청의 수를 제한하고, 그 요청들이 다른 엔드포인트의 저장을 막지 않아야 한다.
func TestIngestLimitsReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := newAPI(insertFunc(saveAll))
		var writers []*io.PipeWriter
		for range bulkRoute.maxReading {
			body, w := io.Pipe()
			writers = append(writers, w)
			go do(handler, newRequest("events/bulk", "application/json", body))
		}
		synctest.Wait()
		start := time.Now()
		if rec := do(handler, newRequest("events/bulk", "application/json", strings.NewReader("["+eventJSON("")+"]"))); rec.Code != 429 || time.Since(start) != 0 {
			t.Errorf("본문을 읽을 자리가 없을 때 %d (%s)", rec.Code, time.Since(start))
		}
		if rec := do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON("")))); rec.Code != 200 {
			t.Errorf("단건 = %d", rec.Code)
		}
		for _, w := range writers {
			w.CloseWithError(io.ErrUnexpectedEOF)
		}
		synctest.Wait()
		if rec := do(handler, newRequest("events/bulk", "application/json", strings.NewReader("["+eventJSON("")+"]"))); rec.Code != 200 {
			t.Errorf("자리가 난 뒤 %d", rec.Code)
		}
	})
}

// 드라이버가 기한을 무시해도 쓰기 제한 안에 응답하고, 저장이 끝날 때까지 자리는 비우지 않는다.
func TestIngestStuckStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		handler := newAPI(insertFunc(func(context.Context, []event.Event) (int, error) {
			<-release
			return 0, errors.New("connect")
		}))
		send := func() *httptest.ResponseRecorder {
			return do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON(""))))
		}
		done := make(chan struct{})
		for range maxStoring {
			go func() {
				start := time.Now()
				rec := send()
				if elapsed := time.Since(start); rec.Code != 503 || elapsed != requestTimeout+storeGrace || elapsed >= responseLimit {
					t.Errorf("%d %s (%s)", rec.Code, rec.Body, elapsed)
				}
				done <- struct{}{}
			}()
		}
		for range maxStoring {
			<-done
		}
		if rec := send(); rec.Code != 429 {
			t.Errorf("저장이 끝나지 않았는데 %d", rec.Code)
		}
		close(release)
	})
}

// serve는 실제 연결의 제한 시간과 끊김을 확인할 서버를 띄운다.
func serve(t *testing.T, store EventStore, readTimeout, writeTimeout time.Duration) *httptest.Server {
	srv := httptest.NewUnstartedServer(newAPI(store))
	srv.Config.ReadTimeout = readTimeout
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// 읽기 제한이 지나도 저장을 계속하고, 서버를 끌 때 진행 중인 저장의 응답까지 보낸다.
func TestIngestSurvivesReadTimeoutAndShutdown(t *testing.T) {
	const readTimeout = 200 * time.Millisecond
	started := make(chan struct{})
	srv := serve(t, insertFunc(func(ctx context.Context, events []event.Event) (int, error) {
		close(started)
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(3 * readTimeout):
			return len(events), nil
		}
	}), readTimeout, readTimeout)
	code := make(chan string, 1)
	go func() {
		resp, err := http.Post(srv.URL+"/api/v1/events", "application/json", strings.NewReader(eventJSON("")))
		if err != nil {
			code <- err.Error()
			return
		}
		resp.Body.Close()
		code <- resp.Status
	}()
	<-started
	if err := srv.Config.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-code; got != "200 OK" {
		t.Errorf("응답 = %s", got)
	}
}

func TestIngestClientDisconnect(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan error, 1)
	srv := serve(t, insertFunc(func(ctx context.Context, _ []event.Event) (int, error) {
		close(started)
		<-ctx.Done()
		stopped <- ctx.Err()
		return 0, ctx.Err()
	}), 5*time.Second, 10*time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/events", strings.NewReader(eventJSON("")))
	req.Header.Set("Content-Type", "application/json")
	go http.DefaultClient.Do(req)
	<-started
	cancel()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("클라이언트가 끊었는데 저장이 계속된다")
	}
}

func TestIngestSlowBody(t *testing.T) {
	srv := serve(t, insertFunc(saveAll), 300*time.Millisecond, 10*time.Second)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "POST /api/v1/events HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{")
	if got, _ := io.ReadAll(conn); !bytes.Contains(got, []byte("408 Request Timeout")) || !bytes.Contains(got, []byte("body_timeout")) {
		t.Errorf("응답 = %s", got)
	}
}

// 연결은 받지만 응답하지 않는 ClickHouse에서도 쓰기 제한 안에 오류를 받는다.
func TestIngestUnresponsiveDatabase(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := database.OpenClickHouse("clickhouse://" + listener.Addr().String() + "/minisiem")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	rec := do(newAPI(eventstore.New(conn)), newRequest("events", "application/json", strings.NewReader(eventJSON("")), "k"))
	if elapsed := time.Since(start); rec.Code != 503 || !strings.Contains(rec.Body.String(), "storage_timeout") || elapsed > responseLimit {
		t.Errorf("%d %s (%s)", rec.Code, rec.Body, elapsed)
	}
}

// panic이 나도 프로세스가 살아 있고, 자리가 돌아오며, panic 값이 응답과 로그에 나오지 않아야 한다.
func TestIngestStorePanic(t *testing.T) {
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, insertFunc(func(context.Context, []event.Event) (int, error) {
		panic("secret-value")
	}), nil, nil)
	for range maxStoring + 1 {
		rec := do(handler, newRequest("events", "application/json", strings.NewReader(eventJSON(""))))
		if body := rec.Body.String(); rec.Code != 503 || !strings.Contains(body, `"code":"storage_failed"`) ||
			!strings.Contains(body, `"retry":"unknown"`) || strings.Contains(body+logs.String(), "secret-value") ||
			!strings.Contains(logs.String(), "TestIngestStorePanic") {
			t.Errorf("%d %s\n%s", rec.Code, body, logs.String())
		}
	}
}

// duplicateStore는 첫 이벤트를 중복으로 보거나 중복 확인에 실패한다.
type duplicateStore struct {
	insertFunc
	err error
}

func (s duplicateStore) WithoutDuplicates(_ context.Context, events []event.Event) ([]event.Event, error) {
	return events[1:], s.err
}

func TestIngestDuplicateFailures(t *testing.T) {
	for _, tt := range []struct {
		name    string
		err     error
		inserts int
		want    string
	}{
		{"중복 확인 실패", eventstore.ErrTimeout, 0, `"details":{"stored":0,"duplicates":0,"rejected":0,"retry":"yes"}`},
		{"중복이 있을 때 저장 실패", nil, 1, `"details":{"stored":0,"duplicates":1,"rejected":0,"retry":"unknown"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inserts := 0
			store := duplicateStore{func(context.Context, []event.Event) (int, error) { inserts++; return 0, errors.New("connect") }, tt.err}
			rec := do(newAPI(store), newRequest("events/bulk", "application/json", strings.NewReader("["+eventJSON("")+","+eventJSON("")+"]")))
			if rec.Code != 503 || inserts != tt.inserts || !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("%d %s, Insert %d번", rec.Code, rec.Body, inserts)
			}
		})
	}
}

func TestMethodNotAllowed(t *testing.T) {
	for path, method := range map[string]string{
		"events": "GET", "events/bulk": "GET", "events/search": "GET", "events/" + testID: "DELETE", "health": "POST"} {
		rec := do(newAPI(nil), httptest.NewRequest(method, "/api/v1/"+path, nil))
		if rec.Code != 405 || rec.Header().Get("Allow") == "" || !strings.Contains(rec.Body.String(), `"code":"method_not_allowed"`) {
			t.Errorf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
}

// failAfter는 앞의 n건만 저장하고 연결이 끊긴 것처럼 실패한다.
type failAfter struct {
	*eventstore.Store
	n int
}

func (s failAfter) Insert(ctx context.Context, events []event.Event) (int, error) {
	stored, err := s.Store.Insert(ctx, events[:s.n])
	return stored, errors.Join(err, errors.New("connect"))
}

// 같은 요청을 다시 보내도 원본과 분 집계의 건수가 늘지 않아야 한다.
func TestIngestRetryDatabase(t *testing.T) {
	conn := clickhousetest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := migrations.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(conn)
	handler := newAPI(store)
	total := uint64(0)
	send := func(handler http.Handler, path, body, want string, added uint64, key ...string) {
		t.Helper()
		if rec := do(handler, newRequest(path, "application/json", strings.NewReader(body), key...)); !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%d %s, want %s", rec.Code, rec.Body, want)
		}
		total += added
		for _, query := range []string{"SELECT count() FROM events", "SELECT sum(events) FROM events_per_minute"} {
			var got uint64
			if err := conn.QueryRow(ctx, query).Scan(&got); err != nil || got != total {
				t.Errorf("%s = %d, %v, want %d", query, got, err, total)
			}
		}
	}

	const id = `,"id":"00000000-0000-4000-8000-000000000001"`
	one := eventJSON("")
	withID := eventJSON(id)
	array := func(events ...string) string { return "[" + strings.Join(events, ",") + "]" }

	send(handler, "events", one, `"duplicate":false`, 1, "single")
	send(handler, "events", one, `"duplicate":true`, 0, "single")
	send(handler, "events", one, `"duplicate":false`, 1, "other")
	send(handler, "events", one, `"duplicate":false`, 1)
	send(handler, "events", one, `"duplicate":false`, 1) // 키도 id도 없으면 중복을 막지 않는다.
	send(handler, "events", withID, `"duplicate":false`, 1)
	send(handler, "events", withID, `"duplicate":true`, 0)

	// 내용이 같은 이벤트라도 순번이 다르면 따로 저장하고, 같은 id가 반복되면 하나만 저장한다.
	bulk := array(one, one, `{}`, withID, eventJSON(`,"id":"00000000-0000-4000-8000-000000000002"`))
	send(handler, "events/bulk", bulk, `{"accepted":4,"rejected":1,"duplicates":1,`, 3, "bulk")
	send(handler, "events/bulk", bulk, `{"accepted":4,"rejected":1,"duplicates":4,`, 0, "bulk")
	repeated := strings.Replace(withID, "0001", "0003", 1)
	send(handler, "events/bulk", array(repeated, repeated), `{"accepted":2,"rejected":0,"duplicates":1,`, 1)
	// 같은 키로 다른 본문을 보내면 새 이벤트만 저장한다.
	send(handler, "events/bulk", array(one, eventJSON(`,"host":"new"`)), `{"accepted":2,"rejected":0,"duplicates":1,`, 1, "bulk")

	// 일부만 저장된 뒤 재시도하면 나머지만 저장한다.
	many := array(strings.Split(strings.Repeat(one+"\n", 1999)+one, "\n")...)
	send(newAPI(failAfter{store, 1200}), "events/bulk", many, `"details":{"stored":1200,"duplicates":0,"rejected":0,"retry":"unknown"}`, 1200, "partial")
	send(handler, "events/bulk", many, `{"accepted":2000,"rejected":0,"duplicates":1200,`, 800, "partial")
	send(handler, "events/bulk", many, `{"accepted":2000,"rejected":0,"duplicates":2000,`, 0, "partial")
}
