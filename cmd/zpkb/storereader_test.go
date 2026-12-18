package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// A hit is a temp file holding the stored bytes; a miss is silent and is not an
// outage; the first real failure is said once, loudly, and the store is then
// skipped for the rest of the run (no timeout per source).
func TestStoreReaderHitMissUnreachable(t *testing.T) {
	calls := 0
	stubPuller(t, func(_, sha string) ([]byte, error) {
		calls++
		switch sha {
		case "aa":
			return []byte("bytes"), nil
		case "bb":
			return nil, fmt.Errorf("%w: bb", artifact.ErrSourceAbsent)
		}
		return nil, errors.New("connection refused")
	})
	var log bytes.Buffer
	read := storeReader("oci://http://x.invalid/seed-sources", &log)

	p, err := read("aa")
	if err != nil || p == "" {
		t.Fatalf("hit: %q %v", p, err)
	}
	defer os.Remove(p)
	if b, _ := os.ReadFile(p); string(b) != "bytes" {
		t.Errorf("hit bytes = %q", b)
	}

	if p, err := read("bb"); p != "" || err != nil || strings.Contains(log.String(), "UNREACHABLE") {
		t.Errorf("miss: %q %v log=%q", p, err, log.String())
	}

	if p, err := read("cc"); p != "" || err != nil {
		t.Errorf("unreachable must fall through: %q %v", p, err)
	}
	if !strings.Contains(log.String(), "UNREACHABLE") {
		t.Errorf("an outage was not said loudly: %q", log.String())
	}
	before := calls
	if p, _ := read("aa"); p != "" || calls != before {
		t.Errorf("store still asked after an outage (calls %d -> %d)", before, calls)
	}
}

// failingTemp is a store temp file whose Write or Close fails.
type failingTemp struct {
	werr, cerr error
	name       string
}

func (f failingTemp) Write(p []byte) (int, error) {
	if f.werr != nil {
		return 0, f.werr
	}
	return len(p), nil
}
func (f failingTemp) Close() error { return f.cerr }
func (f failingTemp) Name() string { return f.name }

// A hit that cannot be kept on disk is an error naming the digest, never a
// path to a half-written file.
func TestStoreReaderLocalFailures(t *testing.T) {
	stubPuller(t, func(_, _ string) ([]byte, error) { return []byte("bytes"), nil })
	old := createStoreTemp
	defer func() { createStoreTemp = old }()
	for _, c := range []struct {
		name string
		mk   func() (storeTemp, error)
		want string
	}{
		{"create", func() (storeTemp, error) { return nil, errors.New("no tmp") }, "no tmp"},
		{"write", func() (storeTemp, error) {
			return failingTemp{werr: errors.New("disk full"), name: "/nonexistent/w"}, nil
		}, "disk full"},
		{"close", func() (storeTemp, error) {
			return failingTemp{cerr: errors.New("close failed"), name: "/nonexistent/c"}, nil
		}, "close failed"},
	} {
		createStoreTemp = c.mk
		var log bytes.Buffer
		var p string
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: the reader crashed instead of returning an error: %v", c.name, r)
				}
			}()
			p, err = storeReader("oci://http://x.invalid/s", &log)("aa")
		}()
		if err == nil || p != "" || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: path %q err %v, want an error containing %q", c.name, p, err, c.want)
		}
		if strings.Contains(log.String(), "hit") {
			t.Errorf("%s: a hit was logged for bytes that were not kept: %q", c.name, log.String())
		}
	}
}
