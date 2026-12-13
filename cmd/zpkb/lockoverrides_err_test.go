package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithOverridesFieldWithoutAnchorIsRefused(t *testing.T) {
	got, err := withOverridesField("a = 1\n", "none")
	if err == nil || !strings.Contains(err.Error(), "LOCK-OVERRIDES-ANCHOR") || got != "" {
		t.Errorf("got %q, %v", got, err)
	}
	ok, err := withOverridesField("a = 1\npinned           = true\n", "none")
	if err != nil || ok != "a = 1\noverrides        = \"none\"\npinned           = true\n" {
		t.Errorf("got %q, %v", ok, err)
	}
}

func TestLockRefusesALayoutWithoutTheAnchor(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	old := lockRenderer
	lockRenderer = func(lockDoc) string { return "lockfile_version = 1\n" }
	defer func() { lockRenderer = old }()
	var out, errb bytes.Buffer
	code := runLock([]string{"--recipe-dir", p, "--platform", "linux/x86-64", "lib.org"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "LOCK-OVERRIDES-ANCHOR") || out.Len() != 0 {
		t.Errorf("code=%d err=%q out=%q", code, errb.String(), out.String())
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
	if code := checkLockOverrides(missing, "", nil, &errb); code != 2 || !strings.Contains(errb.String(), "lock:") {
		t.Errorf("unreadable lock: code=%d err=%q", code, errb.String())
	}
	// A lock that carries the field, checked against overrides that do not parse.
	with := filepath.Join(dir, "with.hcl")
	if err := os.WriteFile(with, []byte("overrides = \"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := ovDir(t, [][2]string{{"broken.hcl", "project \"x\" {\n"}})
	errb.Reset()
	if code := checkLockOverrides(with, broken, nil, &errb); code != 2 || !strings.Contains(errb.String(), "lock:") {
		t.Errorf("unparseable overrides: code=%d err=%q", code, errb.String())
	}
}
