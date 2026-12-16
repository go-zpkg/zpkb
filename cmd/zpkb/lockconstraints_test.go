package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/target"
	"github.com/go-zpkg/zpkb/versions"
)

// go-zpkg/packages#601: `zpkb lock` pinned zlib.net 1.4 beside python.org, whose
// recipe asks for =1.3.1, and cmake 4.5.1 beside libcxx.llvm.org, which builds
// with cmake <3.29. The lock agreed with nothing it said about itself.

const libRecipe = "versions:\n  - 1.3.1\n  - 1.4\ndistributable:\n  url: https://x/v{{version}}.tgz\nbuild:\n  script: [make]\n"

func appRecipe(runtime, buildDeps string) string {
	s := "versions:\n  - 2.0\ndistributable:\n  url: https://x/v{{version}}.tgz\n"
	if runtime != "" {
		s += "dependencies:\n  " + runtime + "\n"
	}
	s += "build:\n"
	if buildDeps != "" {
		s += "  dependencies:\n    " + buildDeps + "\n"
	}
	return s + "  script: [make]\n"
}

func lockOnce(t *testing.T, recipes map[string]string, roots ...string) (code int, out, errs string) {
	t.Helper()
	p, _ := lockbed(t, recipes)
	var o, e bytes.Buffer
	args := append([]string{"--recipe-dir", p, "--platform", "linux/x86-64"}, roots...)
	code = runLock(args, &o, &e)
	return code, o.String(), e.String()
}

// A dependent's constraint chooses the version of what it depends on, rather
// than the newest being pinned and the disagreement left in the file.
func TestLockPicksTheNewestVersionItsDependentsAccept(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, "app.org")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("lib.org was not held to =1.3.1:\n%s", out)
	}
}

// The control: with nothing demanded the newest still wins.
func TestLockStillTakesTheNewestWhenNothingIsDemanded(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "*"`, ""),
		"lib.org": libRecipe,
	}, "app.org")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.4"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// Two dependents that cannot both be satisfied are a failure that names the
// constraints, not a lock that picks one and hides the other.
func TestLockRefusesDemandsNoVersionSatisfies(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"two.org": appRecipe(`lib.org: "=1.4"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "two.org")
	if code != 1 {
		t.Fatalf("code=%d; want 1", code)
	}
	if !strings.Contains(errs, "no version satisfies every demand: =1.3.1 and =1.4") {
		t.Errorf("the constraints are not named: %q", errs)
	}
}

// A root's own constraint chooses, and a dependent that disagrees is named.
func TestLockNamesTheRootConstraintThatContradictsADependent(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "lib.org@1.4")
	if code != 1 || !strings.Contains(errs, `the root constraint "1.4" picks 1.4, which does not satisfy every demand: =1.3.1`) {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// A root that agrees with its dependents keeps its own pick.
func TestLockKeepsARootConstraintThatAgreesWithItsDependents(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "lib.org@1.3.1")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// A root-constraint resolution error is passed through, not swallowed.
func TestLockPickRefusesWhenTheRootConstraintResolvesNothing(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "lib.org@9")
	if code != 1 || !strings.Contains(errs, "unresolved: lib.org (versions: no candidate version matched)") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// lockPick, driven directly: the two refusals, each by its own words.
func TestLockPick(t *testing.T) {
	spec := []any{"1.3.1", "1.4"}
	if v, _, err := lockPick(spec, "", []string{"=1.3.1"}); err != nil || v != "1.3.1" {
		t.Errorf("v=%q err=%v", v, err)
	}
	if v, _, err := lockPick(spec, "", []string{"=1.3.1", "=1.4"}); err == nil || v != "" ||
		!strings.Contains(err.Error(), "no version satisfies every demand: =1.3.1 and =1.4 (2 candidate(s))") {
		t.Errorf("v=%q err=%v", v, err)
	}
	if v, _, err := lockPick(spec, "9", []string{"=1.3.1"}); err == nil || v != "" ||
		!strings.Contains(err.Error(), "no candidate version matched") {
		t.Errorf("v=%q err=%v", v, err)
	}
}

// A listing that fails is an unresolved project, never a guessed pin.
func TestLockPickRefusesAListingThatFails(t *testing.T) {
	prev := lockList
	lockList = func(any) ([]versions.VersionTag, error) { return nil, errors.New("registry down") }
	t.Cleanup(func() { lockList = prev })
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}, "app.org")
	if code != 1 || !strings.Contains(errs, "registry down") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// ⛔ THE LIBCXX SHAPE: a BUILD dependency's ceiling. The closure walk reads
// runtime edges only, so cmake is not demanded of anything it can choose by;
// the lock must still refuse a pin set in which the build cannot run.
func TestLockRefusesAPinThatBreaksABuildDependency(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("", `lib.org: "=1.3.1"`),
		"lib.org": libRecipe,
	}, "app.org", "lib.org")
	if code != 1 {
		t.Fatalf("code=%d; want 1", code)
	}
	if !strings.Contains(errs, `app.org 2.0: build dependency lib.org "=1.3.1" is not satisfied by the pinned 1.4`) {
		t.Errorf("the violated edge is not named: %q", errs)
	}
	if out == "" {
		t.Errorf("the lock was not written beside its report")
	}
}

// The same edge, satisfied, is quiet.
func TestLockAcceptsPinsThatSatisfyABuildDependency(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("", `lib.org: "=1.3.1"`),
		"lib.org": libRecipe,
	}, "app.org", "lib.org@1.3.1")
	if code != 0 {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// pinViolations, driven directly: runtime edges, an unparseable pin, a
// dependency the lock does not pin, and a project whose recipe cannot be read.
func TestPinViolations(t *testing.T) {
	p, _ := lockbed(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	})
	set, err := logical.LoadDir("")
	if err != nil {
		t.Fatal(err)
	}
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	pin := func(proj, v string) lockedPin { return lockedPin{Project: proj, Version: v} }

	got := pinViolations(set, "", p, tgt, []lockedPin{pin("app.org", "2.0"), pin("lib.org", "1.4")})
	if len(got) != 1 || !strings.Contains(got[0], `runtime dependency lib.org "=1.3.1"`) {
		t.Errorf("runtime edge: %v", got)
	}
	if got := pinViolations(set, "", p, tgt, []lockedPin{pin("app.org", "2.0"), pin("lib.org", "1.3.1")}); len(got) != 0 {
		t.Errorf("a satisfied edge was refused: %v", got)
	}
	// "cannot compare" must not read as "holds".
	if got := pinViolations(set, "", p, tgt, []lockedPin{pin("app.org", "2.0"), pin("lib.org", "not-a-version")}); len(got) != 1 {
		t.Errorf("an unparseable pin was accepted: %v", got)
	}
	// A dependency the lock did not choose is not judged here.
	if got := pinViolations(set, "", p, tgt, []lockedPin{pin("app.org", "2.0")}); len(got) != 0 {
		t.Errorf("an unpinned dependency was judged: %v", got)
	}
	// A pin with no recipe is reported by the pick, not twice.
	if got := pinViolations(set, "", p, tgt, []lockedPin{pin("ghost.org", "1")}); len(got) != 0 {
		t.Errorf("a missing recipe was reported here: %v", got)
	}
}
