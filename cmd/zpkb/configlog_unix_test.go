//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A FIFO named config.log would block a plain open forever. It is not a regular
// file, so the walk never offers it, and openNoFollow does not wait on it.
func TestFifoNamedConfigLogIsNotRead(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.log")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skip("no mkfifo:", err)
	}
	got, _, err := findConfigLogs(root, tlim())
	if err != nil || len(got) != 0 {
		t.Fatalf("a FIFO was offered: %v %v", got, err)
	}
	// swapped in after the walk: refused, without blocking
	if _, _, err := readLogTail(p, 100); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v", err)
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if f, err := openInRoot(rt, "config.log"); err != nil {
		t.Fatalf("O_NONBLOCK open of a FIFO: %v", err)
	} else {
		f.Close()
	}
}

func TestOpenNoFollowRefusesALink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	rt, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if f, err := openInRoot(rt, "l"); err == nil {
		f.Close()
		t.Fatal("a symlink was followed")
	}
	f, err := openInRoot(rt, "t")
	if err != nil {
		t.Fatalf("the regular file was refused: %v", err)
	}
	f.Close()
}
