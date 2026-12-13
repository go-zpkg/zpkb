package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lockRoots writes a lock of the given roots with --overrides ov ("" = none)
// and returns its file and text; unlike lockWith it takes the exit code the
// caller expects, because a lock with an unresolved project still writes its
// file (exit 1).
func lockRoots(t *testing.T, p, ov string, wantCode int, roots ...string) (string, string) {
	t.Helper()
	args := []string{"--recipe-dir", p, "--platform", "linux/x86-64"}
	if ov != "" {
		args = append(args, "--overrides", ov)
	}
	var out, errb bytes.Buffer
	if code := runLock(append(args, roots...), &out, &errb); code != wantCode {
		t.Fatalf("lock: code=%d want %d err=%q", code, wantCode, errb.String())
	}
	path := filepath.Join(t.TempDir(), "l.hcl")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, out.String()
}

// An override on a SET changes which projects get locked, though the set is
// expanded away and never pinned. The digest must cover it, or the check
// without the overrides reports the extra member as "gone from the closure": an
// overrides change read as a moved pantry.
func TestLockOverridesOnASetMoveTheDigest(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"kit":     "members:\n  \"lib.org\": \"*\"\n",
		"lib.org": lockableRecipe,
		"extra":   lockableRecipe,
	})
	addMember := ovDir(t, [][2]string{{"kit.hcl", "project = \"kit\"\nwhy = \"w\"\nedits = [{ path = \"members.extra\", set = \"*\", why = \"w\" }]\n"}})
	lockA, textA := lockRoots(t, p, addMember, 0, "kit")
	if !strings.Contains(textA, `"extra" = {`) {
		t.Fatalf("the override did not add the member (fixture is wrong):\n%s", textA)
	}
	if !strings.Contains(textA, `overrides        = "sha256:`) {
		t.Fatalf("a lock produced by a set override must carry a digest:\n%s", textA)
	}
	lockNone, textNone := lockRoots(t, p, "", 0, "kit")
	if !strings.Contains(textNone, `overrides        = "none"`) {
		t.Fatalf("no overrides must say none:\n%s", textNone)
	}
	if code, _, e := checkWith(p, lockA, addMember); code != 0 {
		t.Errorf("A/A: code=%d err=%q", code, e)
	}
	if code, _, e := checkWith(p, lockNone, ""); code != 0 {
		t.Errorf("none/none: code=%d err=%q", code, e)
	}
	// A/none: refused BEFORE the spec diff.
	code, out, e := checkWith(p, lockA, "")
	if code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") || strings.Contains(out, "moved") || strings.Contains(e, "gone from the closure") {
		t.Errorf("A/none: code=%d out=%q err=%q", code, out, e)
	}
	if code, _, e := checkWith(p, lockNone, addMember); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("none/A: code=%d err=%q", code, e)
	}
}

// An override on a project nothing read (not a root, not a set walked, not in
// the closure) still does not move the digest, with sets in play.
func TestLockOverridesOutsideEverythingReadDoNotMoveTheSetDigest(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"kit":     "members:\n  \"lib.org\": \"*\"\n",
		"lib.org": lockableRecipe,
	})
	unrelated := ovDir(t, [][2]string{{"x.hcl", ovFile("x.org", "one")}})
	lock, text := lockRoots(t, p, unrelated, 0, "kit")
	if !strings.Contains(text, `overrides        = "none"`) {
		t.Errorf("an override of a project nothing read must read as none:\n%s", text)
	}
	other := ovDir(t, [][2]string{{"x.hcl", ovFileSet("x.org", "one", 9)}})
	if code, _, e := checkWith(p, lock, other); code != 0 {
		t.Errorf("an unrelated edit moved the check: code=%d err=%q", code, e)
	}
}

// A project the closure walked but resolveLock dropped as unresolved is never a
// pin, yet its recipe was read with the overrides applied.
func TestLockOverridesOnAnUnresolvedProjectMoveTheDigest(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"bad.org": "distributable:\n  url: https://x/v{{version}}.tgz\nbuild:\n  script: [make]\n",
		"lib":     lockableRecipe,
	})
	addDep := ovDir(t, [][2]string{{"bad.hcl", "project = \"bad.org\"\nwhy = \"w\"\nedits = [{ path = \"dependencies.lib\", set = \"*\", why = \"w\" }]\n"}})
	lockA, textA := lockRoots(t, p, addDep, 1, "bad.org")
	if strings.Contains(textA, `"bad.org" = {`) || !strings.Contains(textA, `"lib" = {`) {
		t.Fatalf("fixture: bad.org must be unpinned and lib pinned:\n%s", textA)
	}
	if !strings.Contains(textA, `overrides        = "sha256:`) {
		t.Errorf("the override of an unresolved project is not in the digest:\n%s", textA)
	}
	if code, _, e := checkWith(p, lockA, ""); code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") {
		t.Errorf("A/none: code=%d err=%q", code, e)
	}
	if code, _, e := checkWith(p, lockA, addDep); code == 2 {
		t.Errorf("A/A was refused: err=%q", e)
	}
}

// A dependency with no recipe is skipped by the walk with a warning, which is
// ordinary. --check used to pass a nil warn and crash on it.
func TestCheckOfALockWithASkippedDependencyDoesNotCrash(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"lib.org": "dependencies:\n  nowhere.org: '*'\n" + lockableRecipe,
	})
	lock, text := lockWith(t, p, "")
	if !strings.Contains(text, `overrides        = "none"`) {
		t.Fatalf("fixture:\n%s", text)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("--check panicked on a skipped dependency: %v", r)
		}
	}()
	if code, _, e := checkWith(p, lock, ""); code != 0 {
		t.Errorf("check: code=%d err=%q", code, e)
	}
}

// An override that makes a dependency's recipe FAIL to load keeps it out of
// the closure's order, yet the override acted: it is in the digest.
func TestLockOverridesThatBreakADependencyMoveTheDigest(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"lib.org": "dependencies:\n  dep.org: '*'\n" + lockableRecipe,
		"dep.org": lockableRecipe,
	})
	breakDep := ovDir(t, [][2]string{{"dep.hcl", "project = \"dep.org\"\nwhy = \"w\"\nedits = [{ path = \"versions\", set = 5, why = \"w\" }]\n"}})
	lockA, textA := lockWith(t, p, breakDep)
	if strings.Contains(textA, `"dep.org" = {`) {
		t.Fatalf("fixture: the broken dependency must not be pinned:\n%s", textA)
	}
	if !strings.Contains(textA, `overrides        = "sha256:`) {
		t.Fatalf("an override that broke a dependency is not in the digest:\n%s", textA)
	}
	code, out, e := checkWith(p, lockA, "")
	if code != 2 || !strings.Contains(e, "LOCK-OVERRIDES-MISMATCH") || strings.Contains(out, "moved") {
		t.Errorf("A/none: code=%d out=%q err=%q", code, out, e)
	}
	if code, _, e := checkWith(p, lockA, breakDep); code == 2 {
		t.Errorf("A/A refused: %q", e)
	}
}
