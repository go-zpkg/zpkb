package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/target"
)

// go-zpkg/packages#601: the planner a pass runs, over a lock, offline. Each test
// names one thing a pass would have refused after hours of building.

func planPin(proj, v string) lockedPin {
	return lockedPin{Project: proj, Version: v, Tag: "v" + v}
}

var planTgt = target.Target{Platform: "linux", Arch: "x86-64"}

// toolchainAt is a recipe listing exactly one version.
func toolchainAt(v string) string {
	return "versions:\n  - " + v + "\ndistributable:\n  url: https://x/v{{version}}.tgz\nbuild:\n  script: [make]\n"
}

// toolchain is every project the base toolchain injects into a build, with a
// recipe and a pin each, at a version its constraint takes.
func toolchain() (recipes map[string]string, pins []lockedPin) {
	recipes = map[string]string{}
	for _, spec := range build.EvalToolDepsAt("x.org", nil, nil, planTgt, "1.0") {
		proj := build.SpecProject(spec)
		v := "1.0"
		switch proj {
		case "gnu.org/gawk":
			v = "5.4.2"
		case "perl.org":
			v = "5.44.0"
		}
		recipes[proj] = toolchainAt(v)
		pins = append(pins, planPin(proj, v))
	}
	return recipes, pins
}

// planOf plans a lock holding pins AND the toolchain, so the only failures are
// the ones a test put there.
func planOf(t *testing.T, recipes map[string]string, pins ...lockedPin) []string {
	t.Helper()
	tc, tcPins := toolchain()
	for k, v := range tc {
		recipes[k] = v
	}
	return planBare(t, recipes, append(pins, tcPins...)...)
}

func planBare(t *testing.T, recipes map[string]string, pins ...lockedPin) []string {
	t.Helper()
	p, _ := lockbed(t, recipes)
	set, err := logical.LoadDir("")
	if err != nil {
		t.Fatal(err)
	}
	return planLock(set, "", p, planTgt, lockDoc{Platform: "linux/x86-64", Pins: pins})
}

func joined(got []string) string { return strings.Join(got, "\n") }

func want(t *testing.T, got []string, n int, words ...string) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("want %d failure(s), got %d:\n%s", n, len(got), joined(got))
	}
	for _, w := range words {
		if !strings.Contains(joined(got), w) {
			t.Errorf("no failure says %q:\n%s", w, joined(got))
		}
	}
}

func TestPlanLockCleanLockPlansCleanly(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, planPin("app.org", "2.0"), planPin("lib.org", "1.3.1"))
	want(t, got, 0)
}

func TestPlanLockRefusesAViolatedRuntimeConstraint(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, planPin("app.org", "2.0"), planPin("lib.org", "1.4"))
	want(t, got, 1, `PLAN FAIL app.org 2.0: resolve deps: no version of lib.org satisfies "=1.3.1": the lock pins 1.4`)
}

func TestPlanLockRefusesAViolatedBuildConstraint(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe("", `lib.org: ">=1<1.4"`),
		"lib.org": libRecipe,
	}, planPin("app.org", "2.0"), planPin("lib.org", "1.4"))
	want(t, got, 1, "PLAN FAIL app.org 2.0", `satisfies ">=1<1.4"`, "the lock pins 1.4")
}

func TestPlanLockListsEveryFailureNotTheFirst(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org":   appRecipe(`lib.org: "=1.3.1"`, `tool.org: "^9"`),
		"other.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org":   libRecipe,
		"tool.org":  libRecipe,
	}, planPin("app.org", "2.0"), planPin("other.org", "2.0"), planPin("lib.org", "1.4"), planPin("tool.org", "1.4"))
	want(t, got, 3, "PLAN FAIL app.org 2.0", "PLAN FAIL other.org 2.0", `no version of tool.org satisfies "^9"`)
}

func TestPlanLockRefusesADependencyTheLockDoesNotPin(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, planPin("app.org", "2.0"))
	want(t, got, 1, `lib.org "=1.3.1": the lock does not pin it`, "cannot be known offline")
}

func TestPlanLockRefusesAPinThatIsNotAVersion(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, planPin("app.org", "2.0"), lockedPin{Project: "lib.org", Version: "", Tag: "x"})
	if !strings.Contains(joined(got), `the lock pins "", which is not a version`) {
		t.Errorf("an unparseable pin was not refused by name:\n%s", joined(got))
	}
}

