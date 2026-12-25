package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 교체된 파일일 수 있는 것을 읽지 못하면 이만큼 다시 시도한다. 약 1분이다. 권한이 없는 무관한 파일 때문에 영영 멈추지 않게 한다.
const rotatedRetries = 60

// sibling은 app.log 옆의 app.log.1, app-20261225.log처럼 교체된 파일일 수 있는 것이다.
type sibling struct {
	path string
	info os.FileInfo
	file *os.File
}

// siblings는 같은 폴더에서 이름의 앞부분이 같고 since 뒤에 바뀐 파일을 찾는다.
// numbered면 나머지 이름에 숫자가 있는 것만 찾는다.
func (c *collector) siblings(since time.Time, numbered bool) ([]sibling, error) {
	dir, base := filepath.Split(c.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []sibling
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		rest, ok := strings.CutPrefix(fold(entry.Name()), fold(strings.TrimSuffix(base, filepath.Ext(base))))
		if !ok || !entry.Type().IsRegular() || numbered && !strings.ContainsAny(rest, "0123456789") ||
			slices.ContainsFunc(append(c.ownFiles(), c.path), func(p string) bool { return fold(p) == fold(path) }) {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.ModTime().After(since) {
			out = append(out, sibling{path: path, info: info})
		}
	}
	return out, nil
}

// warnMissed는 since 뒤에 바뀌었지만 읽지 않은 교체 파일을 알린다. 이름만 비슷한 다른 로그일 수 있어 읽지는 않는다.
// next는 다음에 읽을 파일이다. 연 뒤에 또 교체됐으면 이름이 바뀌어 있다.
// since와 알린 파일의 수정 시각 중 가장 늦은 것을 반환한다. 다음에 그 뒤로 바뀐 것만 보면 같은 파일을 다시 알리지 않는다.
func (c *collector) warnMissed(since time.Time, next *os.File) time.Time {
	missed, err := c.siblings(since, true)
	if err != nil {
		c.logger.Warn("cannot check rotated files, lines may be lost", "error", err)
		return since
	}
	var nextInfo os.FileInfo
	if next != nil {
		nextInfo, _ = next.Stat()
	}
	for _, s := range missed {
		if s.info.Size() > 0 && (nextInfo == nil || !os.SameFile(nextInfo, s.info)) {
			c.logger.Warn("rotated file was not read, its lines may be lost", "file", s.path)
			if s.info.ModTime().After(since) {
				since = s.info.ModTime()
			}
		}
	}
	return since
}

// locate는 상태에 맞는 파일을 찾아 연다. 이름이 바뀌었거나 복사된 뒤 잘렸으면 같은 폴더의 이전 파일을 먼저 읽는다.
func (c *collector) locate(ctx context.Context) (bool, error) {
	c.opened = true
	f, openErr := openFile(c.path)
	if openErr == nil {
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
		old, err := c.findRotated()
		if err != nil {
			return false, err
		}
		if old != nil {
			c.logger.Info("reading the rest of the rotated file", "file", old.Name(), "offset", c.state.Offset)
			c.file = old
			return true, nil
		}
	}
	if openErr != nil {
		return false, openErr
	}
	c.logger.Warn("file was truncated or replaced, lines after the offset may be lost",
		"offset", c.state.Offset, "unconfirmed_bytes", c.state.End-c.state.Offset)
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	c.file = f
	return c.save(ctx, newState(c.path, unreadSince(info, time.Now().UTC()))), nil
}

// unreadSince는 새로 읽기 시작하는 파일의 ReadAt을 정한다. 줄을 하나도 확인하기 전에 꺼지면, 켜기 전에 쓴 내용도
// 읽지 않은 것이므로 마지막으로 바뀐 때보다 앞선 시각을 남긴다.
func unreadSince(info os.FileInfo, now time.Time) time.Time {
	if before := info.ModTime().Add(-1).UTC(); info.Size() > 0 && before.Before(now) {
		return before
	}
	return now
}

// checkRotated는 상태에 맞는 지금 파일이 사실은 앞부분만 같은 새 파일인지 확인한다. 그렇다면 이전 파일로 옮기고 true를 반환한다.
func (c *collector) checkRotated() (bool, error) {
	current, err := openFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer current.Close()
	reading, err1 := c.file.Stat()
	info, err2 := current.Stat()
	if err := errors.Join(err1, err2); err != nil || !os.SameFile(reading, info) {
		return false, err // 이전 파일을 읽는 중이면 다 읽고 넘어갈 때 확인한다.
	}
	if c.state.End == 0 {
		c.warnMissed(c.state.ReadAt, nil) // 비교할 내용이 없다.
		return false, nil
	}
	old, err := c.findRotated()
	if old == nil {
		return false, err
	}
	c.logger.Warn("current file only starts like the rotated file, reading the rotated file first",
		"file", old.Name(), "offset", c.state.Offset)
	c.closeFile()
	c.file = old
	return true, nil
}

// findRotated는 상태와 내용이 맞는 교체된 파일을 찾는다. 지금 파일도 맞아서 읽는 중이면 그것과 다르게 이어지는 것만 찾는다.
// 읽지 못한 파일이 있으면 오류를 반환해 다시 시도하게 하고, 한도를 넘으면 포기한다.
func (c *collector) findRotated() (*os.File, error) {
	var since time.Time
	if c.file != nil {
		since = c.state.ReadAt
	}
	candidates, err := c.siblings(since, c.file != nil)
	if err != nil {
		return nil, c.retryRotated(filepath.Dir(c.path), err)
	}
	delete(c.unreadable, filepath.Dir(c.path))
	var found []sibling
	var failed error
	for _, s := range candidates {
		f, err := openFile(s.path)
		same := false
		if err == nil {
			same, err = c.state.matches(f)
		}
		if err == nil {
			delete(c.unreadable, s.path)
			if same && c.file != nil {
				var copied bool
				if copied, err = startsWith(c.file, f, s.info.Size()); copied {
					// 지금 파일을 복사해 둔 것인지, 다 읽은 이전 파일과 똑같이 시작하는 새 파일인지 알 수 없다.
					c.logger.Warn("current file starts with the whole rotated file, lines may be lost if it is a new file", "file", s.path)
					same = false
				}
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, c.retryRotated(s.path, err))
		}
		if err == nil && same {
			s.file = f
			found = append(found, s)
		} else if f != nil {
			f.Close()
		}
	}
	if len(found) == 0 {
		return nil, failed
	}
	best := c.choose(found)
	for _, s := range found {
		if s.file != best.file {
			s.file.Close()
		}
	}
	return best.file, nil
}

// choose는 내용이 맞는 파일 가운데 이어 읽을 것을 고른다. 다른 파일의 앞부분뿐인 복사본은 뺀다.
// 마지막으로 읽은 뒤 바뀐 것 중 가장 오래된 것이 먼저 교체된 파일이고, 그보다 나중 것은 다음 파일로 넘어갈 때 경고한다.
// 바뀐 것이 없으면 더 읽을 줄도 없으므로 가장 최근 것을 고른다.
func (c *collector) choose(found []sibling) sibling {
	slices.SortStableFunc(found, func(a, b sibling) int { return b.info.ModTime().Compare(a.info.ModTime()) }) // 최근 것부터
	var kept []sibling
	for i, s := range found {
		copied := false
		for j, other := range found {
			if other.info.Size() > s.info.Size() || other.info.Size() == s.info.Size() && j < i {
				part, _ := startsWith(other.file, s.file, s.info.Size())
				copied = copied || part
			}
		}
		if !copied {
			kept = append(kept, s)
		}
	}
	best := kept[0]
	for _, s := range kept[1:] {
		if s.info.ModTime().After(c.state.ReadAt) {
			best = s
		}
	}
	if len(kept) > 1 {
		c.logger.Warn("several rotated files match, lines may be lost", "file", best.path, "matches", len(kept))
	}
	return best
}

// retryRotated는 다시 시도할 만하면 err를, 한도를 넘었으면 nil을 반환한다.
func (c *collector) retryRotated(path string, err error) error {
	if c.unreadable == nil {
		c.unreadable = map[string]int{}
	}
	c.unreadable[path]++
	if c.unreadable[path] <= rotatedRetries {
		return err
	}
	if c.unreadable[path] == rotatedRetries+1 {
		c.logger.Warn("cannot read a file that may be the rotated one, giving up, lines may be lost", "file", path, "error", err)
	}
	return nil
}
