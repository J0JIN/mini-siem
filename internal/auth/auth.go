// Package auth는 비밀번호와 임의로 만든 비밀 값(세션, 수집 토큰)을 저장할 수 있는 해시로 바꾼다.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// iterations는 OWASP Password Storage Cheat Sheet가 PBKDF2-HMAC-SHA256에 권하는 값이다.
	// 비밀번호마다 함께 저장하므로 올려도 이미 있는 비밀번호는 그대로 확인된다.
	iterations = 600_000
	saltBytes  = 16

	// 다른 인증 수단이 없을 때 NIST SP 800-63B-4가 요구하는 최소 길이다.
	minPasswordChars = 15
	maxPasswordBytes = 1024
)

var ErrPassword = errors.New("비밀번호는 줄바꿈과 제어 문자가 없는 15자 이상, 1024바이트 이하의 UTF-8이어야 합니다")

// Password는 저장된 비밀번호다.
type Password struct {
	Salt       []byte
	Iterations int
	Hash       []byte
}

// NewPassword는 규칙에 맞는 비밀번호를 해시한다. 오류에는 비밀번호가 없다.
func NewPassword(password string) (Password, error) {
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < minPasswordChars || len(password) > maxPasswordBytes ||
		strings.ContainsFunc(password, unicode.IsControl) {
		return Password{}, ErrPassword
	}
	salt := make([]byte, saltBytes)
	_, _ = rand.Read(salt) // 실패하면 돌아오지 않는다.
	hash, err := derive(password, salt, iterations)
	return Password{salt, iterations, hash}, err
}

// NoPassword는 어떤 비밀번호와도 맞지 않으면서 확인하는 데 진짜와 같은 시간이 걸린다. 없는 계정에 쓴다.
func NoPassword() Password {
	return Password{Salt: make([]byte, saltBytes), Iterations: iterations, Hash: nil}
}

func (p Password) Matches(password string) bool {
	hash, err := derive(password, p.Salt, p.Iterations)
	return err == nil && subtle.ConstantTimeCompare(hash, p.Hash) == 1
}

func derive(password string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, iter, sha256.Size)
}

// NewSecret은 추측할 수 없는 값을 만든다. 128비트가 넘어 Digest를 느리게 할 필요가 없다.
func NewSecret() string { return rand.Text() }

// Digest는 NewSecret의 값을 DB에 두는 형태로 바꾼다.
func Digest(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}
