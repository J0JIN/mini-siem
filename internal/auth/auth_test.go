package auth

import (
	"bytes"
	"strings"
	"testing"
)

func TestPassword(t *testing.T) {
	const text = "비밀번호 secret 12345"
	a, err := NewPassword(text)
	b, err2 := NewPassword(text)
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	if a.Iterations < 600_000 || len(a.Salt) < 16 || bytes.Equal(a.Salt, b.Salt) || bytes.Equal(a.Hash, b.Hash) {
		t.Errorf("반복 %d, salt %d바이트. 같은 비밀번호의 salt와 해시는 달라야 한다", a.Iterations, len(a.Salt))
	}
	if !a.Matches(text) || a.Matches(text+" ") || a.Matches("") {
		t.Error("비밀번호를 잘못 확인했다")
	}
	// 없는 계정도 같은 양을 계산하고 어떤 값과도 맞지 않는다.
	if none := NoPassword(); none.Iterations != a.Iterations || len(none.Salt) != len(a.Salt) || none.Matches(text) || none.Matches("") {
		t.Errorf("없는 계정 = %+v", none)
	}
}

func TestPasswordRules(t *testing.T) {
	for _, text := range []string{"", "fourteen chars", strings.Repeat("a", 1025), "secret value\nsecond line", "secret value\x00 nul", "secret value \xff\xfe bad"} {
		if _, err := NewPassword(text); err != ErrPassword {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, text := range []string{"열다섯 글자 비밀번호 입니다", strings.Repeat("a", 1024)} {
		if _, err := NewPassword(text); err != nil {
			t.Errorf("%d바이트: %v", len(text), err)
		}
	}
}

func TestSecret(t *testing.T) {
	a, b := NewSecret(), NewSecret()
	if a == b || len(a) < 26 || len(Digest(a)) != 32 || bytes.Equal(Digest(a), Digest(b)) {
		t.Errorf("%d자", len(a))
	}
}
