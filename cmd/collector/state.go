package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"minisiem/internal/authlog"
)

const (
	tmpSuffix  = ".tmp"
	lockSuffix = ".lock"

	fingerprintBytes = 1 << 10
)

// state는 상태 파일의 내용이다. Offset 앞은 모두 저장이 확인됐다. End가 Offset보다 크면 그 사이는 보내는 중인 batch이며,
// 다시 보낼 때 같은 이벤트가 되도록 읽은 시각과 옵션을 함께 남긴다.
type state struct {
	File        string      `json:"file"`
	ID          string      `json:"id"` // 파일마다 새로 만든다. 위치와 합쳐 Idempotency-Key가 된다.
	Offset      int64       `json:"offset"`
	End         int64       `json:"end"`
	Skipping    bool        `json:"skipping"`     // Offset이 건너뛰는 중인 줄의 가운데다.
	EndSkipping bool        `json:"end_skipping"` // End가 건너뛰는 중인 줄의 가운데다.
	Fingerprint string      `json:"fingerprint"`  // [0, End)의 지문
	ReadAt      time.Time   `json:"read_at"`      // 이 뒤에 바뀐 교체 파일에는 읽지 않은 줄이 있을 수 있다.
	Text        textOptions `json:"text"`

	Format string       `json:"format,omitempty"` // 이전 버전의 상태에는 없다.
	Zone   authlog.Zone `json:"zone,omitempty"`   // 시간대가 없는 시각의 해석. formatLinux에만 있다.
}

func newState(file string, readAt time.Time) state {
	return state{File: file, ID: rand.Text(), ReadAt: readAt}
}

// confirmed는 End까지 확인된 상태다.
func (s state) confirmed() state {
	s.Offset, s.Skipping = s.End, s.EndSkipping
	return s
}

// loadState는 상태 파일을 읽는다. 없으면 os.ErrNotExist다. 내용이 이상하면 처음부터 다시 읽는 대신 오류를 반환한다.
func loadState(statePath, file string) (state, error) {
	data, err := os.ReadFile(statePath)
	if err != nil {
		return state{}, err
	}
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return state{}, fmt.Errorf("상태 파일이 손상됐습니다: %w", err)
	}
	switch {
	case s.ID == "" || s.Offset < 0 || s.End < s.Offset || (s.End > 0) != (s.Fingerprint != ""),
		s.ReadAt.IsZero(), s.End > s.Offset && s.Text == textOptions{}:
		return state{}, errors.New("상태 파일이 손상됐습니다")
	case s.Format != "" && !validFormat(s.Format), s.End > s.Offset && s.Format == formatLinux && len(s.Zone) == 0:
		return state{}, errors.New("상태 파일의 형식이 손상됐거나 이 버전이 모르는 것입니다")
	case fold(s.File) != fold(file):
		return state{}, errors.New("상태 파일이 다른 로그 파일의 것입니다")
	}
	if s.Offset == s.End {
		s = s.confirmed() // 사용자가 offset을 end로 바꿔 batch를 건너뛰었을 수 있다.
	}
	return s, nil
}

// write는 중간에 꺼져도 이전 상태나 새 상태 중 하나가 온전히 남게 한다.
func (s state) write(path string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path+tmpSuffix, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+tmpSuffix, path); err != nil {
		return err
	}
	// 전원이 꺼져도 이름을 바꾼 것이 남게 한다. Windows에서는 폴더를 sync할 수 없어 실패를 무시한다.
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// fingerprint는 [0, end)의 앞뒤 1KiB로 파일을 구분한다. inode와 달리 잘라 낸 뒤 다시 커진 파일도 알아보고,
// 이름이 바뀌거나 복사된 파일을 다시 찾을 수 있다. 파일이 end보다 짧으면 io.EOF다.
func fingerprint(f *os.File, end int64) (string, error) {
	if end == 0 {
		return "", nil
	}
	buf := make([]byte, 2*min(end, fingerprintBytes))
	half := len(buf) / 2
	if _, err := f.ReadAt(buf[:half], 0); err != nil {
		return "", err
	}
	if _, err := f.ReadAt(buf[half:], end-int64(half)); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(buf)), nil
}

// matches는 f가 이 상태를 만든 파일인지 확인한다.
func (s state) matches(f *os.File) (bool, error) {
	got, err := fingerprint(f, s.End)
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	return got == s.Fingerprint, err
}

// fold는 Windows에서 대소문자만 다른 경로를 같게 만든다.
func fold(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// openFile은 일반 파일만 연다. FIFO는 여는 것만으로 멈출 수 있다.
func openFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: 일반 파일이 아닙니다", path)
	}
	return openShared(path)
}
