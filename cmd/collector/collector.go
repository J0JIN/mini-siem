package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"minisiem/internal/bulk"
	"minisiem/internal/event"
)

const (
	pollInterval = time.Second
	// 같은 이유로 재시도가 이어지면 이 횟수마다 한 번만 로그를 남긴다.
	retryLogEvery = 12
)

// errRefused는 다시 보내도 소용없어 사람이 고쳐야 한다는 뜻이다.
var errRefused = errors.New("API가 요청을 받아들이지 않습니다")

// collector는 파일 하나를 읽어 보낸다. 요청은 한 번에 하나만 보내므로 저장이 확인된 위치가 항상 하나다.
type collector struct {
	path, statePath string
	text            textOptions
	client          *http.Client
	url             string
	logger          *slog.Logger

	state   state
	file    *os.File // 읽는 중인 파일. 이름이 바뀌어도 끝까지 읽을 수 있게 열어 둔다.
	problem string   // 마지막으로 알린 파일 문제. 같은 문제를 매초 알리지 않는다.
}

// run은 ctx가 끝날 때까지 파일을 읽어 보낸다. 상태 파일을 쓸 수 없거나 API가 요청을 거부할 때만 오류로 끝난다.
func (c *collector) run(ctx context.Context, fromEnd bool) error {
	lock, err := lockFile(c.statePath + lockSuffix)
	if err != nil {
		return fmt.Errorf("상태 파일을 다른 collector가 쓰고 있거나 잠글 수 없습니다: %w", err)
	}
	defer lock.Close()
	defer c.closeFile()

	c.state, err = loadState(c.statePath, c.path)
	if errors.Is(err, os.ErrNotExist) {
		c.state = newState(c.path)
		if fromEnd {
			err = c.skipExisting()
		}
		if err == nil || errors.Is(err, os.ErrNotExist) {
			err = c.state.write(c.statePath)
		}
	}
	if err != nil {
		return err
	}
	c.logger.Info("collector starting", "file", c.path, "offset", c.state.Offset)
	if c.state.End > c.state.Offset {
		c.logger.Info("resending unconfirmed batch", "offset", c.state.Offset, "end", c.state.End)
		// 이전 프로세스가 보낸 요청을 DB가 아직 저장하고 있을 수 있다. 바로 보내면 중복 확인을 지나칠 수 있다.
		bulk.Sleep(ctx, bulk.DefaultRetryAfter)
	}

	for ctx.Err() == nil {
		progressed, err := c.step(ctx)
		if errors.Is(err, errRefused) {
			return err
		}
		if err != nil {
			c.report(err)
			c.closeFile()
		}
		if progressed {
			c.problem = ""
		} else {
			bulk.Sleep(ctx, pollInterval)
		}
	}
	return nil
}

// skipExisting은 이미 있는 내용의 끝에서 시작하게 한다. 쓰는 중인 마지막 줄은 줄바꿈까지 건너뛴다.
func (c *collector) skipExisting() error {
	f, err := openFile(c.path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	size, last := info.Size(), make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return err
	}
	c.state.Offset, c.state.End, c.state.Skipping = size, size, last[0] != '\n'
	c.state.Fingerprint, err = fingerprint(f, size)
	return err
}

// step은 batch 하나를 보내거나 다음 파일로 넘어간다. 할 일이 없으면 false다. 오류는 errRefused가 아니면 나중에 다시 시도한다.
func (c *collector) step(ctx context.Context) (bool, error) {
	if c.file == nil {
		if found, err := c.locate(ctx); !found {
			return false, err
		}
	}
	next := c.state
	resend := next.End > next.Offset
	limit := int64(math.MaxInt64) - next.Offset
	if resend {
		limit = next.End - next.Offset
	} else {
		next.ReadAt, next.Text = time.Now().UTC().Truncate(time.Millisecond), c.text
	}
	b, err := readBatch(c.file, next, limit, resend, c.logger)
	if err != nil {
		return false, err
	}

	var replacement *os.File
	if b.end == next.Offset {
		if replacement = c.replacement(); replacement != nil {
			defer func() {
				if replacement != c.file {
					replacement.Close()
				}
			}()
			// 새 파일에 내용이 있는 것을 본 뒤에 다시 읽어야 이전 파일에 마지막으로 쓴 줄을 놓치지 않는다.
			// 이전 파일의 마지막 줄에는 더 붙지 않으므로 줄바꿈이 없어도 읽는다.
			if b, err = readBatch(c.file, next, limit, true, c.logger); err != nil {
				return false, err
			}
		}
	}
	if !resend {
		next.End = b.end
		// 읽는 사이 파일이 잘렸으면 EOF다. 아래의 matches도 같은 이유로 실패한다.
		if next.Fingerprint, err = fingerprint(c.file, b.end); err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if err != nil {
			c.closeFile()
			return true, nil
		}
	}
	// 다 읽은 뒤에 확인해야 읽는 도중 잘라 낸 것까지 알 수 있다.
	if same, err := c.state.matches(c.file); !same {
		c.closeFile()
		return err == nil, err
	}

	if b.end == next.Offset {
		if replacement == nil {
			return false, nil
		}
		c.logger.Info("file replaced, reading the new file", "offset", next.Offset)
		c.closeFile()
		c.file = replacement
		return c.save(ctx, newState(c.path)), nil
	}
	if len(b.offsets) > 0 {
		if !resend && !c.save(ctx, next) {
			return false, nil
		}
		if sent, err := c.send(ctx, b); !sent {
			return false, err
		}
	}
	return c.save(ctx, state{
		File: next.File, ID: next.ID, Offset: b.end, End: b.end, Skipping: b.skipping, Fingerprint: next.Fingerprint,
	}), nil
}

