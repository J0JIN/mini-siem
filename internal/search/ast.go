// Package search는 검색 DSL을 검증된 AST로 바꾸고, AST를 ClickHouse SQL로 바꾼다.
package search

import (
	"slices"
	"strings"
	"unicode"
)

const (
	// 이스케이프로 두 배가 된 최대 길이의 필드 값(1,024바이트)도 필드 이름과 함께 들어간다.
	MaxQueryBytes = 4096
	MaxConditions = 50
	// 괄호를 겹칠 수 있는 깊이다. ClickHouse의 max_parser_depth(1,000)에는 한참 못 미친다.
	MaxDepth = 32
	MaxLimit = 1000

	// 수집할 때 허용하는 attributes의 최대 중첩과 같다.
	maxPathDepth = 32
)

// Query는 Parse가 검증한 검색식이다. Filter의 조건은 모두 AND로 결합한다.
type Query struct {
	Filter []Condition // 비어 있으면 모든 이벤트다.
	Stats  *Stats      // nil이면 이벤트 목록이다.
	Sort   *Sort       // nil이면 목록은 최신순, 집계는 건수 내림차순이다.
	Limit  int         // 0이면 | limit이 없다.
}

// Paged는 결과를 Position으로 이어 읽을 수 있는지 알린다. 상한이 없고 시각으로 정렬한 이벤트 목록만 그렇다.
func (q Query) Paged() bool {
	return q.Stats == nil && q.Limit == 0 && (q.Sort == nil || q.Sort.Field.Name == "timestamp")
}

// Condition의 Value는 필드에 따라 string, uint8(severity), time.Time, netip.Addr 중 하나다.
// 빈 문자열과 빈 netip.Addr는 값이 없다는 뜻이다.
// OpOr와 OpNot은 다른 조건을 묶으며 Field를 쓰지 않는다. Value는 아래에 적은 타입이다.
type Condition struct {
	Field Field
	Op    Op
	Value any
}

// Field의 Path는 attributes에서만 쓰며, "http.status"처럼 점으로 이은 경로다.
type Field struct {
	Name string
	Path string
}

type Op string

const (
	OpEqual        Op = "="
	OpNotEqual     Op = "!="
	OpGreater      Op = ">"
	OpGreaterEqual Op = ">="
	OpLess         Op = "<"
	OpLessEqual    Op = "<="
	// OpText는 message에서 단어나 문구를 찾는다.
	OpText Op = "text"
	// OpOr의 Value는 [][]Condition이다. 안쪽 목록을 AND로 묶은 것 가운데 하나라도 맞으면 된다.
	OpOr Op = "or"
	// OpNot의 Value는 []Condition이다. 모두 맞는 이벤트의 여집합이다.
	OpNot Op = "not"
)

// Stats는 이벤트 수나, Distinct가 있으면 그 필드의 서로 다른 값의 수를 센다. By가 nil이면 전체에서 센다.
type Stats struct {
	By       *Field
	Distinct *Field
}

// result는 센 수를 가리키는 이름이다. 정렬과 SQL의 별칭에 함께 쓴다.
func (s Stats) result() Field {
	if s.Distinct != nil {
		return distinctField
	}
	return countField
}

// Sort의 Field는 집계에서 센 수를 뜻하는 countField나 distinctField일 수 있다.
type Sort struct {
	Field Field
	Desc  bool
}

var (
	countField    = Field{Name: "count"}
	distinctField = Field{Name: "dc"}
)

type fieldKind int

const (
	kindString fieldKind = iota + 1
	kindMessage
	kindSeverity
	kindTime
	kindIP
	kindUUID
	kindTags
	kindAttributes
)

// fields는 검색할 수 있는 필드의 전부다. 이름은 events 테이블의 컬럼 이름과 같다.
// tenant_id는 호출자만 정하고 raw는 검색 대상이 아니므로 넣지 않는다.
var fields = map[string]fieldKind{
	"id":           kindUUID,
	"timestamp":    kindTime,
	"ingested_at":  kindTime,
	"source_type":  kindString,
	"source":       kindString,
	"host":         kindString,
	"severity":     kindSeverity,
	"category":     kindString,
	"action":       kindString,
	"message":      kindMessage,
	"src_ip":       kindIP,
	"dst_ip":       kindIP,
	"username":     kindString,
	"process_name": kindString,
	"event_code":   kindString,
	"tags":         kindTags,
	"attributes":   kindAttributes,
}

// kind는 허용하지 않는 필드에 0을 반환한다.
func (f Field) kind() fieldKind {
	k := fields[f.Name]
	if (k == kindAttributes) != (f.Path != "") || f.Path != "" && !validPath(f.Path) {
		return 0
	}
	return k
}

func (k fieldKind) ranged() bool { return k == kindSeverity || k == kindTime }

func (k fieldKind) sortable() bool {
	return k == kindString || k == kindIP || k == kindSeverity || k == kindTime
}

// groupable은 stats의 by와 dc()에 쓸 수 있는 필드다.
func (k fieldKind) groupable() bool {
	return k == kindString || k == kindIP || k == kindSeverity || k == kindAttributes
}

// validPath는 path에 이름으로 쓸 문자만 허용한다. ClickHouse는 백틱이 든 이름을 타입이나 하위 객체를 고르는 문법으로 읽고,
// __special_subcolumn으로 시작하는 이름은 조건에 맞지 않는 행의 path까지 모아 돌려준다.
func validPath(path string) bool {
	if strings.HasPrefix(path, "__special_subcolumn") {
		return false
	}
	parts := strings.Split(path, ".")
	return len(parts) <= maxPathDepth && !slices.ContainsFunc(parts, func(part string) bool {
		return part == "" || strings.ContainsFunc(part, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !strings.ContainsRune("_-@", r)
		})
	})
}

// hasToken은 ClickHouse의 splitByNonAlpha가 s에서 토큰을 하나라도 만드는지 확인한다.
func hasToken(s string) bool {
	return strings.ContainsFunc(s, isTokenRune)
}

// isTokenRune은 splitByNonAlpha의 기준과 같다. ASCII가 아닌 문자는 문장 부호라도 단어의 일부다.
func isTokenRune(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > unicode.MaxASCII
}
