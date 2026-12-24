package search

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/participle/v2"
	"github.com/alecthomas/participle/v2/lexer"
)

// SyntaxError는 사용자가 고칠 수 있는 검색식 오류다. Message에는 입력값을 담지 않는다.
type SyntaxError struct {
	Position int // 1부터 세는 문자 위치
	Message  string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("position %d: %s", e.Position, e.Message)
}

// 문법은 토큰의 배열만 정한다. 필드와 값의 검증은 위치와 이유를 알리기 위해 Parse가 한다.
type rawQuery struct {
	Terms    []rawTerm    `parser:"@@*"`
	Commands []rawCommand `parser:"( Pipe @@ )*"`
}

type rawTerm struct {
	Left  word      `parser:"@@"`
	Op    *operator `parser:"( @@"`
	Value *word     `parser:"@@ )?"`
}

type rawCommand struct {
	Name name       `parser:"@@"`
	Args []argument `parser:"@@*"`
}

// 아래 타입은 받는 토큰만 다르다. 구조가 같아 서로 변환할 수 있다.
type word struct {
	Pos   lexer.Position
	Value string `parser:"@(Word | String)"`
}

type operator struct {
	Pos   lexer.Position
	Value string `parser:"@Op"`
}

type name struct {
	Pos   lexer.Position
	Value string `parser:"@Word"`
}

type argument struct {
	Pos   lexer.Position
	Value string `parser:"@(Word | String | Op)"`
}

var (
	parser = participle.MustBuild[rawQuery](
		participle.Lexer(lexer.MustSimple([]lexer.SimpleRule{
			{Name: "Space", Pattern: `[\s\p{Z}]+`},
			{Name: "String", Pattern: `"(\\[\s\S]|[^"\\])*"`},
			{Name: "Op", Pattern: `!=|>=|<=|=|>|<`},
			{Name: "Pipe", Pattern: `\|`},
			{Name: "Word", Pattern: "[^\\s\\p{Z}\\p{Cc}\\p{Cf}\"“”‘’'`=!<>|()\\[\\]{}*?^~\\\\;,]+"},
			{Name: "Illegal", Pattern: `[\s\S]`},
		})),
		participle.Elide("Space"),
	)
	illegalToken = parser.Lexer().Symbols()["Illegal"]
	pipeToken    = parser.Lexer().Symbols()["Pipe"]

	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	fieldNames  = strings.Join(slices.Sorted(maps.Keys(fields)), ", ")
)

// Parse는 검색식을 검증된 AST로 바꾼다. 오류는 항상 *SyntaxError다.
func Parse(input string) (Query, error) { return parseChecked(input, false) }

// ParseFilter는 Parse와 같지만 | 뒤의 명령을 거부한다.
func ParseFilter(input string) ([]Condition, error) {
	q, err := parseChecked(input, true)
	return q.Filter, err
}

// ParseGroupField는 stats count by에 쓸 수 있는 필드만 받는다. 오류에는 입력값이 없다.
func ParseGroupField(input string) (Field, error) {
	f, err := parseField(word{Value: input})
	if err == nil && !f.kind().groupable() {
		err = errors.New("events cannot be grouped by this field")
	}
	return f, err
}

func parseChecked(input string, filterOnly bool) (Query, error) {
	if len(input) > MaxQueryBytes {
		return Query{}, &SyntaxError{1, fmt.Sprintf("the query exceeds %d bytes", MaxQueryBytes)}
	}
	if !utf8.ValidString(input) {
		return Query{}, &SyntaxError{1, "the query is not valid UTF-8"}
	}
	q, err := parse(input, filterOnly)
	if err != nil {
		// 라이브러리의 오류 문구는 내부 문법을 드러내므로 위치와 토큰만 쓴다.
		var at *offsetError
		var unexpected *participle.UnexpectedTokenError
		switch {
		case errors.As(err, &at):
		case errors.As(err, &unexpected):
			at = describeUnexpected(unexpected.Unexpected)
		default:
			at = &offsetError{0, "the query cannot be parsed"}
		}
		return Query{}, &SyntaxError{utf8.RuneCountInString(input[:at.offset]) + 1, at.message}
	}
	return q, nil
}

// offsetError의 offset은 입력의 바이트 위치다.
type offsetError struct {
	offset  int
	message string
}

func (e *offsetError) Error() string { return e.message }

func errorAt(tok word, format string, args ...any) error {
	return &offsetError{tok.Pos.Offset, fmt.Sprintf(format, args...)}
}

func describeUnexpected(tok lexer.Token) *offsetError {
	message := "an operator needs a field on its left and a value on its right"
	if tok.EOF() {
		message = "the query ends where a value or a command is expected"
	} else if tok.Type == pipeToken {
		message = "a value or a command is expected before |"
	} else if strings.HasPrefix(tok.Value, `"`) {
		message = "a command name is expected after |"
	}
	return &offsetError{tok.Pos.Offset, message}
}

