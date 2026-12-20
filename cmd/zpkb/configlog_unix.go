//go:build unix

package main

import (
	"os"
	"syscall"
)

// openNoFollow opens path for reading without following a symlink in its last
// element and without blocking on a FIFO that replaced the file since it was
// looked at. The caller still checks it is a regular file.
func openNoFollow(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
