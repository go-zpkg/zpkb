//go:build !unix

package main

import "os"

// openInRoot: no O_NOFOLLOW here; readLogTailIn's Lstat and SameFile checks are
// what refuse a symlink, and os.Root keeps the path inside root.
func openInRoot(root *os.Root, rel string) (*os.File, error) { return root.Open(rel) }