func describeIllegal(tok word) error {
	switch tok.Value {
	case `"`:
		return errorAt(tok, "the quoted text has no closing quote")
	case "(", ")":
		return errorAt(tok, "parentheses and functions are not supported")
	case "*", "?", "^", "~", "[", "]", "{", "}":
		return errorAt(tok, "wildcards and regular expressions are not supported; use double quotes to search for this character")
	case "!":
		return errorAt(tok, "NOT is not supported; use field!=value")
	case "'", "`", "“", "”", "‘", "’":
		return errorAt(tok, `only straight double quotes (") can quote text`)
	}
	return errorAt(tok, "this character is only allowed inside double quotes")
}

func parse(input string, filterOnly bool) (Query, error) {
	tokens, err := parser.Lexer().Lex("", strings.NewReader(input))
	if err != nil {
		return Query{}, err
	}
	// 첫 오류에서 멈춘다. 끝까지 읽으면 닫히지 않은 따옴표마다 나머지를 다시 훑어 길이의 제곱만큼 걸린다.
	for {
		tok, err := tokens.Next()
		if err != nil {
			return Query{}, err
		}
		if tok.Type == illegalToken {
			return Query{}, describeIllegal(word{tok.Pos, tok.Value})
		}
		if tok.EOF() {
			break
		}
	}
	raw, err := parser.ParseString("", input)
	if err != nil {
		return Query{}, err
	}

	if filterOnly && len(raw.Commands) > 0 {
		return Query{}, errorAt(word(raw.Commands[0].Name), "commands after | are not allowed here; write only conditions")
	}
	var q Query
	if q.Filter, err = parseTerms(raw.Terms); err != nil {
		return Query{}, err
	}
	if err := parseCommands(&q, raw.Commands); err != nil {
		return Query{}, err
	}
	return q, nil
}

func quoted(tok word) bool { return strings.HasPrefix(tok.Value, `"`) }

func parseTerms(terms []rawTerm) ([]Condition, error) {
	var filter []Condition
	var and *word // 뒤에 조건이 와야 하는 AND
	end := -1     // 앞 조건이 끝난 위치
	for _, t := range terms {
		if t.Left.Pos.Offset == end {
			return nil, errorAt(t.Left, `conditions must be separated by a space; write a quote inside quoted text as \"`)
		}
		last := t.Left
		if t.Value != nil {
			last = *t.Value
		}
		end = last.Pos.Offset + len(last.Value)

		if t.Op == nil {
			switch strings.ToUpper(t.Left.Value) {
			case "AND":
				if len(filter) == 0 || and != nil {
					return nil, errorAt(t.Left, "AND needs a condition on both sides")
				}
				and = &t.Left
				continue
			case "OR", "NOT":
				return nil, errorAt(t.Left, "OR and NOT are not supported; use double quotes to search for the word")
			}
		}
		if len(filter) == MaxConditions {
			return nil, errorAt(t.Left, "the query exceeds %d conditions", MaxConditions)
		}
		c, err := parseCondition(t)
		if err != nil {
			return nil, err
		}
		filter = append(filter, c)
		and = nil
	}
	if and != nil {
		return nil, errorAt(*and, "AND needs a condition on both sides")
	}
	return filter, nil
}

func parseCondition(t rawTerm) (Condition, error) {
	if t.Op == nil {
		text, err := tokenText(t.Left)
		if err == nil && !hasToken(text) {
			err = errorAt(t.Left, "the search text needs at least one letter or digit")
		}
		return Condition{Field{Name: "message"}, OpText, text}, err
	}
	field, err := parseField(t.Left)
	if err != nil {
		return Condition{}, err
	}
	op := Op(t.Op.Value)
	if op != OpEqual && op != OpNotEqual && !field.kind().ranged() {
		return Condition{}, errorAt(word(*t.Op), "this field only supports = and !=")
	}
	// "username= AND host=x"처럼 값을 빠뜨린 식이 다른 뜻으로 실행되지 않게 한다.
	if slices.Contains([]string{"AND", "OR", "NOT"}, strings.ToUpper(t.Value.Value)) {
		return Condition{}, errorAt(*t.Value, "a value is expected; use double quotes if the value is the word AND, OR or NOT")
	}
	value, err := parseValue(field.kind(), *t.Value)
	return Condition{field, op, value}, err
}

func parseField(tok word) (Field, error) {
	if quoted(tok) {
		return Field{}, errorAt(tok, "a field name cannot be quoted")
	}
	f := Field{Name: tok.Value}
	if path, ok := strings.CutPrefix(tok.Value, "attributes."); ok {
		f = Field{Name: "attributes", Path: path}
	}
	if f.kind() == 0 {
		if f.Name == "attributes" {
			return Field{}, errorAt(tok, "write an attribute as attributes.<path>; a path is up to %d names of letters, digits, _, - and @ joined by dots", maxPathDepth)
		}
		return Field{}, errorAt(tok, "unknown field; use one of %s", fieldNames)
	}
	return f, nil
}

