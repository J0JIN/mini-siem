package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"
	"unicode/utf8"

	"minisiem/internal/event"
)

const (
	// 줄바꿈(CRLF)을 포함한 줄 하나의 최대 크기다. 읽기 버퍼의 크기이기도 해서 이보다 긴 줄은 메모리에 담지 않는다.
	maxLineBytes = event.MaxEventBytes + 2

	// batch 하나로 읽는 양과 요청 본문의 목표 크기다. 마지막 줄만큼 넘을 수 있지만, 모든 글자가 \u0000처럼
	// 6배로 늘어도 약 6MiB라 API의 한도 16MiB 안이다.
	// 이 값들을 바꾸면 이전 버전이 보내다 만 batch가 다르게 나뉘어 중복될 수 있다.
	maxBatchBytes = 4 << 20
)

var bom = []byte("\ufeff")

// textOptions는 JSON이 아닌 줄로 만드는 이벤트의 값이다.
type textOptions struct {
	SourceType string `json:"source_type"`
	Source     string `json:"source"`
	Host       string `json:"host,omitempty"`
	Severity   int    `json:"severity"`
}

// line은 이벤트 하나를 줄바꿈으로 끝나는 JSON으로 만든다.
func (o textOptions) line(at time.Time, message []byte) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // <, >, &가 많은 로그가 6배로 커지지 않게 한다.
	err := enc.Encode(struct {
		Timestamp time.Time `json:"timestamp"`
		textOptions
		Message string `json:"message"`
	}{at.Truncate(time.Millisecond), o, string(message)})
	if err != nil {
		panic(err) // 고정된 타입이라 실패하지 않는다.
	}
	return out.Bytes()
}

// batch는 요청 하나로 보낼 줄들이다. 빈 줄과 너무 긴 줄뿐이면 offsets가 비어 있어도 end가 앞으로 간다.
type batch struct {
	body     []byte
	offsets  []int64 // 이벤트마다 파일에서 줄이 시작하는 위치
	end      int64
	skipping bool // end가 너무 긴 줄의 가운데다.
	replaced int  // 올바르지 않은 UTF-8을 U+FFFD로 바꾼 줄 수
}

// readBatch는 s.Offset부터 최대 limit바이트에서 줄을 읽는다. 읽은 시각과 옵션은 s의 것을 쓴다.
// final이면 줄바꿈이 없는 마지막 줄도 읽는다.
func readBatch(f *os.File, s state, limit int64, final bool, logger *slog.Logger) (batch, error) {
	b := batch{end: s.Offset, skipping: s.Skipping}
	r := bufio.NewReaderSize(io.NewSectionReader(f, s.Offset, limit), maxLineBytes)
	for len(b.offsets) < event.MaxBulkEvents && len(b.body) < maxBatchBytes && b.end-s.Offset < maxBatchBytes {
		line, err := r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && err != io.EOF {
			return b, err
		}
		if full && !b.skipping {
			logger.Warn("line too long, skipped", "offset", b.end, "max_bytes", event.MaxEventBytes)
		}
		switch {
		case b.skipping || full:
			b.skipping = err != nil
		case err == io.EOF && (!final || len(line) == 0):
			return b, nil
		default:
			b.add(line, s)
		}
		b.end += int64(len(line))
		if err == io.EOF {
			return b, nil
		}
	}
	return b, nil
}

func (b *batch) add(line []byte, s state) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), bom))
	if len(trimmed) == 0 {
		return
	}
	b.offsets = append(b.offsets, b.end)
	if trimmed[0] == '{' && json.Valid(trimmed) {
		b.body = append(append(b.body, trimmed...), '\n')
		return
	}
	if !utf8.Valid(line) {
		b.replaced++
	}
	line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
	b.body = append(b.body, s.Text.line(s.ReadAt, bytes.TrimPrefix(line, bom))...)
}
