//go:build !windows

package main

import (
	"path/filepath"
	"syscall"
	"testing"
)

// FIFO는 쓰는 쪽이 없으면 여는 데서 멈춘다.
func TestOpenFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openFile(path); err == nil {
		t.Error("FIFO를 열었다")
	}
}