func parseValue(kind fieldKind, tok word) (any, error) {
	text, err := tokenText(tok)
	if err != nil {
		return nil, err
	}
	switch kind {
	case kindSeverity:
		n, err := strconv.ParseUint(text, 10, 8)
		if err != nil || n < 1 || n > 5 {
			return nil, errorAt(tok, "severity must be an integer between 1 and 5")
		}
		return uint8(n), nil
	case kindTime:
		t, err := time.Parse(time.RFC3339, text)
		if err != nil || !storableTime(t) || !t.Equal(t.Truncate(time.Millisecond)) {
			return nil, errorAt(tok, "the time must be an RFC 3339 datetime with at most millisecond precision, such as 2026-01-31T09:00:00Z")
		}
		return t.UTC(), nil
	case kindIP:
		if text == "" {
			return netip.Addr{}, nil
		}
		ip, err := netip.ParseAddr(text)
		if err != nil || ip.Zone() != "" {
			return nil, errorAt(tok, "the value must be a single IPv4 or IPv6 address")
		}
		return ip.Unmap(), nil
	case kindUUID:
		text = strings.ToLower(text)
		if !uuidPattern.MatchString(text) {
			return nil, errorAt(tok, "id must be a UUID")
		}
	}
	return text, nil
}

// tokenText는 따옴표를 벗긴다. 따옴표 안에서는 \"와 \\만 이스케이프다.
func tokenText(tok word) (string, error) {
	if !quoted(tok) {
		return tok.Value, nil
	}
	body := tok.Value[1 : len(tok.Value)-1]
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' {
			i++ // 문법상 역슬래시 뒤에는 항상 문자가 있다.
			if body[i] != '"' && body[i] != '\\' {
				return "", &offsetError{tok.Pos.Offset + i, `write a backslash inside quoted text as \\`}
			}
		}
		b.WriteByte(body[i])
	}
	return b.String(), nil
}

// parseCommands는 stats, sort, limit을 이 순서로 한 번씩만 받는다. 순서를 바꾸면 결과의 뜻이 달라지기 때문이다.
func parseCommands(q *Query, commands []rawCommand) error {
	order := []string{"stats", "sort", "limit"}
	next := 0
	for _, c := range commands {
		i := slices.Index(order, strings.ToLower(c.Name.Value))
		if i < 0 {
			return errorAt(word(c.Name), "unknown command; use stats, sort or limit")
		}
		if i < next {
			return errorAt(word(c.Name), "commands must appear once each, in the order stats, sort, limit")
		}
		next = i + 1
		if i > 0 && q.Stats != nil && q.Stats.By == nil {
			return errorAt(word(c.Name), "stats count returns a single number, so it cannot be sorted or limited")
		}

		var err error
		switch i {
		case 0:
			q.Stats, err = parseStats(c)
		case 1:
			q.Sort, err = parseSort(c, q.Stats)
		case 2:
			q.Limit, err = parseLimit(c)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func parseStats(c rawCommand) (*Stats, error) {
	args := c.Args
	if len(args) == 0 || !strings.EqualFold(args[0].Value, "count") ||
		len(args) != 1 && (len(args) != 3 || !strings.EqualFold(args[1].Value, "by")) {
		return nil, errorAt(word(c.Name), "use stats count or stats count by <field>")
	}
	if len(args) == 1 {
		return &Stats{}, nil
	}
	field, err := parseField(word(args[2]))
	if err != nil {
		return nil, err
	}
	if !field.kind().groupable() {
		return nil, errorAt(word(args[2]), "stats cannot group by this field")
	}
	return &Stats{By: &field}, nil
}

func parseSort(c rawCommand, stats *Stats) (*Sort, error) {
	if len(c.Args) != 2 {
		return nil, errorAt(word(c.Name), "use sort <field> asc or sort <field> desc")
	}
	tok, direction := word(c.Args[0]), word(c.Args[1])
	desc := strings.EqualFold(direction.Value, "desc")
	if !desc && !strings.EqualFold(direction.Value, "asc") {
		return nil, errorAt(direction, "the sort direction must be asc or desc")
	}
	if stats != nil && tok.Value == countField.Name {
		return &Sort{countField, desc}, nil
	}
	field, err := parseField(tok)
	if err != nil {
		return nil, err
	}
	if stats != nil && field != *stats.By {
		return nil, errorAt(tok, "after stats, sort by count or the grouped field")
	}
	if stats == nil && !field.kind().sortable() {
		return nil, errorAt(tok, "events cannot be sorted by this field")
	}
	return &Sort{field, desc}, nil
}

func parseLimit(c rawCommand) (int, error) {
	if len(c.Args) != 1 {
		return 0, errorAt(word(c.Name), "use limit <number>")
	}
	n, err := strconv.ParseUint(c.Args[0].Value, 10, 16)
	if err != nil || n < 1 || n > MaxLimit {
		return 0, errorAt(word(c.Args[0]), "limit must be an integer between 1 and %d", MaxLimit)
	}
	return int(n), nil
}
