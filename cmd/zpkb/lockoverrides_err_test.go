package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithOverridesFieldWithoutAnchorAppends(t *testing.T) {
	got := withOverridesField("a = 1\n", "none")
	if got != "a = 1\noverrides        = \"none\"\n" {
		t.Errorf("got %q", got)
	}
}

func TestLockOverridesErrorPaths(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "absent.hcl")
	if _, _, err := lockOverridesOf(missing); err == nil {
		t.Error("a missing lock must be an error")
	}
	bad := filepath.Join(dir, "bad.hcl")
	if err := os.WriteFile(bad, []byte("overrides = "), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lockOverridesOf(bad); err == nil {
		t.Error("an unparseable lock must be an error")
	}
	var errb bytes.Buffer
	if code := checkLockOverrides(missing, "", &errb); code != 2 || !strings.Contains(errb.String(), "lock:") {
		t.Errorf("unreadable lock: code=%d err=%q", code, errb.String())
	}
	// A lock that carries the field, checked against overrides that do not parse.
	with := filepath.Join(dir, "with.hcl")
	if err := os.WriteFile(with, []byte("overrides = \"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := ovDir(t, [][2]string{{"broken.hcl", "project \"x\" {\n"}})
	errb.Reset()
	if code := checkLockOverrides(with, broken, &errb); code != 2 || !strings.Contains(errb.String(), "lock:") {
		t.Errorf("unparseable overrides: code=%d err=%q", code, errb.String())
	}
}
