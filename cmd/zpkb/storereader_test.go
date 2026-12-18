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