func TestPlanLockRefusesAPinWithNoRecipe(t *testing.T) {
	got := planOf(t, map[string]string{"lib.org": libRecipe},
		planPin("lib.org", "1.3.1"), planPin("ghost.org", "1.0"))
	want(t, got, 1, "PLAN FAIL ghost.org 1.0: no recipe")
}

func TestPlanLockRefusesAPinWithNoTag(t *testing.T) {
	got := planOf(t, map[string]string{"lib.org": libRecipe},
		lockedPin{Project: "lib.org", Version: "1.3.1"})
	want(t, got, 1, "PLAN FAIL lib.org 1.3.1", build.RefusalPinWithoutTag)
}

// The base toolchain is injected into every build and is not part of Plan's
// closure; the lock must pin it, at a version the toolchain's constraint takes.
func TestPlanLockAsksTheBaseToolchainToo(t *testing.T) {
	tc, tcPins := toolchain()
	tc["lib.org"] = libRecipe
	// Pin only lib.org: every toolchain member is missing.
	got := planBare(t, tc, planPin("lib.org", "1.3.1"))
	if !strings.Contains(joined(got), `gnu.org/gawk "`+build.ToolchainGawk+`": the lock does not pin it`) {
		t.Fatalf("an unpinned toolchain member was let through:\n%s", joined(got))
	}
	// Pin gawk at a version its constraint refuses.
	var wrong []lockedPin
	for _, p := range tcPins {
		if p.Project == "gnu.org/gawk" {
			p = planPin(p.Project, "1.3.1")
		}
		wrong = append(wrong, p)
	}
	got = planBare(t, tc, append(wrong, planPin("lib.org", "1.3.1"))...)
	if !strings.Contains(joined(got), `no version of gnu.org/gawk satisfies "`+build.ToolchainGawk+`": the lock pins 1.3.1`) {
		t.Fatalf("a toolchain pin the constraint refuses was let through:\n%s", joined(got))
	}
}

func TestPlanLockReportsAPlanErrorThatHasNoMiss(t *testing.T) {
	// A recipe that cannot be planned for another reason than a dependency:
	// the lock's tag is not the one the recipe derives for that version.
	got := planOf(t, map[string]string{"lib.org": libRecipe}, lockedPin{Project: "lib.org", Version: "1.3.1", Tag: "bogus"})
	if len(got) != 1 || !strings.HasPrefix(got[0], "PLAN FAIL lib.org 1.3.1: LOCK-TAG-MISMATCH") {
		t.Fatalf("a plan error was lost or doubled: %v", got)
	}
}

func planLockFile(t *testing.T, recipes map[string]string, roots ...string) (lock, recipeDir string) {
	t.Helper()
	p, files := lockbed(t, recipes)
	var o, e bytes.Buffer
	args := append([]string{"--recipe-dir", p, "--platform", "linux/x86-64", "-o", "/lock.hcl"}, roots...)
	if code := runLock(args, &o, &e); code != 0 {
		t.Fatalf("lock: code=%d %s", code, e.String())
	}
	lock = filepath.Join(t.TempDir(), "lock.hcl")
	if err := os.WriteFile(lock, (*files)["/lock.hcl"], 0o644); err != nil {
		t.Fatal(err)
	}
	return lock, p
}

func TestRunPlanExitCodes(t *testing.T) {
	lock, p := planLockFile(t, map[string]string{"lib.org": libRecipe}, "lib.org")
	run := func(args ...string) (int, string, string) {
		var o, e bytes.Buffer
		c := runPlan(args, &o, &e)
		return c, o.String(), e.String()
	}
	// The lock holds lib.org alone, and a bare lock has no toolchain: the
	// toolchain members are named as the unpinned they are.
	code, out, errs := run("--lock", lock, "--recipe-dir", p)
	if code != 1 || !strings.Contains(out, "PLAN FAIL") || !strings.Contains(errs, "failure(s) over 1 pin(s) for linux/x86-64") {
		t.Errorf("a failing lock: code=%d out=%q err=%q", code, out, errs)
	}
	if code, _, errs := run(); code != 2 || !strings.Contains(errs, "--lock is required") {
		t.Errorf("no --lock: %d %q", code, errs)
	}
	// The lock is given BEFORE the bad flag, so a parse error that was ignored
	// would carry on and plan it (exit 1), not stop (exit 2).
	if code, _, errs := run("--lock", lock, "--recipe-dir", p, "--nope"); code != 2 || !strings.Contains(errs, "flag provided but not defined: -nope") {
		t.Errorf("a bad flag: %d %q", code, errs)
	}
	// Ignoring a read error would still exit 2, on the platform of a lock that
	// was never read: the message names which refusal it was.
	absent := filepath.Join(t.TempDir(), "absent")
	if code, _, errs := run("--lock", absent); code != 2 || !strings.Contains(errs, absent) || strings.Contains(errs, "os/arch") {
		t.Errorf("an unreadable lock: %d %q", code, errs)
	}
	if code, _, errs := run("--lock", lock, "--recipe-dir", p, "--platform", "linux"); code != 2 || !strings.Contains(errs, "is not os/arch") {
		t.Errorf("a platform with no arch: %d %q", code, errs)
	}
	if code, _, errs := run("--lock", lock, "--recipe-dir", p, "--overrides", filepath.Join(t.TempDir(), "absent")); code != 2 || !strings.Contains(errs, "LOCK-OVERRIDES-DIR") {
		t.Errorf("an unreadable overrides dir: %d %q", code, errs)
	}
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "x.hcl"), []byte("this is {{ not hcl"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run("--lock", lock, "--recipe-dir", p, "--overrides", bad); code != 2 || errs == "" {
		t.Errorf("an unparseable override: %d %q", code, errs)
	}
}

