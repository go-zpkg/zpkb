package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func ovFile(project, why string) string { return ovFileSet(project, why, 1) }

func ovFileSet(project, why string, n int) string {
	return "project = \"" + project + "\"\nwhy = \"" + why + "\"\nedits = [{ path = \"a\", set = " + strconv.Itoa(n) + ", why = \"" + why + "\" }]\n"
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
	// lib.org is the locked project; y.org is outside its closure.
	a := ovDir(t, [][2]string{{"x.hcl", ovFile("lib.org", "one")}, {"y.hcl", ovFile("y.org", "two")}})
	// Same content, other directory, other file names, created in the other order.
	a2 := ovDir(t, [][2]string{{"b-y.hcl", ovFile("y.org", "two")}, {"a-x.hcl", ovFile("lib.org", "one")}})
	b := ovDir(t, [][2]string{{"x.hcl", ovFileSet("lib.org", "one", 2)}, {"y.hcl", ovFile("y.org", "two")}})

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

// One overrides directory is shared by every lock. An edit to a project the
// lock does not pin, or to a comment or a `why`, must not fail its check; an
// edit to an override of a pinned project must.
func TestLockOverridesOutsideTheClosureDoNotMoveTheCheck(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	base := ovDir(t, [][2]string{{"lib.hcl", ovFile("lib.org", "one")}, {"x.hcl", ovFile("x.org", "one")}})
	lock, text := lockWith(t, p, base)
	if !strings.Contains(text, `overrides        = "sha256:`) {
		t.Fatalf("no digest:\n%s", text)
	}
	// An override of an unrelated project, edited and added.
	other := ovDir(t, [][2]string{{"lib.hcl", ovFile("lib.org", "one")}, {"x.hcl", ovFileSet("x.org", "one", 7)}, {"z.hcl", ovFile("z.org", "new")}})
	if code, _, e := checkWith(p, lock, other); code != 0 {
		t.Errorf("an override outside the closure moved the check: code=%d err=%q", code, e)
	}
	// A comment, a layout change and a new `why` on the pinned project's override.
	pretty := ovDir(t, [][2]string{{"lib.hcl", "# why we patch lib\n\n" + ovFile("lib.org", "a better reason")}})
	if code, _, e := checkWith(p, lock, pretty); code != 0 {
		t.Errorf("a comment/why edit moved the check: code=%d err=%q", code, e)
	}
	// An operand of the pinned project's override.
	changed := ovDir(t, [][2]string{{"lib.hcl", ovFileSet("lib.org", "one", 2)}, {"x.hcl", ovFile("x.org", "one")}})
	if code, _, e := checkWith(p, lock, changed); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("an edited operand passed: code=%d err=%q", code, e)
	}
	// Overrides that touch nothing in the closure read as none.
	unrelated := ovDir(t, [][2]string{{"x.hcl", ovFile("x.org", "one")}})
	_, textNone := lockWith(t, p, unrelated)
	if !strings.Contains(textNone, `overrides        = "none"`) {
		t.Errorf("overrides outside the closure must read as none:\n%s", textNone)
	}
}

// checkOverridesDir on both sides of each guard. A crash is reported as this
// test's failure, so it runs before the CLI test below, which a crash would
// end with the whole binary.
func TestCheckOverridesDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(d string) (err error, crashed any) {
		defer func() { crashed = recover() }()
		return checkOverridesDir(d), nil
	}
	for _, c := range []struct {
		dir, says string
	}{
		{"", ""},
		{t.TempDir(), ""},
		{filepath.Join(t.TempDir(), "nope"), "cannot be read"},
		{file, "is not a directory"},
	} {
		err, crashed := check(c.dir)
		switch {
		case crashed != nil:
			t.Errorf("%q: crashed (%v), want a refusal or nil", c.dir, crashed)
		case c.says == "" && err != nil:
			t.Errorf("%q: refused (%v), want nil", c.dir, err)
		case c.says != "" && (err == nil || !strings.Contains(err.Error(), "LOCK-OVERRIDES-DIR") || !strings.Contains(err.Error(), c.says)):
			t.Errorf("%q: got %v, want LOCK-OVERRIDES-DIR %q", c.dir, err, c.says)
		}
	}
}

// A mistyped --overrides must not read as "no overrides".
func TestLockRefusesAMissingOverridesDirectory(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	lock, _ := lockWith(t, p, ovDir(t, [][2]string{{"lib.hcl", ovFile("lib.org", "one")}}))
	missing := filepath.Join(t.TempDir(), "nope")
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{missing, file} {
		if code, _, e := checkWith(p, lock, d); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-DIR") {
			t.Errorf("check with %q: code=%d err=%q", d, code, e)
		}
		var out, errb bytes.Buffer
		code := runLock([]string{"--recipe-dir", p, "--platform", "linux/x86-64", "--overrides", d, "lib.org"}, &out, &errb)
		if code != 2 || !strings.Contains(errb.String(), "LOCK-OVERRIDES-DIR") || out.Len() != 0 {
			t.Errorf("write with %q: code=%d err=%q", d, code, errb.String())
		}
	}
}

// A header that is present but empty or not a string must not switch the check off.
func TestLockRefusesAMalformedOverridesHeader(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	_, text := lockWith(t, p, "")
	// The refusal names what it found, so a user can tell an emptied header
	// from a mistyped one.
	for repl, says := range map[string]string{
		`overrides        = ""`:       "is an empty string",
		`overrides        = 7`:        "is not a string (",
		`overrides        = ["none"]`: "is not a string (",
	} {
		bad := strings.Replace(text, `overrides        = "none"`, repl, 1)
		if bad == text {
			t.Fatalf("no header to replace:\n%s", text)
		}
		path := filepath.Join(t.TempDir(), "bad.hcl")
		if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, out, e := checkWith(p, path, ""); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MALFORMED") || !strings.Contains(e, says) || strings.Contains(out, "none moved") {
			t.Errorf("%s: want %q; code=%d out=%q err=%q", repl, says, code, out, e)
		}
	}
}

// A lock written before the field existed is not judged, with or without
// overrides: today's behaviour.
func TestLockWithoutOverridesFieldBehavesAsBefore(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	a := ovDir(t, [][2]string{{"x.hcl", ovFile("lib.org", "one")}})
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
