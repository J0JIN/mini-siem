package metastore

import (
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"minisiem/internal/auth"
	"minisiem/internal/event"
)

// password는 저장만 할 수 있는 값이다. 여기서는 비밀번호를 확인하지 않아 해시를 계산하지 않는다.
func password() auth.Password {
	hash := make([]byte, 32)
	_, _ = rand.Read(hash)
	return auth.Password{Salt: []byte("salt"), Iterations: 1, Hash: hash}
}

func TestAccounts(t *testing.T) {
	s, ctx := openStore(t)
	for _, name := range []string{"", "-a", "A", "a b", "가", "a\x00", strings.Repeat("a", 65)} {
		expectInvalid(t, "계정 "+name, s.CreateUser(ctx, "tester", name, password()), "name")
		expectInvalid(t, "토큰 "+name, s.CreateIngestToken(ctx, "tester", name, auth.Digest("x")), "name")
		_, err := s.UserPassword(ctx, name)
		expectErr(t, "없는 이름", err, ErrNotFound)
	}
	first, second := password(), password()
	expectErr(t, "만들기", s.CreateUser(ctx, "tester", "a", first), nil)
	expectErr(t, "다른 계정", s.CreateUser(ctx, "tester", "b", second), nil)
	expectErr(t, "같은 이름", s.CreateUser(ctx, "tester", "a", second), ErrExists)
	read := func(name string, want auth.Password, wantErr error) {
		t.Helper()
		got, err := s.UserPassword(ctx, name)
		expectErr(t, "읽기", err, wantErr)
		if string(got.Hash) != string(want.Hash) || string(got.Salt) != string(want.Salt) || got.Iterations != want.Iterations {
			t.Errorf("%s = %+v", name, got)
		}
	}
	read("a", first, nil)

	login := func(name, session string, p auth.Password) error {
		return s.at(0).CreateSession(ctx, name, p, auth.Digest(session), nil, time.Hour)
	}
	user := func(at time.Duration, session, want string) {
		t.Helper()
		got, err := s.at(at).SessionUser(ctx, auth.Digest(session))
		if got != want || (want == "") != errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %q, %v, want %q", session, got, err, want)
		}
	}
	expectErr(t, "세션", errors.Join(login("a", "a1", first), login("a", "a2", first), login("b", "b1", second)), nil)
	expectErr(t, "다른 비밀번호", login("a", "x", second), ErrNotFound)
	expectErr(t, "없는 계정", login("c", "x", first), ErrNotFound)
	user(time.Hour-time.Microsecond, "a1", "a")
	user(time.Hour, "a1", "")
	user(0, "x", "")

	// 로그아웃은 그 세션만 끝낸다. 되풀이해도 된다.
	expectErr(t, "로그아웃", errors.Join(s.DeleteSession(ctx, auth.Digest("a1")), s.DeleteSession(ctx, auth.Digest("a1"))), nil)
	user(0, "a1", "")
	user(0, "a2", "a")

	// 비밀번호를 바꾸거나 계정을 끄면 그 계정의 세션만 모두 끝난다.
	expectErr(t, "비밀번호 변경", s.SetPassword(ctx, "tester", "a", second), nil)
	user(0, "a2", "")
	user(0, "b1", "b")
	read("a", second, nil)
	expectErr(t, "앞의 비밀번호", login("a", "x", first), ErrNotFound)
	expectErr(t, "새 비밀번호", login("a", "a3", second), nil)
	expectErr(t, "끄기", errors.Join(s.DisableUser(ctx, "tester", "a"), s.DisableUser(ctx, "tester", "a")), nil)
	user(0, "a3", "")
	read("a", auth.Password{}, ErrNotFound)
	expectErr(t, "끈 계정", login("a", "x", second), ErrNotFound)
	expectErr(t, "끈 이름", s.CreateUser(ctx, "tester", "a", first), ErrExists)
	expectErr(t, "다시 켜기", s.SetPassword(ctx, "tester", "a", first), nil)
	read("a", first, nil)
	expectErr(t, "없는 계정 변경", s.SetPassword(ctx, "tester", "c", first), ErrNotFound)
	expectErr(t, "없는 계정 끄기", s.DisableUser(ctx, "tester", "c"), ErrNotFound)

	// 로그인할 때 만료된 세션과 이 브라우저의 앞 세션을 지워 쌓이지 않는다.
	expectErr(t, "남을 세션", login("a", "a4", first), nil)
	expectErr(t, "앞 세션", s.at(30*time.Minute).CreateSession(ctx, "a", first, auth.Digest("a5"), auth.Digest("a4"), time.Hour), nil)
	if n := count(t, ctx, s, "sessions"); n != 2 { // b1, a5
		t.Errorf("세션 %d개", n)
	}
	expectErr(t, "만료 뒤 로그인", s.at(time.Hour).CreateSession(ctx, "a", first, auth.Digest("a6"), nil, time.Hour), nil)
	if n := count(t, ctx, s, "sessions"); n != 2 { // a5, a6
		t.Errorf("세션 %d개", n)
	}
}

