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

	"minisiem/internal/authlog"
	"minisiem/internal/event"
)

const (
	// 줄바꿈(CRLF)을 포함한 줄 하나의 최대 크기다. 읽기 버퍼의 크기이기도 해서 이보다 긴 줄은 메모리에 담지 않는다.
	maxLineBytes = event.MaxEventBytes + 2

	// batch 하나로 읽는 양과 요청 본문의 목표 크기다. 마지막 줄만큼 넘을 수 있지만, 모든 글자가 \u0000처럼
	// 6배로 늘어도 약 6MiB라 API의 한도 16MiB 안이다.
	// 이 값들을 바꾸면 이전 버전이 보내다 만 batch가 다르게 나뉘어 중복될 수 있다.
	maxBatchBytes = 4 << 20

	// 줄 하나를 이벤트로 바꾸는 최대 수다. "message repeated N times"의 N은 믿을 수 없는 값이다. 같은 연결의 같은 문구만
	// 합쳐지므로 sshd에서는 MaxAuthTries(기본 6)를 넘기 어렵고, 100이면 어떤 정상 줄도 넘지 않으면서 규칙의 임계치보다 크다.
	maxRepeat = 100
	// 해석한 줄이 너무 길 때 message에 남기는 크기다. 반복 줄은 rsyslog가 원문을 800바이트로 자르므로 넘지 않는다.
	// 모든 글자가 6배로 늘어도 이벤트 하나는 256KiB, 반복 줄 하나는 약 8MiB 안이라 batch가 API의 한도 16MiB를 넘지 않는다.
	maxLongMessage     = 16 << 10
	maxRepeatedMessage = 4 << 10
)

// -format의 값이다. 이전 버전의 상태 파일에는 없으며 formatText와 같다.
const (
	formatText    = "text"
	formatLinux   = "linux-auth"
	formatWindows = "windows-security"
	formatECS     = "ecs"
)

func validFormat(s string) bool {
	return s == formatText || s == formatLinux || s == formatWindows || s == formatECS
}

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

// authLine은 인증 로그로 해석한 줄을 이벤트 하나의 JSON으로 만든다. count는 같은 이벤트를 보낼 횟수다.
// 해석하지 못했으면 count가 0이다.
func authLine(s state, line []byte) (out []byte, count int) {
	var ev authlog.Event
	ok := false
	switch s.Format {
	case formatLinux:
		ev, ok = authlog.Linux(string(line), s.ReadAt, s.Zone)
	case formatWindows:
		ev, ok = authlog.Windows(string(line))
	}
	if !ok {
		return nil, 0
	}
	severity := 1
	if ev.Action == "failure" {
		severity = 3
	}
	encode := func(message string) []byte {
		var out bytes.Buffer
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		err := enc.Encode(struct {
			SourceType string `json:"source_type"`
			Source     string `json:"source"`
			Severity   int    `json:"severity"`
			authlog.Event
			Message string `json:"message"`
		}{"auth", s.Text.Source, severity, ev, message})
		if err != nil {
			panic(err) // 고정된 타입이고 authlog가 시각의 범위를 확인했다.
		}
		return out.Bytes()
	}
	// 너무 길다고 API가 거부하면 로그인 실패가 사라진다. message를 잘라서라도 보낸다.
	if ev.Count > 1 && len(line) > maxRepeatedMessage {
		return encode(authlog.Clip(string(line), maxRepeatedMessage)), ev.Count
	}
	if out = encode(string(line)); len(out) > event.MaxEventBytes {
		out = encode(authlog.Clip(string(line), maxLongMessage))
	}
	return out, ev.Count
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
			if !b.add(line, s, logger) {
				return b, nil
			}
		}
		b.end += int64(len(line))
		if err == io.EOF {
			return b, nil
		}
	}
	return b, nil
}

// add는 줄을 이벤트로 바꿔 넣는다. 반복 줄이 이벤트 수의 한도를 넘게 하면 넣지 않고 false를 반환한다.
func (b *batch) add(line []byte, s state, logger *slog.Logger) bool {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), bom))
	if len(trimmed) == 0 {
		return true
	}
	// 인증 로그에는 JSON 줄이 없다. 그대로 보내면 로그에 끼어든 줄이 모든 필드를 정할 수 있다. ECS 줄은 아래에서 바꾼다.
	if (s.Format == "" || s.Format == formatText) && trimmed[0] == '{' && json.Valid(trimmed) {
		b.offsets = append(b.offsets, b.end)
		b.body = append(append(b.body, trimmed...), '\n')
		return true
	}
	valid := utf8.Valid(line)
	line = bytes.TrimPrefix(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r")), bom)
	encoded, count := authLine(s, line)
	if s.Format == formatECS {
		if out, lost, ok := ecsLine(s.Text, trimmed); ok {
			encoded, count = out, 1
			if lost != "" {
				logger.Warn("event cannot be stored as is, parts dropped", "offset", b.end, "dropped", lost)
			}
		}
	}
	if count == 0 {
		encoded, count = s.Text.line(s.ReadAt, line), 1
	}
	sent := min(count, maxRepeat)
	if len(b.offsets)+sent > event.MaxBulkEvents {
		return false
	}
	if sent < count {
		logger.Warn("repeated line counted only up to the limit", "offset", b.end, "repeated", count, "counted", sent)
	}
	if !valid {
		b.replaced++
	}
	for range sent {
		b.offsets = append(b.offsets, b.end)
		b.body = append(b.body, encoded...)
	}
	return true
}
