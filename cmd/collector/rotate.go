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

// path가 있는데 열 수 없으면 이만큼 다시 연 뒤에 옆 파일을 찾는다. 약 30초다. 백신이나 백업이 잠깐 잠근 동안 옆의 복사본을
// 이전 파일로 보면, 잠금이 풀린 path를 새 파일로 보고 처음부터 다시 보낸다.
const openRetries = 30

// sibling은 app.log 옆의 app.log.1, app-20261225.log처럼 교체된 파일일 수 있는 것이다.
type sibling struct {
	path string
	info os.FileInfo
	file *os.File
}

// rotatedName은 name이 base를 교체한 파일의 이름일 수 있는지 본다. app.log이면 app.log로 시작하거나 app 바로 뒤가
// 구분 기호와 숫자인 이름이고, 확장자가 없는 syslog면 syslog 바로 뒤가 구분 기호와 숫자인 이름이다.
func rotatedName(name, base string) bool {
	name, base = fold(name), fold(base)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem != base && strings.HasPrefix(name, base) {
		return true
	}
	rest, ok := strings.CutPrefix(name, stem)
	return ok && len(rest) > 1 && strings.IndexByte(".-_", rest[0]) >= 0 && rest[1] >= '0' && rest[1] <= '9'
}

// siblings는 같은 폴더에서 since 뒤에 바뀐, 교체된 파일일 수 있는 것을 찾는다.
func (c *collector) siblings(since time.Time) ([]sibling, error) {
	dir, base := filepath.Split(c.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	own := func(path string) bool {
		return slices.ContainsFunc(append(c.ownFiles(), c.path), func(p string) bool { return fold(p) == fold(path) })
	}
	var out []sibling
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() || !rotatedName(entry.Name(), base) || own(path) {
			continue
		}
		// 압축하는 중이면 원본이 아직 있다. 원본만 본다.
		if ext := filepath.Ext(path); slices.Contains([]string{".gz", ".bz2", ".xz", ".zst"}, ext) {
			original := strings.TrimSuffix(path, ext)
			if _, err := os.Stat(original); err == nil && !own(original) {
				continue
			}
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

// warnMissed는 since 뒤에 바뀌었고 s와 내용이 맞지만 읽지 않은 교체 파일을 알린다. 확인한 줄이 없는 s는 모든 파일과 맞는다.
// 다른 로그나 복사본일 수 있어 읽지는 않는다. except는 이미 읽었거나 다음에 읽을 파일이다.
// since와 알린 파일의 수정 시각 중 가장 늦은 것을 반환한다. 다음에 그 뒤로 바뀐 것만 보면 같은 파일을 다시 알리지 않는다.
func (c *collector) warnMissed(since time.Time, s state, except ...*os.File) time.Time {
	found, err := c.siblings(since)
	if err != nil {
		c.logger.Warn("cannot check rotated files, lines may be lost", "error", err)
		return since
	}
	for _, sib := range found {
		if sib.info.Size() == 0 || slices.ContainsFunc(except, func(f *os.File) bool {
			info, err := f.Stat()
			return err == nil && os.SameFile(info, sib.info)
		}) {
			continue
		}
		if f, err := openFile(sib.path); err == nil {
			same, err := s.matches(f)
			f.Close()
			if err == nil && !same {
				continue
			}
		}
		c.logger.Warn("rotated file was not read, its lines may be lost", "file", sib.path)
		if sib.info.ModTime().After(since) {
			since = sib.info.ModTime()
		}
	}
	return since
}

// locate는 상태에 맞는 파일을 찾아 연다. 이름이 바뀌었거나 복사된 뒤 잘렸으면 같은 폴더의 이전 파일을 먼저 읽는다.
func (c *collector) locate(ctx context.Context) (bool, error) {
	f, openErr := openFile(c.path)
	blocked := openErr != nil && !errors.Is(openErr, os.ErrNotExist)
	if !blocked {
		c.openFailed = 0
	} else if c.openFailed++; c.openFailed <= openRetries {
		return false, openErr
	}
	if openErr == nil {
		same, err := c.state.matches(f)
		if same {
			c.file, c.check = f, true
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
			if blocked {
				c.logger.Warn("cannot open the file, using the rotated file instead, lines may be stored twice if it is a copy", "error", openErr)
			}
			c.file, c.check, c.openFailed = old, false, 0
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
	c.file, c.unreadable = f, nil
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

// findRotated는 지금 파일이 상태와 맞지 않을 때 내용이 맞는 이전 파일을 찾는다.
// 읽지 못한 파일이 있으면 오류를 반환해 다시 시도하게 하고, 한도를 넘으면 포기한다.
func (c *collector) findRotated() (*os.File, error) {
	candidates, err := c.siblings(time.Time{})
	if err != nil {
		return nil, c.retryRotated(filepath.Dir(c.path), err)
	}
	var found []sibling
	var failed error
	for _, s := range candidates {
		f, err := openFile(s.path)
		same := false
		if err == nil {
			same, err = c.state.matches(f)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			failed = errors.Join(failed, c.retryRotated(s.path, err))
		}
		if same {
			s.file = f
			found = append(found, s)
		} else if f != nil {
			f.Close()
		}
	}
	if len(found) == 0 {
		return nil, failed
	}
	// 마지막으로 읽은 뒤 바뀐 것 중 가장 오래된 것이 먼저 교체된 파일이다. 그보다 나중 것은 다음 파일로 넘어갈 때 알린다.
	// 바뀐 것이 없으면 더 읽을 줄도 없으므로 가장 최근 것을 고른다.
	slices.SortStableFunc(found, func(a, b sibling) int { return b.info.ModTime().Compare(a.info.ModTime()) }) // 최근 것부터
	best := found[0]
	for _, s := range found[1:] {
		if s.info.ModTime().After(c.state.ReadAt) {
			best = s
		}
	}
	if len(found) > 1 {
		c.logger.Warn("several rotated files match, lines may be lost", "file", best.path, "matches", len(found))
	}
	for _, s := range found {
		if s.file != best.file {
			s.file.Close()
		}
	}
	return best.file, nil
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
