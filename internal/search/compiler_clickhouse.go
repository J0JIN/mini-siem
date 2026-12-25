package search

import (
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Scope는 모든 조회에 반드시 붙는 조건이다. 시간 범위는 From을 포함하고 To를 포함하지 않으며, 밀리초 아래는 버린다.
// 최대 기간은 용도마다 달라 호출자가 정한다.
type Scope struct {
	TenantID string
	From, To time.Time
}

// Statement는 ClickHouse SQL과 {name:Type} 자리에 들어갈 값이다. 값은 서버가 쿼리와 따로 받아 해석한다.
// 값은 이스케이프하지 않은 원문이다. clickhouse.Named는 이스케이프하지만 clickhouse.WithParameters는 하지 않는다.
type Statement struct {
	SQL    string
	Params map[string]string
}

// Page는 결과에서 읽을 부분이다. 검색식에 | limit이 있으면 Size를 쓰지 않는다.
type Page struct {
	Size  int       // 1~MaxLimit
	After *Position // nil이면 처음부터다. Query.Paged인 검색에서만 쓴다.
}

// Position은 이미 읽은 마지막 이벤트다. 같은 이벤트가 여러 번 저장될 수 있어,
// Time과 ID가 이와 같은 행 가운데 이미 읽은 수를 Skip에 함께 둔다.
type Position struct {
	Time time.Time
	ID   string
	Skip uint32
}

// EventColumns는 이벤트 목록에서 읽는 컬럼이다. 원문인 raw는 이벤트마다 최대 256KiB라 넣지 않는다.
// attributes에 별칭을 붙이면 WHERE의 attributes까지 문자열로 바뀐다.
const EventColumns = "id, tenant_id, timestamp, ingested_at, source_type, source, host, severity, category, action, " +
	"message, src_ip, dst_ip, username, process_name, event_code, tags, toString(attributes)"

// Compile은 검색식 전체를 실행할 SELECT 문을 만든다.
// 이벤트 목록은 EventColumns를, 집계는 key(그룹이 있을 때)와 센 수(count나 dc)를 반환한다. 그룹의 key에서 값이 없는 IP는 NULL이고 나머지는 빈 문자열이다.
// q.Paged이면 다음 페이지가 있는지 알 수 있게 page.Size보다 하나 더 읽는다.
func Compile(q Query, scope Scope, page Page) (Statement, error) {
	c := compiler{params: map[string]string{}}
	where, err := c.where(q.Filter, scope)
	if err != nil {
		return Statement{}, err
	}
	columns, group, order := EventColumns, "", timeOrder(true)
	if q.Stats != nil {
		count, err := c.count(q.Stats.Distinct)
		if err != nil {
			return Statement{}, err
		}
		result := q.Stats.result().Name
		columns = count + " AS " + result
		if q.Stats.By == nil {
			return Statement{"SELECT " + columns + " FROM events WHERE " + where, c.params}, nil
		}
		if !q.Stats.By.kind().groupable() {
			return Statement{}, errInvalidQuery
		}
		columns = c.column(*q.Stats.By) + " AS key, " + columns
		group = " GROUP BY key"
		order = result + " DESC, key ASC"
	}
	if q.Sort != nil {
		direction := " ASC"
		if q.Sort.Desc {
			direction = " DESC"
		}
		switch f := q.Sort.Field; {
		case q.Stats != nil && f == q.Stats.result():
			order = f.Name + direction + ", key ASC"
		case q.Stats != nil && f == *q.Stats.By:
			order = "key" + direction
		case q.Stats != nil || !f.kind().sortable():
			return Statement{}, errInvalidQuery
		case f.Name == "timestamp":
			order = timeOrder(q.Sort.Desc)
		default:
			order = f.Name + direction + ", timestamp DESC, id DESC"
		}
	}
	limit := q.Limit
	if limit == 0 {
		limit = page.Size
	}
	if limit < 1 || limit > MaxLimit || page.After != nil && !q.Paged() {
		return Statement{}, errInvalidQuery
	}
	offset := ""
	if q.Paged() {
		limit++
		if page.After != nil {
			where += " AND " + c.after(*page.After, q.Sort == nil || q.Sort.Desc)
			offset = " OFFSET " + c.bind("UInt64", strconv.FormatUint(uint64(page.After.Skip), 10))
		}
	}
	return Statement{
		SQL: "SELECT " + columns + " FROM events WHERE " + where + group + " ORDER BY " + order +
			" LIMIT " + c.bind("UInt64", strconv.Itoa(limit)) + offset,
		Params: c.params,
	}, nil
}

// timeOrder의 뒤쪽 두 컬럼은 시각과 id가 같은 행의 순서를 고정해, 페이지마다 다른 순서로 읽지 않게 한다.
func timeOrder(desc bool) string {
	if desc {
		return "timestamp DESC, id DESC, source_type, ingested_at"
	}
	return "timestamp ASC, id ASC, source_type, ingested_at"
}

// after는 p와 그 뒤의 행을 남긴다. 시각만 비교하는 조건이 따로 있어야 정렬 키로 범위를 좁힌다.
func (c *compiler) after(p Position, desc bool) string {
	op := ">"
	if desc {
		op = "<"
	}
	at := c.bindTime(p.Time)
	return "timestamp " + op + "= " + at + " AND (timestamp " + op + " " + at + " OR id " + op + "= " + c.bind("UUID", p.ID) + ")"
}

// CompileFilter는 같은 조건으로 전체 건수나 히스토그램을 구할 때 WHERE 뒤에 넣을 식을 만든다.
// hasAllTokens가 대소문자를 무시하는 것은 text index의 전처리가 적용될 때뿐이다. 그래서 이 식은 WHERE에서만 쓰고
// use_skip_indexes를 끄지 않아야 한다. 끄면 failed로 Failed를 찾지 못한다. Compile의 SQL도 같다.
// OR와 NOT 안의 단어는 이 전제에 기대지 않는다.
func CompileFilter(filter []Condition, scope Scope) (Statement, error) {
	c := compiler{params: map[string]string{}}
	where, err := c.where(filter, scope)
	if err != nil {
		return Statement{}, err
	}
	return Statement{where, c.params}, nil
}

// CompileGroup은 by의 값마다 묶어 셀 때 쓰는 CompileFilter다. by의 값이 없는 이벤트는 조건에서 뺀다. by가 nil이면 묶지 않는다.
// column은 묶을 값의 식이고, count는 이벤트 수나 distinct의 서로 다른 값의 수를 세는 식이다. 둘 다 where와 같은 Params를 쓴다.
func CompileGroup(filter []Condition, by, distinct *Field, scope Scope) (where Statement, column, count string, err error) {
	c := compiler{params: map[string]string{}}
	sql, err := c.where(filter, scope)
	if err != nil {
		return Statement{}, "", "", err
	}
	if count, err = c.count(distinct); err != nil {
		return Statement{}, "", "", err
	}
	if by == nil {
		return Statement{sql, c.params}, "''", count, nil
	}
	kind := by.kind()
	if !kind.groupable() {
		return Statement{}, "", "", errInvalidQuery
	}
	if kind != kindSeverity { // severity는 항상 값이 있다.
		present := Condition{Field: *by, Op: OpNotEqual, Value: ""}
		if kind == kindIP {
			present.Value = netip.Addr{}
		}
		part, err := c.condition(present, false)
		if err != nil {
			return Statement{}, "", "", err
		}
		sql += " AND " + part
	}
	column = c.column(*by)
	return Statement{sql, c.params}, column, count, nil
}

// ErrTimeRange는 Scope의 기간이 비었거나 저장할 수 없는 시각이라는 뜻이다.
var ErrTimeRange = errors.New("search: time range must be non-empty and between 1900 and 2299")

// errInvalidQuery는 Parse를 거치지 않은 AST에서만 나온다.
var errInvalidQuery = errors.New("search: query was not validated by Parse")

type compiler struct {
	params     map[string]string
	conditions int // 지금까지 바꾼 조건 수. 묶음은 세지 않는다.
}

func (c *compiler) bind(typ, value string) string {
	name := "p" + strconv.Itoa(len(c.params))
	c.params[name] = value
	return "{" + name + ":" + typ + "}"
}

func (c *compiler) bindTime(t time.Time) string {
	return c.bind("DateTime64(3, 'UTC')", t.UTC().Format("2006-01-02 15:04:05.000"))
}

func (c *compiler) where(filter []Condition, scope Scope) (string, error) {
	from, to := scope.From.Truncate(time.Millisecond), scope.To.Truncate(time.Millisecond)
	switch {
	case scope.TenantID == "":
		return "", errors.New("search: tenant is required")
	case !storableTime(from) || !storableTime(to) || !from.Before(to):
		return "", ErrTimeRange
	}
	sql := "tenant_id = " + c.bind("String", scope.TenantID) +
		" AND timestamp >= " + c.bindTime(from) + " AND timestamp < " + c.bindTime(to)
	if len(filter) == 0 {
		return sql, nil
	}
	part, err := c.all(filter, false)
	if err != nil {
		return "", err
	}
	if c.conditions > MaxConditions {
		return "", errInvalidQuery
	}
	return sql + " AND " + part, nil
}

// all은 conds를 AND로 잇는다. nested는 OR나 NOT의 안쪽이라는 뜻이다.
func (c *compiler) all(conds []Condition, nested bool) (string, error) {
	if len(conds) == 0 {
		return "", errInvalidQuery
	}
	parts := make([]string, len(conds))
	for i, cond := range conds {
		var err error
		if parts[i], err = c.condition(cond, nested); err != nil {
			return "", err
		}
	}
	return strings.Join(parts, " AND "), nil
}

// column은 kind로 허용 여부를 확인한 필드만 받는다.
func (c *compiler) column(f Field) string {
	if f.Path == "" {
		return f.Name
	}
	// path마다 타입이 다를 수 있어 문자열로 비교한다. 없는 path는 다른 필드처럼 빈 문자열로 본다.
	return "ifNull(CAST(getSubcolumn(attributes, " + c.bind("String", f.Path) + "), 'Nullable(String)'), '')"
}

// count는 이벤트 수를, distinct가 있으면 그 필드의 서로 다른 값의 수를 세는 식이다.
//
// 두 값이 같은지는 =처럼 컬럼의 값으로 비교하고, 값이 없는 이벤트는 세지 않는다. count(DISTINCT)는 서버 설정에 따라
// 근사 함수가 될 수 있어 쓰지 않는다. uniqExact도 문자열과 IPv6는 키가 없는 SipHash 128비트로 줄여 비교하고, 수만 그대로 비교한다.
// 그래서 IP는 수로, 문자열은 그룹의 긴 값처럼 SHA-256으로 바꿔 넘긴다. 값이 길어도 하나에 32바이트만 쓴다.
func (c *compiler) count(distinct *Field) (string, error) {
	if distinct == nil {
		return "count()", nil
	}
	switch kind := distinct.kind(); {
	case !kind.groupable():
		return "", errInvalidQuery
	case kind == kindSeverity:
		return "uniqExact(severity)", nil
	case kind == kindIP:
		return "uniqExact(toUInt128(" + distinct.Name + "))", nil // NULL은 세지 않는다.
	}
	column := c.column(*distinct)
	return "uniqExactIf(reinterpretAsUInt256(SHA256(" + column + ")), " + column + " != '')", nil
}

// condition은 AND로 이을 수 있는 식 하나를 만든다. != 는 값이 없는 이벤트도 포함해 =의 정확한 여집합이 된다.
func (c *compiler) condition(cond Condition, nested bool) (string, error) {
	switch cond.Op {
	case OpOr:
		alternatives, _ := cond.Value.([][]Condition)
		if len(alternatives) == 0 {
			return "", errInvalidQuery
		}
		parts := make([]string, len(alternatives))
		for i, conds := range alternatives {
			var err error
			if parts[i], err = c.all(conds, true); err != nil {
				return "", err
			}
		}
		return "(" + strings.Join(parts, " OR ") + ")", nil
	case OpNot:
		conds, _ := cond.Value.([]Condition)
		part, err := c.all(conds, true)
		// IP가 없으면 비교가 NULL이다. 거짓으로 바꿔 두지 않으면 NOT을 붙여도 NULL이라 양쪽에서 빠진다.
		return "NOT ifNull(" + part + ", 0)", err
	}
	c.conditions++
	kind := cond.Field.kind()
	if cond.Op == OpText {
		text, ok := cond.Value.(string)
		if !ok || kind != kindMessage || !hasToken(text) {
			return "", errInvalidQuery
		}
		return c.text(text, nested), nil
	}

	// 연산자는 AST의 문자열을 옮기지 않고 여기 적힌 것만 SQL에 쓴다.
	var op string
	switch cond.Op {
	case OpEqual:
		op = " = "
	case OpNotEqual:
		op = " != "
	case OpGreater:
		op = " > "
	case OpGreaterEqual:
		op = " >= "
	case OpLess:
		op = " < "
	case OpLessEqual:
		op = " <= "
	default:
		return "", errInvalidQuery
	}
	if cond.Op != OpEqual && cond.Op != OpNotEqual && !kind.ranged() {
		return "", errInvalidQuery
	}

	switch value := cond.Value.(type) {
	case string:
		switch kind {
		case kindString, kindMessage, kindAttributes:
			return c.column(cond.Field) + op + c.bind("String", value), nil
		case kindUUID:
			return "id" + op + c.bind("UUID", value), nil
		case kindTags:
			expr := "empty(tags)"
			if value != "" {
				expr = "has(tags, " + c.bind("String", value) + ")"
			}
			if cond.Op == OpNotEqual {
				expr = "NOT " + expr
			}
			return expr, nil
		}
	case uint8:
		if kind == kindSeverity {
			return "severity" + op + c.bind("UInt8", strconv.Itoa(int(value))), nil
		}
	case time.Time:
		if kind == kindTime && storableTime(value) {
			return cond.Field.Name + op + c.bindTime(value), nil
		}
	case netip.Addr:
		if kind != kindIP {
			break
		}
		name := cond.Field.Name
		if !value.IsValid() {
			if cond.Op == OpEqual {
				return name + " IS NULL", nil
			}
			return name + " IS NOT NULL", nil
		}
		// 컬럼이 IPv6이므로 IPv4는 ::ffff:a.b.c.d로 바꾼다.
		expr := name + op + c.bind("IPv6", netip.AddrFrom16(value.As16()).String())
		if cond.Op == OpNotEqual {
			expr = "(" + name + " IS NULL OR " + expr + ")"
		}
		return expr, nil
	}
	return "", errInvalidQuery
}

// text는 message에서 단어나 문구를 찾는다. 대소문자는 ASCII에서만 무시한다.
func (c *compiler) text(text string, nested bool) string {
	if nested {
		// 인덱스의 전처리가 적용되는지는 실행 계획이 정한다. 빠지면 NOT에서는 이벤트가 오히려 늘어나므로, 인덱스 없이도 맞는 식만 쓴다.
		return "match(lower(message), " + c.bind("String", phrasePattern(text)) + ")"
	}
	// text index로 모든 단어가 든 행만 남긴다. 인덱스의 전처리가 적용되도록 message를 그대로 넘긴다.
	expr := "hasAllTokens(message, " + c.bind("String", text) + ")"
	if !strings.ContainsFunc(text, func(r rune) bool { return !isTokenRune(r) }) {
		return expr // 단어 하나는 토큰 비교로 충분하다. 대소문자 무시는 CompileFilter에 적은 전제에 의존한다.
	}
	return expr + " AND match(lower(message), " + c.bind("String", phrasePattern(text)) + ")"
}

// phrasePattern은 소문자로 바꾼 message에서 문구를 찾는 RE2 정규식이다.
// 문구와 단어 경계를 따로 검사하면 서로 다른 위치에서 맞아도 통과하므로 정규식 하나로 확인한다.
func phrasePattern(text string) string {
	const separator = `[^0-9a-z\x{80}-\x{10FFFF}]`
	// ClickHouse는 정규식을 NUL까지만 분석해 뒤쪽을 무시할 수 있으므로 이스케이프한다.
	pattern := strings.ReplaceAll(regexp.QuoteMeta(lowerASCII(text)), "\x00", `\x00`)
	if r, _ := utf8.DecodeRuneInString(text); isTokenRune(r) {
		pattern = "(^|" + separator + ")" + pattern
	}
	if r, _ := utf8.DecodeLastRuneInString(text); isTokenRune(r) {
		pattern += "($|" + separator + ")"
	}
	return pattern
}

// lowerASCII는 ClickHouse의 lower처럼 ASCII 문자만 바꾼다.
func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, s)
}

// storableTime은 DateTime64(3)의 범위를 확인한다. 범위를 벗어난 값은 오류 없이 다른 시각이 된다.
func storableTime(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 1900 && year <= 2299
}
