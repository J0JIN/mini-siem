package main

import (
	"os"
	"syscall"
)

// openShared는 읽는 동안에도 다른 프로그램이 파일의 이름을 바꾸거나 지울 수 있게 연다. os.Open은 이를 막는다.
func openShared(path string) (*os.File, error) {
	return createFile(path, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, syscall.OPEN_EXISTING)
}

// lockFile은 프로세스가 끝날 때까지 다른 프로세스가 같은 파일을 열지 못하게 한다.
func lockFile(path string) (*os.File, error) {
	return createFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, syscall.OPEN_ALWAYS)
}

func createFile(path string, access, share, disposition uint32) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(name, access, share, nil, disposition, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
