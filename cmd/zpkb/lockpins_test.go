package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/versions"
)

// go-zpkg/packages seed-pass2.lock.hcl (zpkb v0.150.0): the lock pinned cmake
// 3.28.6, python 3.11.18 and zlib 1.3.1, `zpkb plan` said yes, and the build
// refused all three because their recipes pin sha256 only for other versions
// (build.PinnedDigest, fail-closed). The lock must apply the builder's own rule.

// pinnedLib is libRecipe's two versions plus a third, with a sha256 map that
// names only the versions given.
func pinnedLib(pinned ...string) string {
	s := "versions:\n  - 1.5\n  - 1.4\n  - 1.3.1\ndistributable:\n  url: https://x/v{{version}}.tgz\n  sha256:\n"
	for _, v := range pinned {
		s += "    \"" + v + "\": " + dig + "\n"
	}
	return s + "build:\n  script: [make]\n"
}

// Both sides of the guard, asserted on lockCandidates itself: all unpinned is a
// conflict and no candidate; one pinned is that candidate and no conflict. It
// stays FIRST in the file: a test that goes through the solver panics, rather
// than fails, when the guard is gone, and a panic hides the assertions after it.
func TestLockCandidatesConflictIsTheUnpinnedCase(t *testing.T) {
	spec := []any{"1.5", "1.4", "1.3.1"}
	pins := []pinEntry{{label: "distributable", sha: map[string]any{"4.5.0": dig, "4.5.1": dig}}}
	first, more, conflict, err := lockCandidates(spec, pins, lockList, "", []string{">=1<2"})
	if err != nil || first != nil || more != nil ||
		!strings.HasPrefix(conflict, "no pinned version satisfies every demand: >=1<2; sha256 pins only 4.5.0, 4.5.1 (the build refuses the newest: distributable: sha256 is pinned for 4.5.0, 4.5.1 but not for 1.5") {
		t.Errorf("first=%v more=%v conflict=%q err=%v", first, more != nil, conflict, err)
	}
	pins = []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	first, _, conflict, err = lockCandidates(spec, pins, lockList, "", []string{">=1<2"})
	if err != nil || conflict != "" || len(first) != 1 || first[0].version != "1.4" {
		t.Errorf("first=%v conflict=%q err=%v", first, conflict, err)
	}
}

// A version the recipe does not pin is not a candidate, newer or older.
func TestLockSkipsAVersionTheRecipeDoesNotPin(t *testing.T) {
	for name, tc := range map[string]struct {
		pinned []string
		want   string
	}{
		"newer unpinned":       {[]string{"1.4"}, "1.4"},
		"older unpinned":       {[]string{"1.3.1"}, "1.3.1"},
		"the newest is pinned": {[]string{"1.5"}, "1.5"},
		"a pin no listing has": {[]string{"1.4", "9.9"}, "1.4"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errs := lockOnce(t, map[string]string{
				"app.org": appRecipe(`lib.org: ">=1"`, ""),
				"lib.org": pinnedLib(tc.pinned...),
			}, "app.org")
			if code != 0 || !strings.Contains(out, `"lib.org" = { version = "`+tc.want+`"`) {
				t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
			}
		})
	}
}

// With nothing demanded the newest used to win without a look at the pins.
func TestLockSkipsAnUnpinnedNewestWhenNothingIsDemanded(t *testing.T) {
	code, out, errs := lockOnce(t, map[string]string{"lib.org": pinnedLib("1.3.1")}, "lib.org")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// A recipe with no sha256 pins nothing and refuses nothing (#622 is a separate
// case): the newest still wins.
func TestLockTakesTheNewestOfARecipeThatPinsNothing(t *testing.T) {
	code, out, _ := lockOnce(t, map[string]string{"lib.org": libRecipe}, "lib.org")
	if code != 0 || !strings.Contains(out, `"lib.org" = { version = "1.4"`) {
		t.Errorf("code=%d out=\n%s", code, out)
	}
}

// Only unpinned versions satisfy: the failure names the project, the demand and
// what the recipe does pin.
func TestLockNamesWhatIsPinnedWhenOnlyUnpinnedVersionsSatisfy(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{
		"app.org": appRecipe(`lib.org: "=1.3.1"`, ""),
		"lib.org": pinnedLib("1.4", "1.5"),
	}, "app.org")
	if code != 1 {
		t.Fatalf("code=%d; want 1", code)
	}
	for _, w := range []string{
		"lib.org (no pinned version satisfies every demand: =1.3.1; sha256 pins only 1.4, 1.5",
		`asked "=1.3.1" by app.org 2.0`,
	} {
		if !strings.Contains(errs, w) {
			t.Errorf("missing %q in %q", w, errs)
		}
	}
}

