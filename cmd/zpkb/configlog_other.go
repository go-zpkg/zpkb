//go:build !unix

package main

import "os"

// openNoFollow: no O_NOFOLLOW here; readLogTail's Lstat and SameFile checks are
// what refuse a symlink.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
