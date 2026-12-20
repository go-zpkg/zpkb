//go:build unix

package main

import (
	"os"
	"syscall"
)

// openInRoot opens rel, inside root, for reading without following a symlink in
// its last element and without blocking on a FIFO that replaced the file since
// it was looked at. os.Root refuses a path that leaves root through a symlink in
// a parent directory. The caller still checks it is a regular file.
func openInRoot(root *os.Root, rel string) (*os.File, error) {
	return root.OpenFile(rel, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
}