// replacement는 읽는 중인 파일 대신 같은 이름으로 생긴 파일을 연다. 내용이 없으면 이전 파일에 아직 쓰고 있을 수 있어 기다린다.
func (c *collector) replacement() *os.File {
	f, err := openFile(c.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			c.report(err)
		}
		return nil
	}
	current, err1 := c.file.Stat()
	info, err2 := f.Stat()
	if err1 != nil || err2 != nil || info.Size() == 0 || os.SameFile(current, info) {
		f.Close()
		return nil
	}
	return f
}

// locate는 상태에 맞는 파일을 찾아 연다. 이름이 바뀌었거나 복사된 뒤 잘렸으면 같은 폴더의 이전 파일을 먼저 읽는다.
func (c *collector) locate(ctx context.Context) (bool, error) {
	f, err := openFile(c.path)
	if err == nil {
		same, err := c.state.matches(f)
		if same {
			c.file = f
			return true, nil
		}
		defer func() {
			if c.file != f {
				f.Close()
			}
		}()
		if err != nil {
			return false, err
		}
	}
	if c.state.End > 0 {
		if old := c.findRotated(); old != nil {
			c.logger.Info("reading the rest of the rotated file", "file", old.Name(), "offset", c.state.Offset)
			c.file = old
			return true, nil
		}
	}
	if err != nil {
		return false, err
	}
	c.logger.Warn("file was truncated or replaced, lines after the offset may be lost",
		"offset", c.state.Offset, "unconfirmed_bytes", c.state.End-c.state.Offset)
	c.file = f
	return c.save(ctx, newState(c.path)), nil
}

// findRotated는 app.log 옆의 app.log.1, app-2026-12-25.log 같은 파일에서 상태와 내용이 맞는 것을 찾는다.
// 여러 개면 가장 큰 것을 고른다.
func (c *collector) findRotated() *os.File {
	dir, base := filepath.Split(c.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found *os.File
	var size int64
	for _, entry := range entries {
		if entry.Name() == base || !entry.Type().IsRegular() ||
			!strings.HasPrefix(entry.Name(), strings.TrimSuffix(base, filepath.Ext(base))) {
			continue
		}
		f, err := openFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		same, _ := c.state.matches(f)
		info, err := f.Stat()
		if !same || err != nil || info.Size() <= size {
			f.Close()
			continue
		}
		if found != nil {
			found.Close()
		}
		found, size = f, info.Size()
	}
	return found
}

// save는 저장될 때까지 다시 시도한다. ctx가 먼저 끝나면 false이며, 상태 파일에는 이전 상태가 남는다.
func (c *collector) save(ctx context.Context, s state) bool {
	for {
		err := s.write(c.statePath)
		if err == nil {
			c.state = s
			return true
		}
		c.report(err)
		if !bulk.Sleep(ctx, pollInterval) {
			return false
		}
	}
}

// send는 결과가 확인될 때까지 같은 키와 같은 본문으로 보낸다. ctx가 먼저 끝나면 false다.
func (c *collector) send(ctx context.Context, b batch) (bool, error) {
	key, n := fmt.Sprintf("%s-%d", c.state.ID, c.state.Offset), len(b.offsets)
	var last string
	for attempt := 0; ; attempt++ {
		rep, err := bulk.Post(c.client, c.url, key, b.body)
		wait := bulk.DefaultRetryAfter
		if err == nil {
			result := rep.Counts
			if rep.AllRejected(n) {
				result = rep.Details
			}
			if rep.Complete(n) || rep.AllRejected(n) {
				c.logResult(b, key, result)
				return true, nil
			}
			err = fmt.Errorf("HTTP %d %s", rep.Status, rep.Code)
			// 500, 502처럼 API나 중간 서버의 문제도 줄을 고쳐서 풀리는 것이 아니므로 기다린다.
			if !rep.Retryable() && rep.Status < 500 && rep.Code != "incomplete_body" {
				return false, fmt.Errorf("%w(위치 %d~%d): %w", errRefused, c.state.Offset, b.end, err)
			}
			wait = rep.RetryAfter
		}
		if attempt%retryLogEvery == 0 || err.Error() != last {
			c.logger.Warn("send failed, retrying", "offset", c.state.Offset, "attempt", attempt+1, "cause", err.Error())
		}
		last = err.Error()
		if !bulk.Sleep(ctx, wait) {
			return false, nil
		}
	}
}

func (c *collector) logResult(b batch, key string, res bulk.Counts) {
	rejected := res.Errors
	// API는 앞쪽 100건의 이유만 알려 준다. 나머지는 같은 검증을 직접 해서 찾는다.
	if len(rejected) < res.Rejected {
		if _, all, err := event.ParseBulk(b.body, time.Now(), key); err == nil && len(all) >= len(rejected) {
			rejected = all
		}
	}
	for _, r := range rejected {
		if r.Index >= 0 && r.Index < len(b.offsets) {
			// 이유에는 필드 이름만 있고 입력값은 없다.
			c.logger.Warn("line rejected", "offset", b.offsets[r.Index], "reason", r.Errors.Error())
		}
	}
	if b.replaced > 0 {
		c.logger.Warn("invalid UTF-8 replaced", "offset", c.state.Offset, "end", b.end, "lines", b.replaced)
	}
	c.logger.Info("batch confirmed", "offset", c.state.Offset, "end", b.end,
		"accepted", res.Accepted, "duplicates", res.Duplicates, "rejected", res.Rejected)
}

func (c *collector) report(err error) {
	if err.Error() != c.problem {
		c.problem = err.Error()
		c.logger.Warn("file problem, retrying", "error", c.problem)
	}
}

func (c *collector) closeFile() {
	if c.file != nil {
		c.file.Close()
		c.file = nil
	}
}