// Nothing demanded and nothing listed is pinned.
func TestLockSaysNoListedVersionIsPinned(t *testing.T) {
	code, _, errs := lockOnce(t, map[string]string{"lib.org": pinnedLib("9.9")}, "lib.org")
	if code != 1 || !strings.Contains(errs, "no listed version is one the build accepts; sha256 pins only 9.9") {
		t.Errorf("code=%d err=%q", code, errs)
	}
}

func TestNoPinnedVersionWithoutAMap(t *testing.T) {
	got := noPinnedVersion([]pinEntry{{label: "distributable", sha: "nothex"}}, nil, nil)
	if !strings.Contains(got, "sha256 pins only no version") {
		t.Errorf("got %q", got)
	}
}

// go-zpkg/zpkb#626 review, finding 3: the reason the build refuses the newest
// candidate is part of the conflict, not discarded in favour of "pins only X".
func TestNoPinnedVersionSurfacesTheRefusal(t *testing.T) {
	pins := []pinEntry{{label: "sources[0]", sha: map[string]any{"2": dig}, versions: 7}}
	spec := []any{"2", "1"}
	_, _, conflict, err := lockCandidates(spec, pins, lockList, "", []string{">=1"})
	if err != nil || !strings.Contains(conflict, "the build refuses the newest: sources[0]:") {
		t.Errorf("conflict=%q err=%v", conflict, err)
	}
	if got := noPinnedVersion(pins, nil, errors.New("boom")); !strings.Contains(got, "(the build refuses the newest: boom)") {
		t.Errorf("got %q", got)
	}
}

// Finding 1: the builder reads `versions` on a `sources:` entry only
// (extraSourcesOf); a distributable's `versions` filters nothing there, so it
// must not excuse a version from the pin check here.
func TestPinEntriesIgnoreVersionsOnADistributable(t *testing.T) {
	m := map[string]any{"sha256": map[string]any{"2": dig}, "versions": "<2"}
	for name, pins := range map[string][]pinEntry{
		"map":  pinEntries(m, nil),
		"list": pinEntries([]any{m}, nil),
	} {
		if len(pins) != 1 || pins[0].versions != nil {
			t.Fatalf("%s: pins = %+v; want one entry with no versions", name, pins)
		}
		if err := pinRefusal(pins, "3"); err == nil {
			t.Errorf("%s: 3 is not pinned and the build fetches the distributable for it; pinRefusal said nothing", name)
		}
	}
	src := pinEntries(nil, []any{m})
	if len(src) != 1 || src[0].versions != "<2" {
		t.Errorf("a sources entry keeps its versions: %+v", src)
	}
}

// Finding 4: a range root resolved to its newest version, which is unpinned,
// used to be a conflict although an older version in the range is pinned.
func TestLockCandidatesRangeRootFallsBackToAPinnedOlderVersion(t *testing.T) {
	pins := []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	spec := []any{"1.5", "1.4", "1.3.1"}
	first, _, conflict, err := lockCandidates(spec, pins, lockList, ">=1<2", nil)
	if err != nil || conflict != "" || len(first) != 1 || first[0].version != "1.4" {
		t.Errorf("first=%v conflict=%q err=%v", first, conflict, err)
	}
	// A dependent that disagrees with the root's newest is a conflict to name,
	// not to override by walking the root back.
	first, _, conflict, err = lockCandidates(spec, pins, lockList, ">=1<2", []string{"<1.5"})
	if err != nil || first != nil || !strings.Contains(conflict, "does not satisfy every demand") {
		t.Errorf("with a disagreeing demand: first=%v conflict=%q err=%v", first, conflict, err)
	}
	// Every pinned version the root allows is a candidate, newest first, so the
	// search can go further back.
	pins = []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig, "1.3.1": dig}}}
	first, _, conflict, err = lockCandidates(spec, pins, lockList, ">=1<2", nil)
	if err != nil || conflict != "" || len(first) != 2 || first[0].version != "1.4" || first[1].version != "1.3.1" {
		t.Errorf("several pinned: first=%v conflict=%q err=%v", first, conflict, err)
	}
	pins = []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	// Nothing in the range is pinned: still a conflict, naming the refusal.
	pins = []pinEntry{{label: "distributable", sha: map[string]any{"9.9": dig}}}
	first, _, conflict, err = lockCandidates(spec, pins, lockList, ">=1<2", nil)
	if err != nil || first != nil || !strings.Contains(conflict, "which the build refuses") {
		t.Errorf("first=%v conflict=%q err=%v", first, conflict, err)
	}
}

