package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

// MaxBulkEvents는 요청 하나에 담을 수 있는 최대 이벤트 수다.
const MaxBulkEvents = 10_000

var (
	ErrEmptyBulk     = errors.New("bulk request has no events")
	ErrTooManyEvents = errors.New("bulk request has too many events")
	ErrMalformedBulk = errors.New("bulk request is not a valid JSON array")
)

// Rejection은 일괄 요청에서 거부된 이벤트다. Index는 0부터 시작하며 NDJSON의 빈 줄은 세지 않는다.
type Rejection struct {
	Index  int             `json:"index"`
	Errors ValidationError `json:"errors"`
}

// ParseBulk는 JSON 배열 또는 NDJSON을 읽는다. 잘못된 이벤트는 거부 목록에 담고 나머지는 계속 처리한다.
// 요청 전체를 처리할 수 없을 때만 error를 반환한다. body 크기는 호출자가 제한해야 한다.
// key는 ParseKeyed에 넘기는 Idempotency-Key이며 없으면 빈 문자열이다.
func ParseBulk(body []byte, now time.Time, key string) ([]Event, []Rejection, error) {
	items, err := split(trim(body))
	if err != nil {
		return nil, nil, err
	}

	events := make([]Event, 0, len(items))
	var rejected []Rejection
	for i, item := range items {
		ev, err := ParseKeyed(item, now, key, i)
		if err != nil {
			var invalid ValidationError
			if !errors.As(err, &invalid) {
				return nil, nil, err
			}
			rejected = append(rejected, Rejection{Index: i, Errors: invalid})
			continue
		}
		events = append(events, ev)
	}
	return events, rejected, nil
}

func split(body []byte) ([][]byte, error) {
	var items [][]byte
	if len(body) > 0 && body[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(body))
		if _, err := dec.Token(); err != nil {
			return nil, ErrMalformedBulk
		}
		for dec.More() {
			if len(items) == MaxBulkEvents {
				return nil, ErrTooManyEvents
			}
			var item json.RawMessage
			if err := dec.Decode(&item); err != nil {
				return nil, ErrMalformedBulk
			}
			items = append(items, item)
		}
		// 닫는 괄호가 있고 그 뒤에 다른 데이터가 없어야 한다.
		if _, err := dec.Token(); err != nil || len(bytes.TrimSpace(body[dec.InputOffset():])) > 0 {
			return nil, ErrMalformedBulk
		}
	} else {
		for line := range bytes.Lines(body) {
			if line = trim(line); len(line) == 0 {
				continue
			}
			if len(items) == MaxBulkEvents {
				return nil, ErrTooManyEvents
			}
			items = append(items, line)
		}
	}
	if len(items) == 0 {
		return nil, ErrEmptyBulk
	}
	return items, nil
}
