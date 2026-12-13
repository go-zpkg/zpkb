package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ovFile(project, why string) string {
	return "project = \"" + project + "\"\nwhy = \"" + why + "\"\nedits = [{ path = \"a\", set = 1 }]\n"
}

// ovDir writes name→body files into a fresh directory, in the order given.
func ovDir(t *testing.T, files [][2]string) string {
	t.Helper()
	d := t.TempDir()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(d, f[0]), []byte(f[1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// lockWith writes a lock of lib.org (to stdout, saved to a file) with the given
// --overrides ("" = none) and returns its path and text.
func lockWith(t *testing.T, p, ov string) (string, string) {
	t.Helper()
	args := []string{"--recipe-dir", p, "--platform", "linux/x86-64"}
	if ov != "" {
		args = append(args, "--overrides", ov)
	}
	var out, errb bytes.Buffer
	if code := runLock(append(args, "lib.org"), &out, &errb); code != 0 {
		t.Fatalf("lock: code=%d err=%q", code, errb.String())
	}
	path := filepath.Join(t.TempDir(), "l.hcl")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, out.String()
}

func checkWith(p, lock, ov string) (int, string, string) {
	args := []string{"--recipe-dir", p, "--check", lock}
	if ov != "" {
		args = append(args, "--overrides", ov)
	}
	var out, errb bytes.Buffer
	code := runLock(args, &out, &errb)
	return code, out.String(), errb.String()
}

func overridesLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "overrides") {
			return l
		}
	}
	return ""
}

func TestLockOverridesDigest(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	a := ovDir(t, [][2]string{{"x.hcl", ovFile("x.org", "one")}, {"y.hcl", ovFile("y.org", "two")}})
	// Same content, other directory, other file names, created in the other order.
	a2 := ovDir(t, [][2]string{{"b-y.hcl", ovFile("y.org", "two")}, {"a-x.hcl", ovFile("x.org", "one")}})
	b := ovDir(t, [][2]string{{"x.hcl", ovFile("x.org", "CHANGED")}, {"y.hcl", ovFile("y.org", "two")}})

	lockA, textA := lockWith(t, p, a)
	_, textA2 := lockWith(t, p, a2)
	if !strings.Contains(textA, `overrides        = "sha256:`) {
		t.Fatalf("no overrides digest in the header:\n%s", textA)
	}
	if overridesLine(textA) != overridesLine(textA2) {
		t.Errorf("digest depends on file order/names/path:\n%s\n%s", overridesLine(textA), overridesLine(textA2))
	}
	_, textA3 := lockWith(t, p, a)
	if overridesLine(textA) != overridesLine(textA3) {
		t.Errorf("digest not stable across runs")
	}
	lockB, _ := lockWith(t, p, b)
	lockNone, textNone := lockWith(t, p, "")
	if !strings.Contains(textNone, `overrides        = "none"`) {
		t.Errorf("a lock without overrides must say none:\n%s", textNone)
	}

	// A/A passes, including through the reordered twin of A.
	for _, ov := range []string{a, a2} {
		if code, _, e := checkWith(p, lockA, ov); code != 0 {
			t.Errorf("A/A: code=%d err=%q", code, e)
		}
	}
	// none/none passes.
	if code, _, e := checkWith(p, lockNone, ""); code != 0 {
		t.Errorf("none/none: code=%d err=%q", code, e)
	}
	// lock-with-A, checked with no overrides: refused, naming both and the flag.
	digestA := strings.TrimSuffix(strings.TrimPrefix(overridesLine(textA), `overrides        = "`), `"`)
	code, out, e := checkWith(p, lockA, "")
	if code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") || !strings.Contains(e, "--overrides") ||
		!strings.Contains(e, "none") || !strings.Contains(e, digestA) {
		t.Errorf("A/none: code=%d err=%q", code, e)
	}
	if strings.Contains(out, "moved") {
		t.Errorf("the spec diff ran before the refusal: %q", out)
	}
	// A/B refused, both ways.
	if code, _, e := checkWith(p, lockA, b); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("A/B: code=%d err=%q", code, e)
	}
	if code, _, e := checkWith(p, lockB, a); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("B/A: code=%d err=%q", code, e)
	}
	// none-lock checked with overrides: refused too.
	if code, _, e := checkWith(p, lockNone, a); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("none/A: code=%d err=%q", code, e)
	}
}

// A lock written before the field existed is not judged, with or without
// overrides: today's behaviour.
func TestLockWithoutOverridesFieldBehavesAsBefore(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	a := ovDir(t, [][2]string{{"x.hcl", ovFile("x.org", "one")}})
	_, text := lockWith(t, p, a)
	var old []string
	for _, l := range strings.Split(text, "\n") {
		if !strings.HasPrefix(l, "overrides") {
			old = append(old, l)
		}
	}
	oldLock := filepath.Join(t.TempDir(), "old.hcl")
	if err := os.WriteFile(oldLock, []byte(strings.Join(old, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ov := range []string{"", a} {
		if code, out, e := checkWith(p, oldLock, ov); code != 0 || !strings.Contains(out, "none moved") {
			t.Errorf("old lock, overrides=%q: code=%d out=%q err=%q", ov, code, out, e)
		}
	}
}