func TestIngestTokens(t *testing.T) {
	s, ctx := openStore(t)
	check := func(token string, want error) {
		t.Helper()
		expectErr(t, token, s.CheckIngestToken(ctx, auth.Digest(token)), want)
	}
	expectErr(t, "만들기", errors.Join(s.CreateIngestToken(ctx, "tester", "web", auth.Digest("one")), s.CreateIngestToken(ctx, "tester", "db", auth.Digest("two"))), nil)
	expectErr(t, "같은 이름", s.CreateIngestToken(ctx, "tester", "web", auth.Digest("three")), ErrExists)
	check("one", nil)
	check("three", ErrNotFound)
	expectErr(t, "끄기", errors.Join(s.DisableIngestToken(ctx, "tester", "web"), s.DisableIngestToken(ctx, "tester", "web")), nil)
	check("one", ErrNotFound)
	check("two", nil)
	expectErr(t, "끈 이름", s.CreateIngestToken(ctx, "tester", "web", auth.Digest("three")), ErrExists)
	expectErr(t, "없는 토큰", s.DisableIngestToken(ctx, "tester", "x"), ErrNotFound)
	var plan string
	rows, err := s.pool.Query(ctx, "EXPLAIN SELECT 1 FROM ingest_tokens WHERE token_hash = $1 AND disabled_at IS NULL", auth.Digest("two"))
	for err == nil && rows.Next() {
		var line string
		err = rows.Scan(&line)
		plan += line + "\n"
	}
	if err != nil || !strings.Contains(plan, "ingest_tokens_token_hash_key") {
		t.Errorf("인덱스를 쓰지 않는다: %v\n%s", err, plan)
	}
}

// 비밀번호를 확인한 뒤 세션을 만들기 전에 비밀번호를 바꾸거나 계정을 꺼도, 앞의 비밀번호로 만든 세션은 남지 않는다.
func TestSessionRace(t *testing.T) {
	s, ctx := openStore(t)
	current := password()
	expectErr(t, "만들기", s.CreateUser(ctx, "tester", "a", current), nil)
	for i := range 40 {
		next := password()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				err := s.CreateSession(ctx, "a", current, auth.Digest(auth.NewSecret()), nil, time.Hour)
				if err != nil && !errors.Is(err, ErrNotFound) {
					t.Error(err)
				}
			})
		}
		if err := s.SetPassword(ctx, "tester", "a", next); err != nil {
			t.Fatal(err)
		}
		if i%2 == 1 {
			if err := s.DisableUser(ctx, "tester", "a"); err != nil {
				t.Fatal(err)
			}
		}
		wg.Wait()
		if n := count(t, ctx, s, "sessions"); n != 0 {
			t.Fatalf("%d번째: 앞의 비밀번호로 만든 세션이 %d개 남았다", i, n)
		}
		expectErr(t, "다시 켜기", s.SetPassword(ctx, "tester", "a", next), nil)
		current = next
	}
}

func TestAccountErrorsHideInput(t *testing.T) {
	s, ctx := openStore(t)
	s.pool.Close()
	p := password()
	for name, err := range map[string]error{
		"create":  s.CreateUser(ctx, "tester", "secret-value", p),
		"set":     s.SetPassword(ctx, "tester", "secret-value", p),
		"disable": s.DisableUser(ctx, "tester", "secret-value"),
		"token":   s.CreateIngestToken(ctx, "tester", "secret-value", auth.Digest("x")),
		"session": s.CreateSession(ctx, "secret-value", p, auth.Digest("x"), nil, time.Hour),
		"logout":  s.DeleteSession(ctx, auth.Digest("x")),
		"check":   s.CheckIngestToken(ctx, auth.Digest("x")),
		"invalid": s.CreateUser(ctx, "tester", "Secret-Value", p),
	} {
		var invalid event.ValidationError
		if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrExists) || strings.Contains(strings.ToLower(err.Error()), "secret") || errors.As(err, &invalid) != (name == "invalid") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
