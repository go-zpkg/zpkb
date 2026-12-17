package main

import (
	"reflect"
	"strings"
	"testing"
)

// observe returns a pointer to the solver of the next lockOnce.
func observe(t *testing.T) **lockSolver {
	t.Helper()
	var got *lockSolver
	prev := lockObserve
	lockObserve = func(s *lockSolver) { got = s }
	t.Cleanup(func() { lockObserve = prev })
	return &got
}

// What a dependent asks is each constraint once: a bare `*` asks nothing, a
// project asking for itself asks nothing of anyone else, and the same
// constraint from the runtime and the build block is one demand.
func TestLockEdgesAreTheDistinctConstraintsAProjectAsks(t *testing.T) {
	s := observe(t)
	lockOnce(t, map[string]string{
		"app.org": appRecipe("lib.org: \"=1.3.1\"\n  x.org: \"*\"\n  app.org: \"=2.0\"", `lib.org: "=1.3.1"`),
		"x.org":   libRecipe,
		"lib.org": libRecipe,
	}, "app.org")
	got := (*s).edges("app.org", "2.0")
	if want := []string{"=1.3.1"}; !reflect.DeepEqual(got["lib.org"], want) {
		t.Errorf("lib.org = %v, want %v", got["lib.org"], want)
	}
	for _, none := range []string{"x.org", "app.org"} {
		if c, ok := got[none]; ok {
			t.Errorf("%s was asked for %v, want nothing", none, c)
		}
	}
}

// A recipe's edges are computed once per (project, version), however often the
// search asks.
func TestLockEdgesAreReadOnce(t *testing.T) {
	s := observe(t)
	lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	before := (*s).edgeReads
	for i := 0; i < 3; i++ {
		(*s).edges("two.org", "2.0")
	}
	if n := (*s).edgeReads - before; n != 0 {
		t.Errorf("edges of an already read project were computed %d more time(s)", n)
	}
	(*s).edges("app.org", "9.9")
	if n := (*s).edgeReads - before; n != 1 {
		t.Errorf("a version not read before was computed %d time(s), want 1", n)
	}
	(*s).edges("app.org", "9.9")
	if n := (*s).edgeReads - before; n != 1 {
		t.Errorf("the same version again was computed %d time(s) in all, want 1", n)
	}
}

// When no version of a dependent clears the others, the search ends at once:
// the budget is not spent on the candidates the cut already refused.
func TestLockStopsAtTheCut(t *testing.T) {
	s := observe(t)
	prev := lockSearchBudget
	lockSearchBudget = 3
	t.Cleanup(func() { lockSearchBudget = prev })
	lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if !(*s).cut || (*s).steps != lockSearchBudget+1 {
		t.Errorf("cut=%v steps=%d, want a cut at exactly %d", (*s).cut, (*s).steps, lockSearchBudget+1)
	}
}

// A project that did not speak in a failure is jumped over, not retried.
func TestLockDoesNotRetryAProjectThatDidNotSpeak(t *testing.T) {
	s := observe(t)
	lockOnce(t, map[string]string{
		"app.org": appRecipe("u.org: \"*\"\n  lib.org: \"=1.3.1\"", ""),
		"u.org":   "versions:\n  - 3.0\n  - 2.0\n  - 1.0\ndistributable:\n  url: https://x/v{{version}}.tgz\ndependencies:\n  lib.org: \"*\"\nbuild:\n  script: [make]\n",
		"two.org": appRecipe(`lib.org: "=1.4"`, ""),
		"lib.org": libRecipe,
	}, "app.org", "two.org")
	const maxSteps = 4 // one try per project: app, u, two, lib
	if got := (*s).steps; got > maxSteps {
		t.Errorf("steps = %d, want at most %d: u.org's versions were retried", got, maxSteps)
	}
}

// A project whose versions cannot be read does not end the search for the
// others: a dependent that needs an older version is still found.
func TestLockKeepsSearchingBesideAnUnreadableProject(t *testing.T) {
	failListing(t, "9.9")
	r := backtrackRecipes()
	r["app.org"] = "versions:\n  - 2.0\n  - 1.0\ndistributable:\n  url: https://x/v{{version}}.tgz\n" +
		"dependencies:\n  x.org: \">=1\"\n  \">=2\":\n    lib.org: \"=1.4\"\nbuild:\n  script: [make]\n"
	r["x.org"] = "versions:\n  - 9.9\ndistributable:\n  url: https://x/v{{version}}.tgz\nbuild:\n  script: [make]\n"
	code, _, errs := lockOnce(t, r, "app.org", "two.org")
	if code != 1 || !strings.Contains(errs, "x.org (registry down)") || strings.Contains(errs, "no version satisfies") {
		t.Errorf("code=%d err=%q: the unreadable project must be the only thing reported", code, errs)
	}
}

// A listing that fails when older versions are asked for is said, beside the
// conflict it leaves.
func TestLockSaysWhenOlderVersionsCouldNotBeListed(t *testing.T) {
	failListing(t, "2.0")
	_, _, errs := lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if !strings.Contains(errs, "older versions of app.org could not be listed: registry down") {
		t.Errorf("err = %q", errs)
	}
}

// Demands no version satisfies are a conflict naming them, not an empty list.
func TestLockCandidatesNamesDemandsNoVersionSatisfies(t *testing.T) {
	first, more, conflict, err := lockCandidates([]any{"1.3.1", "1.4"}, nil, lockList, "", []string{"=9"})
	if err != nil || first != nil || more != nil || !strings.Contains(conflict, "no version satisfies every demand: =9 (2 candidate(s))") {
		t.Errorf("first=%v more=%v conflict=%q err=%v", first, more != nil, conflict, err)
	}
}
