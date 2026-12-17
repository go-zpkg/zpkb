package main

import (
	"bytes"
	"errors"
	"fmt"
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
// runtime edges only, so the pick must read the build edge too: cmake <3.29
// chooses cmake 3.28, it is not pinned at 4.5 and reported afterwards.
func TestLockPicksByABuildDependencyConstraint(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("", `lib.org: "=1.3.1"`),
		"lib.org": libRecipe,
	}, "app.org", "lib.org")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// A root that names a version the build dependency forbids is refused, with the
// root constraint and the edge both named.
func TestLockRefusesARootThatBreaksABuildDependency(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("", `lib.org: "=1.3.1"`),
		"lib.org": libRecipe,
	}, "app.org", "lib.org@1.4")
	if code != 1 || !strings.Contains(errs, `the root constraint "1.4" picks 1.4, which does not satisfy every demand: =1.3.1`) {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// A scope that does not hold at the CHOSEN version of the dependent is not a
// demand: at 2.0 only =1.4 is asked, the `<2` bound belongs to 1.x. Read as the
// union of every scope, the two demands were "no version satisfies".
func TestLockReadsAConstraintAtTheDependentsChosenVersion(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{
		"app.org": "versions:\n  - 2.0\ndistributable:\n  url: https://x/v{{version}}.tgz\n" +
			"dependencies:\n  lib.org: \"=1.4\"\n  \"<2\":\n    lib.org: \"=1.3.1\"\nbuild:\n  script: [make]\n",
		"lib.org": libRecipe,
	}, "app.org")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.4"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// backtrackRecipes: the newest app asks for lib =1.4, two.org for lib =1.3.1.
// The newest app cannot stand beside two.org; app 1.0 asks nothing and can.
func backtrackRecipes() map[string]string {
	return map[string]string{
		"app.org": "versions:\n  - 2.0\n  - 1.0\ndistributable:\n  url: https://x/v{{version}}.tgz\n" +
			"dependencies:\n  \">=2\":\n    lib.org: \"=1.4\"\nbuild:\n  script: [make]\n",
		"two.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": libRecipe,
	}
}

// One greedy pass chose app 2.0 and then failed; a dependent's older version is
// tried before the lock is called unsatisfiable.
func TestLockBacktracksToAnOlderDependent(t *testing.T) {
	code, out, errs := lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if code != 0 || !strings.Contains(out, `"app.org" = { version = "1.0"`) ||
		!strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// When the search is cut the answer is a refusal that says so, never a pin.
func TestLockSaysWhenTheSearchWasCut(t *testing.T) {
	prev := lockSearchBudget
	lockSearchBudget = 1
	t.Cleanup(func() { lockSearchBudget = prev })
	code, _, errs := lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, "the search was cut after 1 steps") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// An unsatisfiable closure names BOTH edges: who asked for what.
func TestLockNamesBothEdgesOfAConflict(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"two.org": appRecipe("", `lib.org: "=1.4"`),
		"lib.org": libRecipe,
	}, "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, `"=1.3.1" by app.org 2.0`) ||
		!strings.Contains(errs, `"=1.4" by two.org 2.0`) {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// failListing makes lockList fail for the recipe whose versions mention marker,
// and answer as usual for every other.
func failListing(t *testing.T, marker string) {
	t.Helper()
	prev := lockList
	lockList = func(spec any) ([]versions.VersionTag, error) {
		if strings.Contains(fmt.Sprint(spec), marker) {
			return nil, errors.New("registry down")
		}
		return prev(spec)
	}
	t.Cleanup(func() { lockList = prev })
}

// A dependent whose older versions cannot be listed is a refusal naming the
// conflict, not a pin and not a panic.
func TestLockRefusesWhenTheOlderDependentsCannotBeListed(t *testing.T) {
	failListing(t, "2.0")
	code, _, errs := lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, "no version satisfies every demand") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// Every version of the dependent asks for the unsatisfiable: all are tried, and
// the conflict is still named.
func TestLockTriesEveryVersionOfTheDependentBeforeGivingUp(t *testing.T) {
	r := backtrackRecipes()
	r["app.org"] = "versions:\n  - 2.0\n  - 1.0\ndistributable:\n  url: https://x/v{{version}}.tgz\n" +
		"dependencies:\n  lib.org: \"=1.4\"\nbuild:\n  script: [make]\n"
	code, _, errs := lockOnce(t, r, "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, `"=1.4" by app.org`) {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// A project between the failure and the ones that caused it did not speak, so
// it is not tried again: the search jumps over it.
func TestLockBackjumpsOverAProjectThatDidNotSpeak(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("u.org: \"*\"\n  lib.org: \"=1.3.1\"", ""),
		"u.org":   appRecipe(`lib.org: "*"`, ""),
		"two.org": appRecipe(`lib.org: "=1.4"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, `"=1.3.1" by app.org 2.0`) {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// A project whose versions cannot be read, beside an unrelated conflict, is
// reported as itself.
func TestLockReportsAnUnreadableProjectBesideAConflict(t *testing.T) {
	failListing(t, "9.9")
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe("x.org: \">=1\"\n  lib.org: \"=1.3.1\"", ""),
		"x.org":   "versions:\n  - 9.9\ndistributable:\n  url: https://x/v{{version}}.tgz\nbuild:\n  script: [make]\n",
		"lib.org": libRecipe,
	}, "app.org", "lib.org@1.4")
	if code != 1 || !strings.Contains(errs, "x.org (registry down)") || !strings.Contains(errs, "the root constraint") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

// Build dependencies that depend on each other are ordered once, not looped.
func TestLockOrdersABuildDependencyCycle(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"a.org": appRecipe("", `b.org: "*"`),
		"b.org": appRecipe("", `a.org: "*"`),
	}, "a.org", "b.org")
	if code != 0 {
		t.Errorf("code=%d err=%q", code, errs)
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
	// The base toolchain is a build dependency of everything: perl ~5.44.
	if got := pinViolations(set, "", p, tgt, []lockedPin{pin("app.org", "2.0"), pin("lib.org", "1.3.1"), pin("perl.org", "5.40.0")}); len(got) != 2 ||
		!strings.Contains(got[0], `app.org 2.0: build dependency perl.org "~5.44"`) {
		t.Errorf("a toolchain demand was not judged: %v", got)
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
