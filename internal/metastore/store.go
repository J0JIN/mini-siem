// Package metastore는 탐지 규칙, 실행 이력, Alert, 저장된 검색, 계정, 세션, 수집 토큰, 감사 로그를 PostgreSQL에 저장한다.
//
// 메서드의 오류에는 접속 정보, SQL, 입력값을 담지 않는다. 입력이 잘못되면 event.ValidationError를 반환한다.
package metastore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"minisiem/internal/event"
	"minisiem/internal/platform/database"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrLeaseLost는 lease가 만료됐거나, 다른 worker가 가져갔거나, 실행 중에 규칙이 수정 또는 삭제됐다는 뜻이다.
	ErrLeaseLost = errors.New("rule lease lost")
	// ErrRuleBusy는 다른 곳에서 규칙을 실행하거나 바꾸는 중이라는 뜻이다.
	ErrRuleBusy = errors.New("rule is busy")
	// ErrTransition은 Alert의 현재 상태에서 요청한 상태로 바꿀 수 없다는 뜻이다.
	ErrTransition = errors.New("alert status transition not allowed")
	// ErrNotGrouped는 보통 Alert에 본 그룹의 수를 보냈다는 뜻이다.
	ErrNotGrouped = errors.New("alert has no groups")
	// ErrNameTaken은 같은 이름의 저장된 검색이 있다는 뜻이다.
	ErrNameTaken = errors.New("saved search name is taken")
	// ErrSearchLimit는 저장된 검색이 이미 MaxSavedSearches개라는 뜻이다.
	ErrSearchLimit = errors.New("too many saved searches")
	// ErrNoteLimit는 Alert의 메모가 이미 MaxAlertNotes개라는 뜻이다.
	ErrNoteLimit = errors.New("too many alert notes")
	// ErrExists는 같은 이름의 계정이나 토큰이 있다는 뜻이다.
	ErrExists = errors.New("name already exists")

	errLease = errors.New("lease must be positive")
	// errAuditFull은 로그인 실패를 상한까지 적었다는 뜻이다. LoginFailed의 밖으로 나가지 않는다.
	errAuditFull = errors.New("failed login audit limit reached")
)

// Store는 동시에 사용해도 된다.
type Store struct {
	pool *pgxpool.Pool
	// clock은 현재 시각을 구하는 SQL 식이다. worker마다 다를 수 있는 프로세스 시각은 쓰지 않는다. 테스트만 바꾼다.
	clock string
}

func New(pool *pgxpool.Pool) *Store {
	// now()는 트랜잭션을 시작한 시각이라, 잠금을 기다리는 동안 지난 시간이 빠진다.
	return &Store{pool: pool, clock: "statement_timestamp()"}
}

// safeError는 err를 입력값과 주소가 없는 오류로 바꾼다.
func safeError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	for _, known := range []error{ErrNotFound, ErrLeaseLost, ErrTransition, ErrNotGrouped, ErrNameTaken, ErrSearchLimit, ErrNoteLimit, ErrExists, errLease, errAuditFull} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errors.New(database.ErrorKind(err))
}

// parseID는 형식이 잘못된 id를 NULL로 바꾼다. NULL은 어떤 행과도 같지 않다.
func parseID(id string) pgtype.UUID {
	var parsed pgtype.UUID
	// Scan은 구분자가 -인지 확인하지 않으므로 표준 표기로 되돌려 비교한다.
	if parsed.Scan(id) != nil || !strings.EqualFold(parsed.String(), id) {
		return pgtype.UUID{}
	}
	return parsed
}

type validator struct{ errs event.ValidationError }

func (v *validator) check(ok bool, field, format string, args ...any) {
	if !ok {
		v.errs = append(v.errs, event.FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
}

// text는 value가 minBytes~maxBytes이고 PostgreSQL text에 저장할 수 있는지 확인한다.
func (v *validator) text(field, value string, minBytes, maxBytes int) {
	v.check(len(value) >= minBytes && len(value) <= maxBytes, field, "must be %d to %d bytes", minBytes, maxBytes)
	v.check(utf8.ValidString(value) && !strings.Contains(value, "\x00"), field, "must be valid UTF-8 without NUL")
}

func (v *validator) err() error {
	if len(v.errs) == 0 {
		return nil
	}
	return v.errs
}
