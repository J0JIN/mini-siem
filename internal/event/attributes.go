package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"
)

var (
	errDuplicateKey  = errors.New("has a duplicate key in one object")
	errDuplicatePath = errors.New(`has keys that expand to the same path, such as "a.b" and "a":{"b"}`)
	errNumberRange   = errors.New("has a number that is too long or outside the 64-bit integer or float range")
	errMixedArray    = errors.New("has nested arrays mixing negative integers with integers above the signed 64-bit range")
	errPathBytes     = errors.New("has too many values under long keys")
)

const (
	minPathBytes = 256 << 10
	// ClickHouse는 배열 안의 객체마다 JSON 컬럼의 행을 하나씩 만든다. 키가 제각각이면 {"x":1} 하나에 약 2KiB를 쓴다.
	arrayObjectBytes = 2 << 10
)

// checkAttributes는 ClickHouse JSON 컬럼이 거부하는 객체를 찾는다. 통과시키면 insert batch 전체가 실패한다.
// 날짜형 문자열은 검사하지 않는다. input_format_try_infer_dates=0과 input_format_try_infer_datetimes=0으로
// insert한다고 전제하며, 추론을 켜면 일부 문자열이 batch를 실패시키거나 다른 값으로 저장된다.
// data는 깊이를 제한한 유효한 JSON 객체여야 한다. overhead는 Event.AttributesOverhead다.
func checkAttributes(data []byte) (overhead int, err error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	// ClickHouse는 값마다 상위 키를 모두 이어 붙인 path를 만든다. 긴 키 하나에 값이 많으면
	// 256KiB 입력이 수 GiB로 늘어나므로 path 길이의 합을 입력 크기에 비례하게 제한한다.
	// 하한은 작은 이벤트의 긴 키를 위한 것이다. 최대 건수인 요청 하나가 하한을 모두 채우면 약 2.5GiB다.
	limit := max(maxJSONDepth*len(data), minPathBytes)
	c := attributeChecker{dec: dec, pathBytes: limit}
	err = c.value("", nil, nil)
	return limit - c.pathBytes + c.arrayObjects*arrayObjectBytes, err
}

type attributeChecker struct {
	dec       *json.Decoder
	pathBytes int // 더 만들 수 있는 path 길이의 합
	// 배열의 원소인 객체 수
	arrayObjects int
}

// arrayNumbers는 가장 바깥 배열 하나에 든 정수의 종류다. 원소인 객체의 안쪽은 따로 센다.
type arrayNumbers struct {
	nested, negative, unsigned bool
}

// value는 다음 값 하나를 읽는다. paths는 path를 공유하는 최상위 객체에서 이미 값이 있는 path이며,
// 배열의 원소와 최상위 값은 nil을 받아 새로 시작한다.
// array는 이 값을 담은 배열이다. 배열의 원소가 아니면 nil이다.
func (c *attributeChecker) value(path string, paths map[string]struct{}, array *arrayNumbers) error {
	tok, err := c.dec.Token()
	if err != nil {
		return err
	}
	if n, ok := tok.(json.Number); ok {
		if !storableNumber(n.String()) {
			return errNumberRange
		}
		if array != nil && !strings.ContainsAny(n.String(), ".eE") {
			if n[0] == '-' {
				array.negative = true
			} else if _, err := n.Int64(); err != nil {
				array.unsigned = true
			}
		}
	}
	if tok == json.Delim('{') {
		if array != nil {
			c.arrayObjects++
		}
		return c.object(path, paths)
	}

	// 배열은 원소와 관계없이 path 하나의 값이다. null과 빈 객체는 저장되지 않아 충돌하지 않는다.
	if paths != nil && tok != nil {
		if _, dup := paths[path]; dup {
			return errDuplicatePath
		}
		paths[path] = struct{}{}
	}
	if tok == json.Delim('[') {
		outermost := array == nil
		if outermost {
			array = &arrayNumbers{}
		} else {
			array.nested = true
		}
		for c.dec.More() {
			if err := c.value("", nil, array); err != nil {
				return err
			}
		}
		// ClickHouse는 안쪽 배열들의 타입을 합칠 때 음수가 있었다는 정보를 잃고 UInt64를 골라 실패한다.
		// 순서에 따라 저장되는 경우가 더 많지만, 드문 조합이라 구분하지 않고 모두 거부한다. 평면 배열은 항상 저장된다.
		if outermost && array.nested && array.negative && array.unsigned {
			return errMixedArray
		}
		_, err = c.dec.Token()
	}
	return err
}

func (c *attributeChecker) object(path string, paths map[string]struct{}) error {
	prefix := path + "."
	if paths == nil {
		prefix, paths = "", map[string]struct{}{}
	}
	keys := map[string]struct{}{}
	for c.dec.More() {
		tok, err := c.dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		if _, dup := keys[key]; dup {
			return errDuplicateKey
		}
		keys[key] = struct{}{}
		if c.pathBytes -= len(prefix) + len(key); c.pathBytes < 0 {
			return errPathBytes
		}
		if err := c.value(prefix+key, paths, nil); err != nil {
			return err
		}
	}
	_, err := c.dec.Token()
	return err
}

// storableNumber는 ClickHouse가 정수 표기를 Int64나 UInt64로, 나머지를 Float64로 읽을 수 있는지 확인한다.
func storableNumber(s string) bool {
	// ParseFloat는 10만 이상의 지수를 잘라 읽는다. 가수가 그만큼 길면 범위를 넘는 수도 통과하므로 길이를 제한한다.
	if len(s) > maxFieldBytes {
		return false
	}
	if strings.ContainsAny(s, ".eE") {
		_, err := strconv.ParseFloat(s, 64)
		return err == nil
	}
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return true
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// hasLoneSurrogate는 유효한 JSON에 짝 없는 surrogate escape가 있는지 확인한다.
// encoding/json은 이를 오류 없이 U+FFFD로 바꾸고, ClickHouse는 거부한다.
func hasLoneSurrogate(data []byte) bool {
	// unit은 i에서 시작하는 \uXXXX의 값이다. 다른 내용이면 0이다.
	unit := func(i int) rune {
		if i+6 > len(data) || data[i] != '\\' || data[i+1] != 'u' {
			return 0
		}
		n, _ := strconv.ParseUint(string(data[i+2:i+6]), 16, 16)
		return rune(n)
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		if r := unit(i); utf16.IsSurrogate(r) {
			if utf16.DecodeRune(r, unit(i+6)) == '\uFFFD' {
				return true
			}
			i += 6
		}
		i++ // escape된 문자를 건너뛴다.
	}
	return false
}
