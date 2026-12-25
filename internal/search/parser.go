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

// rawTerm은 괄호 하나이거나, 단어나 문구 또는 비교 하나다. 괄호의 짝은 Parse가 맞춘다.
type rawTerm struct {
	Paren *paren    `parser:"  @@"`
	Left  *word     `parser:"| @@"`
	Op    *operator `parser:"( @@"`
	Value *word     `parser:"  @@ )?"`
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

type paren struct {
	Pos   lexer.Position
	Value string `parser:"@Paren"`
}

type name struct {
	Pos   lexer.Position
	Value string `parser:"@Word"`
}

type argument struct {
	Pos      lexer.Position
	Distinct *distinct `parser:"  (?= 'dc' '(') @@"` // 있으면 Value는 비어 있다.
	Value    string    `parser:"| @(Word | String | Op)"`
}

func (a argument) word() word { return word{a.Pos, a.Value} }

// distinct는 명령에서 괄호를 쓸 수 있는 유일한 자리다.
type distinct struct {
	Fields []word `parser:"'dc' '(' @@* ')'"`
}

var (
	parser = participle.MustBuild[rawQuery](
		participle.Lexer(lexer.MustSimple([]lexer.SimpleRule{
			{Name: "Space", Pattern: `[\s\p{Z}]+`},
			{Name: "String", Pattern: `"(\\[\s\S]|[^"\\])*"`},
			{Name: "Op", Pattern: `!=|>=|<=|=|>|<`},
			{Name: "Pipe", Pattern: `\|`},
			{Name: "Paren", Pattern: `[()]`},
			{Name: "Word", Pattern: "[^\\s\\p{Z}\\p{Cc}\\p{Cf}\"“”‘’'`=!<>|()\\[\\]{}*?^~\\\\;,]+"},
			{Name: "Illegal", Pattern: `[\s\S]`},
		})),
		participle.Elide("Space"),
		participle.CaseInsensitive("Word"),
	)
	illegalToken = parser.Lexer().Symbols()["Illegal"]
	pipeToken    = parser.Lexer().Symbols()["Pipe"]
	parenToken   = parser.Lexer().Symbols()["Paren"]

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

// ParseGroupField는 stats의 by와 dc()에 쓸 수 있는 필드만 받는다. 오류에는 입력값이 없다.
func ParseGroupField(input string) (Field, error) {
	f, err := parseField(word{Value: input})
	if err == nil && !f.kind().groupable() {
		err = errors.New("this field cannot be used to group events or count distinct values")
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
	} else if tok.Type == parenToken {
		message = "parentheses can only group whole conditions; write a value here, in double quotes if it contains one"
	} else if strings.HasPrefix(tok.Value, `"`) {
		message = "a command name is expected after |"
	}
	return &offsetError{tok.Pos.Offset, message}
}

func describeIllegal(tok word) error {
	switch tok.Value {
	case `"`:
		return errorAt(tok, "the quoted text has no closing quote")
	case "*", "?", "^", "~", "[", "]", "{", "}":
		return errorAt(tok, "wildcards and regular expressions are not supported; use double quotes to search for this character")
	case "!":
		return errorAt(tok, "! is only allowed in field!=value; use NOT before a condition")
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

// parseTerms는 우선순위가 NOT, AND, OR 순인 조건을 읽는다.
func parseTerms(terms []rawTerm) ([]Condition, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	p := termParser{terms: terms}
	filter, err := p.or()
	if err == nil && len(p.terms) > 0 { // 짝이 없는 )에서만 먼저 멈춘다.
		err = errorAt(p.terms[0].first(), "this ) has no matching (")
	}
	// 오류가 여럿이면 앞에 있는 것을 알린다.
	var at, spacing *offsetError
	if errors.As(checkSpacing(terms), &spacing) && (!errors.As(err, &at) || spacing.offset <= at.offset) {
		err = spacing
	}
	if err != nil {
		return nil, err
	}
	return filter, nil
}

func (t rawTerm) first() word {
	if t.Paren != nil {
		return word(*t.Paren)
	}
	return *t.Left
}

// keyword는 AND, OR, NOT, (, ) 중 하나이며, 조건이면 빈 문자열이다.
func (t rawTerm) keyword() string {
	if t.Paren != nil {
		return t.Paren.Value
	}
	if upper := strings.ToUpper(t.Left.Value); t.Op == nil && slices.Contains([]string{"AND", "OR", "NOT"}, upper) {
		return upper
	}
	return ""
}

// checkSpacing은 붙여 쓴 조건을 거부한다. 괄호는 안쪽과 AND, OR, NOT에는 붙여 쓸 수 있다.
func checkSpacing(terms []rawTerm) error {
	end, previous := -1, "" // 앞 항목이 끝난 위치와 종류
	for _, t := range terms {
		tok, kind := t.first(), t.keyword()
		if tok.Pos.Offset == end {
			switch {
			case previous == "(" || kind == ")":
			case kind == "(" && previous != "" && previous != ")", previous == ")" && kind != "" && kind != "(":
			case kind == "(" || previous == ")":
				return errorAt(tok, "conditions must be separated by a space; use double quotes to search for ( or )")
			default:
				return errorAt(tok, `conditions must be separated by a space; write a quote inside quoted text as \"`)
			}
		}
		if t.Value != nil {
			tok = *t.Value
		}
		end, previous = tok.Pos.Offset+len(tok.Value), kind
	}
	return nil
}

type termParser struct {
	terms      []rawTerm // 아직 읽지 않은 항목
	conditions int
	depth      int // 열려 있는 괄호 수
}

// peek은 다음 항목의 종류다. 끝이면 ")"와 같이 다룬다.
func (p *termParser) peek() string {
	if len(p.terms) == 0 {
		return ")"
	}
	return p.terms[0].keyword()
}

func (p *termParser) next() rawTerm {
	t := p.terms[0]
	p.terms = p.terms[1:]
	return t
}

// or는 끝이나 )까지 읽는다. 결과는 AND로 잇는 조건이라, 괄호로 묶은 AND는 바깥의 AND와 합쳐진다.
func (p *termParser) or() ([]Condition, error) {
	var alternatives [][]Condition
	for {
		conds, err := p.and()
		if err != nil {
			return nil, err
		}
		alternatives = append(alternatives, conds)
		if p.peek() != "OR" {
			break
		}
		if tok := p.next().first(); p.peek() == ")" {
			return nil, errorAt(tok, "OR needs a condition on both sides")
		}
	}
	if len(alternatives) == 1 {
		return alternatives[0], nil
	}
	return []Condition{{Op: OpOr, Value: alternatives}}, nil
}

func (p *termParser) and() ([]Condition, error) {
	var all []Condition
	for {
		conds, err := p.not()
		if err != nil {
			return nil, err
		}
		all = append(all, conds...)
		switch p.peek() {
		case "OR", ")":
			return all, nil
		case "AND":
			if tok := p.next().first(); p.peek() == ")" {
				return nil, errorAt(tok, "AND needs a condition on both sides")
			}
		}
	}
}

// not은 조건 하나나 괄호 하나를 앞의 NOT과 함께 읽는다. 거듭 쓴 NOT은 홀수 번일 때만 뜻이 있어 깊어지지 않는다.
func (p *termParser) not() ([]Condition, error) {
	negated := false
	for p.peek() == "NOT" {
		if tok := p.next().first(); p.peek() == ")" {
			return nil, errorAt(tok, "NOT needs a condition after it")
		}
		negated = !negated
	}
	conds, err := p.primary()
	if err != nil || !negated {
		return conds, err
	}
	return []Condition{{Op: OpNot, Value: conds}}, nil
}

// primary는 읽을 항목이 있을 때만 부른다.
func (p *termParser) primary() ([]Condition, error) {
	t := p.next()
	tok := t.first()
	switch kind := t.keyword(); kind {
	case "AND", "OR":
		return nil, errorAt(tok, "%s needs a condition on both sides", kind)
	case ")":
		return nil, errorAt(tok, "this ) has no matching (")
	case "(":
		if p.depth == MaxDepth {
			return nil, errorAt(tok, "parentheses are nested more than %d levels deep", MaxDepth)
		}
		if len(p.terms) == 0 {
			return nil, errorAt(tok, "this ( has no matching )")
		}
		if p.peek() == ")" {
			return nil, errorAt(tok, "there is no condition inside the parentheses")
		}
		p.depth++
		conds, err := p.or()
		if err != nil {
			return nil, err
		}
		if len(p.terms) == 0 {
			return nil, errorAt(tok, "this ( has no matching )")
		}
		p.next()
		p.depth--
		return conds, nil
	}
	if p.conditions == MaxConditions {
		return nil, errorAt(tok, "the query exceeds %d conditions", MaxConditions)
	}
	p.conditions++
	c, err := parseCondition(t)
	return []Condition{c}, err
}

func parseCondition(t rawTerm) (Condition, error) {
	if t.Op == nil {
		text, err := tokenText(*t.Left)
		if err == nil && !hasToken(text) {
			err = errorAt(*t.Left, "the search text needs at least one letter or digit")
		}
		return Condition{Field{Name: "message"}, OpText, text}, err
	}
	field, err := parseField(*t.Left)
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
			return errorAt(word(c.Name), "stats without by returns a single number, so it cannot be sorted or limited")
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
	if len(args) == 0 || args[0].Distinct == nil && !strings.EqualFold(args[0].Value, "count") ||
		len(args) != 1 && (len(args) != 3 || !strings.EqualFold(args[1].Value, "by")) {
		return nil, errorAt(word(c.Name), "use stats count or stats dc(<field>), optionally with by <field>")
	}
	var stats Stats
	if d := args[0].Distinct; d != nil {
		if len(d.Fields) != 1 {
			return nil, errorAt(args[0].word(), "dc needs exactly one field, as in dc(src_ip)")
		}
		field, err := parseField(d.Fields[0])
		if err != nil {
			return nil, err
		}
		if !field.kind().groupable() {
			return nil, errorAt(d.Fields[0], "stats cannot count distinct values of this field")
		}
		stats.Distinct = &field
	}
	if len(args) == 1 {
		return &stats, nil
	}
	field, err := parseField(args[2].word())
	if err != nil {
		return nil, err
	}
	if !field.kind().groupable() {
		return nil, errorAt(args[2].word(), "stats cannot group by this field")
	}
	stats.By = &field
	return &stats, nil
}

func parseSort(c rawCommand, stats *Stats) (*Sort, error) {
	if len(c.Args) != 2 {
		return nil, errorAt(word(c.Name), "use sort <field> asc or sort <field> desc")
	}
	tok, direction := c.Args[0].word(), c.Args[1].word()
	desc := strings.EqualFold(direction.Value, "desc")
	if !desc && !strings.EqualFold(direction.Value, "asc") {
		return nil, errorAt(direction, "the sort direction must be asc or desc")
	}
	if stats != nil && tok.Value == stats.result().Name {
		return &Sort{stats.result(), desc}, nil
	}
	field, err := parseField(tok)
	if err != nil {
		return nil, err
	}
	if stats != nil && field != *stats.By {
		return nil, errorAt(tok, "after stats, sort by %s or the grouped field", stats.result().Name)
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
		return 0, errorAt(c.Args[0].word(), "limit must be an integer between 1 and %d", MaxLimit)
	}
	return int(n), nil
}
