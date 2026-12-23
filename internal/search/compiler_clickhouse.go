package search

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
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

// 원문인 raw는 이벤트마다 최대 256KiB라 목록에서 읽지 않는다.
const eventColumns = "id, tenant_id, timestamp, ingested_at, source_type, source, host, severity, category, action, " +
	"message, src_ip, dst_ip, username, process_name, event_code, tags, attributes"

// Compile은 검색식 전체를 실행할 SELECT 문을 만든다.
// 이벤트 목록은 eventColumns를, 집계는 key(그룹이 있을 때)와 count를 반환한다. 그룹의 key에서 값이 없는 IP는 NULL이고 나머지는 빈 문자열이다.
func Compile(q Query, scope Scope) (Statement, error) {
	c := compiler{params: map[string]string{}}
	where, err := c.where(q.Filter, scope)
	if err != nil {
		return Statement{}, err
	}
	if q.Stats != nil && q.Stats.By == nil {
		return Statement{"SELECT count() AS count FROM events WHERE " + where, c.params}, nil
	}

	columns, group, order := eventColumns, "", "timestamp DESC, id DESC"
	if q.Stats != nil {
		if !q.Stats.By.kind().groupable() {
			return Statement{}, errInvalidQuery
		}
		columns = c.column(*q.Stats.By) + " AS key, count() AS count"
		group = " GROUP BY key"
		order = "count DESC, key ASC"
	}
	if q.Sort != nil {
		direction := " ASC"
		if q.Sort.Desc {
			direction = " DESC"
		}
		switch f := q.Sort.Field; {
		case q.Stats != nil && f == countField:
			order = "count" + direction + ", key ASC"
		case q.Stats != nil && f == *q.Stats.By:
			order = "key" + direction
		case q.Stats != nil || !f.kind().sortable():
			return Statement{}, errInvalidQuery
		case f.Name == "timestamp":
			order = "timestamp" + direction + ", id" + direction
		default:
			order = f.Name + direction + ", timestamp DESC, id DESC"
		}
	}
	if q.Limit < 1 || q.Limit > MaxLimit {
		return Statement{}, errInvalidQuery
	}
	return Statement{
		SQL: "SELECT " + columns + " FROM events WHERE " + where + group + " ORDER BY " + order +
			" LIMIT " + c.bind("UInt64", strconv.Itoa(q.Limit)),
		Params: c.params,
	}, nil
}

// CompileFilter는 같은 조건으로 전체 건수나 히스토그램을 구할 때 WHERE 뒤에 넣을 식을 만든다.
func CompileFilter(filter []Condition, scope Scope) (Statement, error) {
	c := compiler{params: map[string]string{}}
	where, err := c.where(filter, scope)
	if err != nil {
		return Statement{}, err
	}
	return Statement{where, c.params}, nil
}

// errInvalidQuery는 Parse를 거치지 않은 AST에서만 나온다.
var errInvalidQuery = errors.New("search: query was not validated by Parse")

type compiler struct {
	params map[string]string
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
	case !storableTime(from) || !storableTime(to):
		return "", errors.New("search: time range is required and must be between 1900 and 2299")
	case !from.Before(to):
		return "", errors.New("search: time range is empty")
	case len(filter) > MaxConditions:
		return "", errInvalidQuery
	}

	parts := []string{
		"tenant_id = " + c.bind("String", scope.TenantID),
		"timestamp >= " + c.bindTime(from),
		"timestamp < " + c.bindTime(to),
	}
	for _, cond := range filter {
		part, err := c.condition(cond)
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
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

// condition은 AND로 이을 수 있는 식 하나를 만든다. != 는 값이 없는 이벤트도 포함해 =의 정확한 여집합이 된다.
func (c *compiler) condition(cond Condition) (string, error) {
	kind := cond.Field.kind()
	if cond.Op == OpText {
		text, ok := cond.Value.(string)
		if !ok || kind != kindMessage || !hasToken(text) {
			return "", errInvalidQuery
		}
		return c.text(text), nil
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
func (c *compiler) text(text string) string {
	p := c.bind("String", text)
	// text index로 모든 단어가 든 행만 남긴다. 인덱스의 전처리가 적용되도록 message를 그대로 넘긴다.
	expr := "hasAllTokens(message, " + p + ")"
	if !strings.ContainsFunc(text, func(r rune) bool { return !isTokenRune(r) }) {
		return expr // 단어 하나면 이것으로 정확하다.
	}
	// hasPhrase는 10.0.0.1이 10.0.0.12에 걸리지 않게 단어 경계를, position은 단어 사이의 문자를 확인한다.
	// hasPhrase는 인덱스를 쓰지 않을 때 전처리를 적용하지 않으므로 직접 소문자로 바꾼다.
	return fmt.Sprintf("%s AND hasPhrase(lower(message), lower(%s)) AND positionCaseInsensitive(message, %s) > 0", expr, p, p)
}

// storableTime은 DateTime64(3)의 범위를 확인한다. 범위를 벗어난 값은 오류 없이 다른 시각이 된다.
func storableTime(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 1900 && year <= 2299
}