func TestRunPlanCleanExitsZero(t *testing.T) {
	recipes, _ := toolchain()
	recipes["lib.org"] = libRecipe
	roots := []string{"lib.org"}
	for proj := range recipes {
		roots = append(roots, proj)
	}
	lock, p := planLockFile(t, recipes, roots...)
	var o, e bytes.Buffer
	if code := runPlan([]string{"--lock", lock, "--recipe-dir", p}, &o, &e); code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, o.String(), e.String())
	}
	if !strings.Contains(o.String(), "plan cleanly") {
		t.Errorf("it did not say so: %q", o.String())
	}
}

// depSpec renders a bare number and `=X` as `project@X`; a constraint taken from
// that rendering is "@1", which nothing satisfies, and a toolchain member or a
// build dependency written this way was refused although the lock held a version
// it accepts (the lock of go-zpkg/packages#601: `ninja-build.org: 1`).
func TestPlanLockAcceptsABareNumberAndAnExactBuildConstraint(t *testing.T) {
	recipes := map[string]string{
		"app.org":  appRecipe("", "lib.org: 1\n    tool.org: \"=1.3.1\""),
		"lib.org":  libRecipe,
		"tool.org": libRecipe,
	}
	pins := []lockedPin{planPin("app.org", "2.0"), planPin("lib.org", "1.4"), planPin("tool.org", "1.3.1")}
	want(t, planOf(t, recipes, pins...), 0)
	// And they still refuse what they must: the exact one pinned elsewhere.
	pins[2] = planPin("tool.org", "1.4")
	got := planOf(t, recipes, pins...)
	want(t, got, 1, `no version of tool.org satisfies "=1.3.1": the lock pins 1.4`)
}

// A pin that cannot be planned for its own reason is listed WITH the dependency
// that is out of range, not instead of it.
func TestPlanLockListsAPlanErrorBesideAnUnsatisfiedDependency(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe("", `lib.org: "=1.3.1"`),
		"lib.org": libRecipe,
	}, lockedPin{Project: "app.org", Version: "2.0", Tag: "bogus"}, planPin("lib.org", "1.4"))
	want(t, got, 2, "LOCK-TAG-MISMATCH", `no version of lib.org satisfies "=1.3.1"`)
}

// A plan over recipes other than the ones the lock was made from answers about
// other recipes; it is refused before it can say "clean".
func TestRunPlanRefusesACheckoutThatIsNotTheLocksCommit(t *testing.T) {
	lock, p := planLockFile(t, map[string]string{"lib.org": libRecipe}, "lib.org")
	run := func(args ...string) (int, string) {
		var o, e bytes.Buffer
		return runPlan(args, &o, &e), e.String()
	}
	moved := t.TempDir()
	if _, err := gogit.PlainInit(moved, false); err != nil {
		t.Fatal(err)
	}
	code, errs := run("--lock", lock, "--recipe-dir", moved)
	if code != 2 || !strings.Contains(errs, "the pantry checkout is at (no HEAD)") || !strings.Contains(errs, "not a git checkout") {
		t.Errorf("a moved pantry: %d %q", code, errs)
	}
	code, errs = run("--lock", lock, "--recipe-dir", p, "--overlay", moved)
	if code != 2 || !strings.Contains(errs, "the overlay checkout is at (no HEAD), the lock was made from (none)") {
		t.Errorf("a moved overlay: %d %q", code, errs)
	}
}