// An exact root, bare or with =, must never be replaced by a newer version: the
// root is read by versions.Resolve's grammar, where a bare 1.3.1 is exact (not
// artifact's ^1.3.1). With only 1.4 pinned that is a conflict, never 1.4.
func TestLockCandidatesExactRootIsNeverWalkedToANewerVersion(t *testing.T) {
	pins := []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	spec := []any{"1.4", "1.3.1"}
	for _, root := range []string{"1.3.1", "=1.3.1", "1.3", "~1.3"} {
		first, _, conflict, err := lockCandidates(spec, pins, lockList, root, nil)
		if err != nil || first != nil || !strings.Contains(conflict, "which the build refuses") {
			t.Errorf("root %q: first=%v conflict=%q err=%v", root, first, conflict, err)
		}
	}
}

// A listing that failed is not a listing: whatever it returned alongside the
// error must not become a candidate, and the refusal note is empty without one.
func TestOlderRootCandidateIgnoresAFailedListing(t *testing.T) {
	pins := []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	list := func(any) ([]versions.VersionTag, error) {
		return []versions.VersionTag{{Version: "1.4", Tag: "v1.4"}}, errors.New("upstream gone")
	}
	if c := olderRootCandidates(nil, pins, list, ">=1<2", nil); len(c) != 0 {
		t.Errorf("candidates %v from a failed listing", c)
	}
	okList := func(any) ([]versions.VersionTag, error) {
		return []versions.VersionTag{{Version: "1.4", Tag: "v1.4"}}, nil
	}
	if c := olderRootCandidates(nil, pins, okList, "not a range ((", nil); len(c) != 0 {
		t.Errorf("candidates %v from an unreadable root", c)
	}
	if got := refusalNote(nil); got != "" {
		t.Errorf("refusalNote(nil) = %q", got)
	}
	if got := noPinnedVersion(pins, nil, nil); strings.Contains(got, "build refuses") {
		t.Errorf("no refusal, yet %q", got)
	}
}

// A pin can be what sends the search back to an older dependent.
func TestLockBacktracksBecauseAVersionIsUnpinned(t *testing.T) {
	r := backtrackRecipes()
	r["two.org"] = appRecipe(`lib.org: ">=1.3"`, "")
	r["lib.org"] = pinnedLib("1.3.1")
	code, out, errs := lockOnce(t, r, "app.org", "two.org")
	if code != 0 || !strings.Contains(out, `"app.org" = { version = "1.0"`) ||
		!strings.Contains(out, `"lib.org" = { version = "1.3.1"`) {
		t.Errorf("code=%d err=%q out=\n%s", code, errs, out)
	}
}

// The operator named a version: the pin still has the last word.
func TestLockCandidatesRefusesARootPinTheRecipeDoesNotPin(t *testing.T) {
	pins := []pinEntry{{label: "distributable", sha: map[string]any{"1.4": dig}}}
	first, _, conflict, err := lockCandidates([]any{"1.3.1", "1.4"}, pins, lockList, "=1.3.1", nil)
	if err != nil || first != nil || !strings.Contains(conflict, `picks 1.3.1, which the build refuses: distributable: sha256 is pinned for 1.4 but not for 1.3.1`) {
		t.Errorf("first=%v conflict=%q err=%v", first, conflict, err)
	}
	first, _, conflict, err = lockCandidates([]any{"1.3.1", "1.4"}, pins, lockList, "=1.4", nil)
	if err != nil || conflict != "" || len(first) != 1 || first[0].version != "1.4" {
		t.Errorf("first=%v conflict=%q err=%v", first, conflict, err)
	}
}

