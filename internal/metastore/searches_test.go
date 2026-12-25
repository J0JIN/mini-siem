package metastore

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSavedSearches(t *testing.T) {
	s, ctx := openStore(t)
	from, to := base, base.Add(time.Hour+time.Millisecond)
	fixed := SearchSpec{Name: "나 '; DROP TABLE saved_searches", Query: `message="<b>" | stats count by src_ip`, Range: RangeCustom, From: &from, To: &to}
	second := must[SavedSearch](t)(s.at(0).CreateSavedSearch(ctx, fixed))
	if !second.CreatedAt.Equal(base) || second.Name != fixed.Name || second.Query != fixed.Query || second.Range != RangeCustom || !second.From.Equal(from) || !second.To.Equal(to) {
		t.Errorf("저장한 것 = %+v", second)
	}
	first := must[SavedSearch](t)(s.CreateSavedSearch(ctx, SearchSpec{Name: "가", Range: "1h"}))
	if got := must[[]SavedSearch](t)(s.ListSavedSearches(ctx)); !reflect.DeepEqual(got, []SavedSearch{first, second}) {
		t.Errorf("이름순 목록 = %+v", got)
	}

	_, err := s.CreateSavedSearch(ctx, SearchSpec{Name: "가", Query: "host=a", Range: "7d"})
	expectErr(t, "같은 이름", err, ErrNameTaken)
	if got := must[[]SavedSearch](t)(s.ListSavedSearches(ctx)); !reflect.DeepEqual(got[0], first) {
		t.Errorf("덮어썼다: %+v", got[0])
	}
	for _, id := range []string{unknownID, "x"} {
		expectErr(t, "없는 id", s.DeleteSavedSearch(ctx, id), ErrNotFound)
	}
	if err := s.DeleteSavedSearch(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	expectErr(t, "다시 삭제", s.DeleteSavedSearch(ctx, first.ID), ErrNotFound)
	if got := must[[]SavedSearch](t)(s.ListSavedSearches(ctx)); !reflect.DeepEqual(got, []SavedSearch{second}) {
		t.Errorf("지운 뒤 = %+v", got)
	}
	must[SavedSearch](t)(s.CreateSavedSearch(ctx, SearchSpec{Name: "가", Range: "1h"}))
}

func TestSavedSearchValidation(t *testing.T) {
	s, ctx := openStore(t)
	from, to := base, base.Add(time.Hour)
	for name, tt := range map[string]struct {
		change func(*SearchSpec)
		field  string // 비어 있으면 저장된다.
	}{
		"가장 긴 값":       {func(s *SearchSpec) { s.Name, s.Query = strings.Repeat("n", 200), strings.Repeat("q", 4096) }, ""},
		"이름 없음":        {func(s *SearchSpec) { s.Name = "" }, "name"},
		"공백 이름":        {func(s *SearchSpec) { s.Name = " \t" }, "name"},
		"긴 이름":         {func(s *SearchSpec) { s.Name = strings.Repeat("가", 67) }, "name"},
		"이름의 NUL":      {func(s *SearchSpec) { s.Name = "a\x00" }, "name"},
		"긴 검색식":        {func(s *SearchSpec) { s.Query = strings.Repeat("q", 4097) }, "query"},
		"모르는 기간":       {func(s *SearchSpec) { s.Range = "2h" }, "range"},
		"기간 없음":        {func(s *SearchSpec) { s.Range = "" }, "range"},
		"시각이 없는 직접 지정": {func(s *SearchSpec) { s.Range = RangeCustom }, "from"},
		"끝이 없음":        {func(s *SearchSpec) { s.Range, s.From = RangeCustom, &from }, "from"},
		"뒤집힌 기간":       {func(s *SearchSpec) { s.Range, s.From, s.To = RangeCustom, &to, &from }, "from"},
		"상대 기간의 시각":    {func(s *SearchSpec) { s.From, s.To = &from, &to }, "from"},
	} {
		spec := SearchSpec{Name: name, Query: "host=a", Range: "1h"}
		tt.change(&spec)
		_, err := s.CreateSavedSearch(ctx, spec)
		if tt.field != "" {
			expectInvalid(t, name, err, tt.field)
			// Go의 검증이 빠져도 DB가 막는다. NUL과 공백은 각각 드라이버와 Go만 안다.
			if _, err := s.pool.Exec(ctx, `INSERT INTO saved_searches (name, query, time_range, from_time, to_time, created_at) VALUES ($1, $2, $3, $4, $5, now())`,
				spec.Name, spec.Query, spec.Range, spec.From, spec.To); err == nil && name != "공백 이름" {
				t.Errorf("%s: DB가 받았다", name)
			}
		} else if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, r := range searchRanges {
		if r != RangeCustom {
			must[SavedSearch](t)(s.CreateSavedSearch(ctx, SearchSpec{Name: r, Range: r}))
		}
	}
}

func TestSavedSearchConcurrency(t *testing.T) {
	const clients = 8 // 연결 수와 같다.
	s, ctx := openStore(t)
	save := func(name func(int) string) (errs [clients]error) {
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = s.CreateSavedSearch(ctx, SearchSpec{Name: name(i), Range: "1h"}) })
		}
		wg.Wait()
		return errs
	}
	for round := range 10 {
		saved := 0
		for _, err := range save(func(int) string { return fmt.Sprint("같은 이름 ", round) }) {
			if err == nil {
				saved++
			} else if !errors.Is(err, ErrNameTaken) {
				t.Error(err)
			}
		}
		if saved != 1 {
			t.Errorf("같은 이름을 %d번 저장했다", saved)
		}
	}

	if _, err := s.pool.Exec(ctx, `INSERT INTO saved_searches (name, query, time_range, created_at)
		SELECT 'n' || i, '', '1h', now() FROM generate_series(1, $1::int - 1 - (SELECT count(*)::int FROM saved_searches)) i`, MaxSavedSearches); err != nil {
		t.Fatal(err)
	}
	for _, err := range save(func(i int) string { return fmt.Sprint("마지막 자리 ", i) }) {
		if err != nil && !errors.Is(err, ErrSearchLimit) {
			t.Error(err)
		}
	}
	if n := count(t, ctx, s, "saved_searches"); n < MaxSavedSearches || n > MaxSavedSearches-1+clients {
		t.Errorf("동시에 저장한 뒤 %d개", n)
	}
	_, err := s.CreateSavedSearch(ctx, SearchSpec{Name: "더", Range: "1h"})
	expectErr(t, "상한", err, ErrSearchLimit)
	_, err = s.CreateSavedSearch(ctx, SearchSpec{Name: "n1", Range: "1h"})
	expectErr(t, "상한에서 같은 이름", err, ErrNameTaken)
}

// 넣지 못한 뒤 확인하기 전에 그 이름이 지워져도 자리가 있으면 상한이라고 하지 않는다.
// 그 틈은 만들 수 없어, 넣지 않고 넘어가는 트리거로 같은 상태를 만든다.
func TestSavedSearchNameDeletedMeanwhile(t *testing.T) {
	s, ctx := openStore(t)
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION skip() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END';
		CREATE TRIGGER skip BEFORE INSERT ON saved_searches FOR EACH ROW EXECUTE FUNCTION skip()`); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateSavedSearch(ctx, SearchSpec{Name: "a", Range: "1h"})
	expectErr(t, "자리가 있음", err, ErrNameTaken)
}
