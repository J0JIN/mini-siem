//go:build !windows

package main

import (
	"os"
	"syscall"
)

func openShared(path string) (*os.File, error) { return os.Open(path) }

// lockFile은 프로세스가 끝날 때까지 다른 프로세스가 같은 파일을 잠그지 못하게 한다.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "lock", Path: path, Err: err}
	}
	return f, nil
}