// The rule is the builder's: an entry whose `versions` does not hold is not
// judged, an unreadable one is an error, never "pinned".
func TestPinRefusalIsTheBuildersRule(t *testing.T) {
	hold := pinEntry{label: "sources[0]", sha: map[string]any{"2": dig}, versions: "<2"}
	if err := pinRefusal([]pinEntry{hold}, "3"); err != nil {
		t.Errorf("an entry that does not apply to 3 refused it: %v", err)
	}
	if err := pinRefusal([]pinEntry{hold}, "1.5"); err == nil || !strings.Contains(err.Error(), "sources[0]: sha256 is pinned for 2 but not for 1.5") {
		t.Errorf("err = %v", err)
	}
	bad := pinEntry{label: "sources[1]", sha: map[string]any{"2": dig}, versions: 7}
	if err := pinRefusal([]pinEntry{bad}, "2"); err == nil || !strings.Contains(err.Error(), "sources[1]") {
		t.Errorf("an unreadable constraint must be an error, got %v", err)
	}
	if err := pinRefusal(nil, "2"); err != nil {
		t.Errorf("no pins refused: %v", err)
	}
}

func TestPinEntriesReadsListsAndSources(t *testing.T) {
	m := map[string]any{"sha256": dig}
	got := pinEntries([]any{m, map[string]any{"url": "u"}}, []any{m})
	if len(got) != 2 || got[0].label != "distributable[0]" || got[1].label != "sources[0]" {
		t.Errorf("got %+v", got)
	}
}

// plan --lock: a pinned-in-lock version the recipe does not pin is a failure
// line, like the constraint ones.
func TestPlanLockFlagsAVersionTheRecipeDoesNotPin(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "*"`, ""),
		"lib.org": pinnedLib("1.4"),
	}, planPin("app.org", "2.0"), planPin("lib.org", "1.3.1"))
	want(t, got, 1, "PLAN FAIL lib.org 1.3.1: the build would refuse this version: distributable: sha256 is pinned for 1.4 but not for 1.3.1")
}

func TestPlanLockAcceptsAPinnedVersion(t *testing.T) {
	got := planOf(t, map[string]string{
		"app.org": appRecipe(`lib.org: "*"`, ""),
		"lib.org": pinnedLib("1.4"),
	}, planPin("app.org", "2.0"), planPin("lib.org", "1.4"))
	want(t, got, 0)
}

// `zpkb lock` for a runnable lock swaps in a published version afterwards:
// pinViolations is what still sees it.
func TestPinViolationsFlagsAnUnpinnedVersion(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": pinnedLib("1.4")})
	set, err := logical.LoadDir("")
	if err != nil {
		t.Fatal(err)
	}
	got := pinViolations(set, "", p, planTgt, []lockedPin{planPin("lib.org", "1.3.1"), planPin("lib.org", "1.4")})
	if len(got) != 1 || !strings.Contains(got[0], "lib.org 1.3.1: the build would refuse this version") {
		t.Errorf("got %v", got)
	}
}

// Backtracking asks for a project's versions again and again; the listing is
// read once per solver.
func TestLockListsAProjectsVersionsOnce(t *testing.T) {
	calls := 0
	prev := lockList
	lockList = func(spec any) ([]versions.VersionTag, error) {
		calls++
		return prev(spec)
	}
	t.Cleanup(func() { lockList = prev })
	s := observe(t)
	code, _, errs := lockOnce(t, backtrackRecipes(), "app.org", "two.org")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	if n := (*s).lists; n != calls || calls > 3 {
		t.Errorf("listings made = %d (solver counts %d), want at most one per project (3)", calls, n)
	}
	f := (*s).listFor("lib.org")
	before := calls
	for i := 0; i < 2; i++ {
		if _, err := f((*s).recipes["lib.org"].Versions); err != nil {
			t.Fatal(err)
		}
	}
	if calls != before {
		t.Errorf("a second request for the same spec listed again (%d -> %d)", before, calls)
	}
}

// A listing that failed is remembered as the failure it was.
func TestLockMemoisesAFailedListingToo(t *testing.T) {
	calls := 0
	prev := lockList
	lockList = func(any) ([]versions.VersionTag, error) { calls++; return nil, errors.New("registry down") }
	t.Cleanup(func() { lockList = prev })
	s := observe(t)
	lockOnce(t, map[string]string{"lib.org": pinnedLib("1.4")}, "lib.org")
	f := (*s).listFor("lib.org")
	for i := 0; i < 2; i++ {
		if _, err := f(nil); err == nil || !strings.Contains(err.Error(), "registry down") {
			t.Errorf("err = %v", err)
		}
	}
	if calls != 1 {
		t.Errorf("a failed listing was asked %d times, want 1", calls)
	}
}
