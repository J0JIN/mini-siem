package metastore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RangeCustom은 From과 To를 직접 지정한 기간이다. 나머지는 검색할 때의 시각에서 거꾸로 센다.
const RangeCustom = "custom"

// searchRanges는 화면의 주소가 range로 쓰는 값이다. web/assets/js/search.js의 RANGES와 같다.
var searchRanges = []string{"15m", "1h", "4h", "24h", "7d", "30d", RangeCustom}

// MaxSavedSearches는 목록 하나를 한 번에 읽고 사람이 훑어볼 수 있는 수다.
const MaxSavedSearches = 100

// SearchSpec은 사용자가 이름을 붙인 검색이다.
type SearchSpec struct {
	Name  string
	Query string     // 길이만 확인한다. 문법은 호출하는 쪽이 검증한다.
	Range string     `db:"time_range"`
	From  *time.Time `db:"from_time"` // From과 To는 RangeCustom에만 있다.
	To    *time.Time `db:"to_time"`
}

// SavedSearch는 저장된 검색이다.
type SavedSearch struct {
	ID string
	SearchSpec
	CreatedAt time.Time
}

const searchColumns = "id, name, query, time_range, from_time, to_time, created_at"

// Validate는 저장할 수 있는 값인지 확인한다. 오류는 event.ValidationError다.
func (s SearchSpec) Validate() error {
	var v validator
	v.text("name", s.Name, 1, 200)
	v.check(s.Name == "" || strings.TrimSpace(s.Name) != "", "name", "must not be blank")
	v.text("query", s.Query, 0, 4096)
	v.check(slices.Contains(searchRanges, s.Range), "range", "must be one of %s", strings.Join(searchRanges, ", "))
	if s.Range == RangeCustom {
		v.check(s.From != nil && s.To != nil && s.From.Before(*s.To), "from", "must be before to")
	} else {
		v.check(s.From == nil && s.To == nil, "from", "from and to are only for the custom range")
	}
	return v.err()
}

// CreateSavedSearch는 검색을 저장한다. 같은 이름이 있으면 ErrNameTaken, 이미 MaxSavedSearches개면 ErrSearchLimit를 반환한다.
func (s *Store) CreateSavedSearch(ctx context.Context, spec SearchSpec) (SavedSearch, error) {
	if err := spec.Validate(); err != nil {
		return SavedSearch{}, err
	}
	// 수를 세고 넣는 사이를 잠그지 않는다. 동시에 저장하면 그 요청 수만큼 상한을 넘을 수 있지만 다음 저장부터는 막힌다.
	// 고유 제약의 오류는 PostgreSQL의 로그에 이름을 남기므로 ON CONFLICT로 피한다.
	rows, _ := s.pool.Query(ctx, `
		INSERT INTO saved_searches (name, query, time_range, from_time, to_time, created_at)
		SELECT $1::text, $2::text, $3::text, $4::timestamptz, $5::timestamptz, `+s.clock+`
		WHERE (SELECT count(*) FROM saved_searches) < $6
		ON CONFLICT (name) DO NOTHING
		RETURNING `+searchColumns, spec.Name, spec.Query, spec.Range, spec.From, spec.To, MaxSavedSearches)
	saved, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[SavedSearch])
	if errors.Is(err, pgx.ErrNoRows) {
		// 그사이 같은 이름이 지워졌을 수 있다. 지금도 가득 찼고 그 이름이 없을 때만 상한이다.
		var full bool
		err = s.pool.QueryRow(ctx, "SELECT count(*) >= $2 AND count(*) FILTER (WHERE name = $1) = 0 FROM saved_searches",
			spec.Name, MaxSavedSearches).Scan(&full)
		if err == nil {
			err = ErrNameTaken
			if full {
				err = ErrSearchLimit
			}
		}
	}
	if err != nil {
		return SavedSearch{}, fmt.Errorf("create saved search: %w", safeError(ctx, err))
	}
	return saved, nil
}

// ListSavedSearches는 저장된 검색을 모두 이름순으로 반환한다. 순서가 DB의 로캘에 따라 달라지지 않게 한다.
func (s *Store) ListSavedSearches(ctx context.Context) ([]SavedSearch, error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+searchColumns+" FROM saved_searches ORDER BY name COLLATE \"C\"")
	searches, err := pgx.CollectRows(rows, pgx.RowToStructByName[SavedSearch])
	if err != nil {
		return nil, fmt.Errorf("list saved searches: %w", safeError(ctx, err))
	}
	return searches, nil
}

// DeleteSavedSearch는 없으면 ErrNotFound를 반환한다.
func (s *Store) DeleteSavedSearch(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM saved_searches WHERE id = $1", parseID(id))
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete saved search: %w", safeError(ctx, err))
	}
	return nil
}
