//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO named like a library, holding bytes that look like an ELF, is not a
// shared object: only a regular file is read, and opening it for reading must
// not be attempted blindly.
func TestIsSharedObjectRefusesANonRegularFile(t *testing.T) {
	good := filepath.Join(t.TempDir(), "libgood.so.1")
	writeELFProgNeeded(t, good)
	if !isSharedObject(good) {
		t.Fatal("baseline: a regular ET_DYN is a shared object")
	}
	img, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "libfifo.so.1")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("no mkfifo:", err)
	}
	// A writer that would feed a valid header if the file were opened and read.
	done := make(chan struct{})
	go func() {
		defer close(done)
		w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		for i := 0; err != nil && i < 200; i++ {
			time.Sleep(10 * time.Millisecond)
			w, err = os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		}
		if err == nil {
			w.Write(img)
			w.Close()
		}
	}()
	res := make(chan bool, 1)
	go func() { res <- isSharedObject(p) }()
	select {
	case got := <-res:
		if got {
			t.Error("a FIFO is not a shared object")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("isSharedObject blocked on a FIFO")
	}
	// Unblock the writer goroutine if it is still waiting for a reader.
	if r, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
		r.Close()
	}
	<-done
}
