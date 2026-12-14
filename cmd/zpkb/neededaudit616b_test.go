package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
)

// patchDyn rewrites entry i (counted from the first DT_NEEDED) of the dynamic
// segment of a writeELFProgNeeded file holding n names.
func patchDyn(t *testing.T, path string, n, i int, tag, val uint64) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	off := len(b) - (n+3)*16 + i*16
	binary.LittleEndian.PutUint64(b[off:], tag)
	binary.LittleEndian.PutUint64(b[off+8:], val)
	if err := os.WriteFile(path, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestElfNeededRejectsMalformedDynamicTables(t *testing.T) {
	const dtNeeded, dtStrtab, dtStrsz = 1, 5, 10
	dir := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(dir, name)
		writeELFProgNeeded(t, p, "libfoo.so.1")
		if got, isELF, err := elfNeeded(p); err != nil || !isELF || len(got) != 1 {
			t.Fatalf("baseline: %v %v %v", got, isELF, err)
		}
		return p
	}
	t.Run("no DT_STRTAB", func(t *testing.T) {
		p := mk("nostrtab")
		patchDyn(t, p, 1, 1, 0x7000_0000, 0)
		if _, _, err := elfNeeded(p); err == nil || !strings.Contains(err.Error(), "without DT_STRTAB") {
			t.Errorf("a DT_NEEDED without a string table must say so: %v", err)
		}
	})
	t.Run("name offset beyond DT_STRSZ", func(t *testing.T) {
		p := mk("beyondstrsz")
		patchDyn(t, p, 1, 0, dtNeeded, 20) // DT_STRSZ is 13
		if _, _, err := elfNeeded(p); err == nil {
			t.Error("an offset at or past DT_STRSZ must be an error")
		}
	})
	t.Run("name offset beyond the file", func(t *testing.T) {
		p := mk("beyondfile")
		patchDyn(t, p, 1, 0, dtNeeded, 1<<40)
		if _, _, err := elfNeeded(p); err == nil {
			t.Error("an offset past the file must be an error")
		}
	})
	t.Run("unterminated name", func(t *testing.T) {
		p := mk("unterminated")
		// DT_STRTAB maps to file offset strOff; point the name at the tail.
		strOff := uint64(64 + 2*56)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		start := len(b)
		patchDyn(t, p, 1, 2, dtStrsz, 0) // no size bound: only the file's end
		patchDyn(t, p, 1, 0, dtNeeded, uint64(start)-strOff)
		b, err = os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5000; i++ {
			b = append(b, 'x')
		}
		if err := os.WriteFile(p, b, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, _, err := elfNeeded(p); err == nil || !strings.Contains(err.Error(), "unterminated") {
			t.Errorf("a name with no NUL before the end must say so: %v", err)
		}
	})
	_ = dtStrtab
}

func TestElfNeededEntryCountBound(t *testing.T) {
	dir := t.TempDir()
	mk := func(n int) []string {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("l%d.so", i)
		}
		return names
	}
	ok := filepath.Join(dir, "ok")
	writeELFProgNeeded(t, ok, mk(maxNeededEnts)...)
	if got, _, err := elfNeeded(ok); err != nil || len(got) != maxNeededEnts {
		t.Errorf("%d names must read: %d, %v", maxNeededEnts, len(got), err)
	}
	over := filepath.Join(dir, "over")
	writeELFProgNeeded(t, over, mk(maxNeededEnts+1)...)
	if _, _, err := elfNeeded(over); err == nil {
		t.Errorf("%d names must be refused", maxNeededEnts+1)
	}
}

func TestIsSharedObjectOfAMissingPath(t *testing.T) {
	if isSharedObject(filepath.Join(t.TempDir(), "absent")) {
		t.Error("a missing path is not a shared object")
	}
	if isSharedObject(t.TempDir()) {
		t.Error("a directory is not a shared object")
	}
}

func TestWhoProvidesMissingStore(t *testing.T) {
	defer panicIsFailure(t)
	if got := whoProvides("libfoo.so.1", filepath.Join(t.TempDir(), "absent"), nil, nil); got == "" {
		t.Error("a missing store must be reported, not read as empty")
	}
}

func TestAuditNeededOfNoInstallIsClean(t *testing.T) {
	defer panicIsFailure(t)
	f := &factory{requireDeclaredNeeded: true}
	if err := f.auditNeededOf(&pantry.Recipe{}, "app", build.Result{}); err != nil {
		t.Errorf("empty Install: %v", err)
	}
}

func TestElfNeededNoNeededEntriesIsEmptyNotAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "libnone.so.1")
	writeELFProgNeeded(t, p)             // dynamic table: DT_STRTAB, DT_STRSZ, DT_NULL
	patchDyn(t, p, 0, 0, 0x7000_0000, 0) // and no string table either
	got, isELF, err := elfNeeded(p)
	if err != nil || !isELF || len(got) != 0 {
		t.Errorf("no DT_NEEDED must read as none: %v %v %v", got, isELF, err)
	}
}

func TestElfNeededDynamicSegmentLargerThanTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "libbig.so.1")
	writeELFProgNeeded(t, p, "libfoo.so.1")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// PT_DYNAMIC is the second program header (offset 64+56); p_filesz is at +32.
	binary.LittleEndian.PutUint64(b[64+56+32:], uint64(len(b))+1)
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := elfNeeded(p); err == nil {
		t.Error("a PT_DYNAMIC larger than the file must be an error")
	}
}
