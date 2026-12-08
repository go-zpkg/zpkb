package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
	"github.com/go-zpkg/zpkb/versions"
)

func writeTestLock(t *testing.T, pins ...artifact.LockPin) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x.lock.hcl")
	d := artifact.Lock{Version: artifact.LockfileVersion, Platform: "linux/x86-64", Pins: pins}
	if err := os.WriteFile(p, []byte(artifact.RenderLock(d)), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRegistryOnlyRefusesAPinWithoutATag is the end to end refusal: exit 2, the
// stable code and the project on stderr, nothing built, and the network seams
// never reached.
func TestRegistryOnlyRefusesAPinWithoutATag(t *testing.T) {
	h := newFactoryHarness(t)
	for _, p := range []string{"a.org", "b.org"} {
		writeClosureRecipe(t, h.pantry, p, "versions:\n  github: a/lib/tags\nbuild: make\n")
	}
	factoryList = func(any) ([]versions.VersionTag, error) { t.Error("the upstream was listed"); return nil, nil }
	lock := writeTestLock(t,
		artifact.LockPin{Project: "a.org", Version: "1.0", Spec: "sha256:a", Tag: "v1.0"},
		artifact.LockPin{Project: "b.org", Version: "1.0", Spec: "sha256:b"})
	code := h.run(t, "--offline", "--lock", lock, "--no-closure")
	if code != 2 {
		t.Fatalf("code = %d, want 2; stderr = %s", code, h.errb.String())
	}
	for _, want := range []string{"PASS2-PIN-WITHOUT-TAG", "b.org", "docs/refusal-codes.md"} {
		if !strings.Contains(h.errb.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, h.errb.String())
		}
	}
	if strings.Contains(h.errb.String(), "a.org is pinned") {
		t.Errorf("the tagged pin was refused: %s", h.errb.String())
	}
	if len(h.built) != 0 {
		t.Fatalf("built %v before refusing", h.built)
	}
}

// A registry-only run refuses, before any network call, a project it would have
// to resolve without an exact pin: a closure dependency, and a requested one.
func TestRegistryOnlyRefusesAnUnpinnedProject(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		project string
	}{
		"closure dependency": {[]string{"--recipes", "app.org@=1.0"}, "lib.org"},
		"requested project":  {[]string{"--recipes", "app.org@=1.0,lib.org"}, "lib.org"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFactoryHarness(t)
			writeClosureRecipe(t, h.pantry, "app.org", "dependencies:\n  lib.org: '*'\nversions:\n  github: a/app/tags\nbuild: make\n")
			writeClosureRecipe(t, h.pantry, "lib.org", "versions:\n  github: a/lib/tags\nbuild: make\n")
			factoryList = func(any) ([]versions.VersionTag, error) { t.Error("the upstream was listed"); return nil, nil }
			factoryResolve = func(any, string) (string, string, error) { t.Error("a version was resolved"); return "", "", nil }
			lock := writeTestLock(t, artifact.LockPin{Project: "app.org", Version: "1.0", Spec: "sha256:a", Tag: "v1.0"})
			code := h.run(t, append(tc.args, "--offline", "--lock", lock)...)
			if code != 2 {
				t.Fatalf("code = %d, want 2; stderr = %s", code, h.errb.String())
			}
			for _, want := range []string{"OFFLINE-UNPINNED", tc.project, "docs/refusal-codes.md"} {
				if !strings.Contains(h.errb.String(), want) {
					t.Errorf("stderr lacks %q: %s", want, h.errb.String())
				}
			}
			if len(h.built) != 0 {
				t.Fatalf("built %v before refusing", h.built)
			}
		})
	}
}

func TestCheckOfflineList(t *testing.T) {
	tags := map[string]build.LockedTag{"a.org": {Version: "1.0", Tag: "v1.0"}}
	if err := checkOfflineList([]string{"a.org"}, map[string]string{"a.org": "=1.0"}, tags); err != nil {
		t.Errorf("a pinned, tagged project was refused: %v", err)
	}
	for name, pins := range map[string]map[string]string{
		"absent": {"a.org": "=1.0"},
		"range":  {"a.org": "=1.0", "b.org": "^1"},
	} {
		err := checkOfflineList([]string{"a.org", "b.org"}, pins, tags)
		if err == nil || !strings.HasPrefix(err.Error(), "OFFLINE-UNPINNED: b.org ") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := checkOfflineList([]string{"a.org"}, map[string]string{"a.org": "=1.1"}, tags); err == nil || !strings.HasPrefix(err.Error(), "PASS2-PIN-WITHOUT-TAG") {
		t.Errorf("a pin for another version: %v", err)
	}
}

// With every pin tagged the run starts, and the runner it builds with carries
// the lock's tags and the registry-only switch down to Plan.
func TestRegistryOnlyPassesTheLockTagsToThePlan(t *testing.T) {
	h := newFactoryHarness(t)
	writeClosureRecipe(t, h.pantry, "a.org", "versions:\n  github: a/lib/tags\nbuild: make\n")
	var seen *build.Runner
	plan := factoryPlan
	factoryPlan = func(r *build.Runner, rec *pantry.Recipe, project, constraint string, tgt target.Target) (build.Plan, error) {
		seen = r
		return plan(r, rec, project, constraint, tgt)
	}
	lock := writeTestLock(t, artifact.LockPin{Project: "a.org", Version: "1.0", Spec: "sha256:a", Tag: "v1.0"})
	if code := h.run(t, "--offline", "--lock", lock, "--no-closure"); code != 0 {
		t.Fatalf("code = %d; stderr = %s", code, h.errb.String())
	}
	if seen == nil || !seen.RequireLockTag || seen.LockTags["a.org"] != (build.LockedTag{Version: "1.0", Tag: "v1.0"}) {
		t.Fatalf("the runner did not receive the lock's tags: %+v", seen)
	}
}

// A wrong tag refuses the run BEFORE anything builds: exit 2, the code and the
// project on stderr, and not one build, whatever order the pins come in.
func TestRunRefusesAWrongLockTagBeforeBuilding(t *testing.T) {
	h := newFactoryHarness(t)
	for _, p := range []string{"a.org", "b.org"} {
		writeClosureRecipe(t, h.pantry, p, "versions:\n  github: a/lib/tags\n  strip: /^tool-/\nbuild: make\n")
	}
	lock := writeTestLock(t,
		artifact.LockPin{Project: "a.org", Version: "1.0", Spec: "sha256:a", Tag: "tool-1.0"},
		artifact.LockPin{Project: "b.org", Version: "1.0", Spec: "sha256:b", Tag: "tool-9.9"})
	for name, extra := range map[string][]string{
		"online":  {"--lock", lock, "--no-closure"},
		"offline": {"--offline", "--lock", lock, "--no-closure"},
	} {
		t.Run(name, func(t *testing.T) {
			h.errb.Reset()
			if code := h.run(t, extra...); code != 2 {
				t.Fatalf("code = %d, want 2; stderr = %s", code, h.errb.String())
			}
			for _, want := range []string{"LOCK-TAG-MISMATCH", "b.org", "tool-9.9"} {
				if !strings.Contains(h.errb.String(), want) {
					t.Errorf("stderr lacks %q: %s", want, h.errb.String())
				}
			}
			if len(h.built) != 0 {
				t.Fatalf("built %v before refusing", h.built)
			}
		})
	}
}

// A lock refusal that still surfaces from the plan (the pre-flight could not
// judge it) exits 1 instead of being recorded in failures.txt and read as green.
func TestRunFailsWhenThePlanRefusesALockPin(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"tag mismatch", build.TagMismatch("a.org", "1.0", "x"), 1},
		{"pin without tag", build.PinWithoutTag("a.org", "1.0"), 1},
		{"another plan failure", errors.New("resolve version: boom"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFactoryHarness(t)
			writeClosureRecipe(t, h.pantry, "a.org", "versions:\n  github: a/lib/tags\nbuild: make\n")
			prev := factoryPlan
			t.Cleanup(func() { factoryPlan = prev })
			factoryPlan = func(*build.Runner, *pantry.Recipe, string, string, target.Target) (build.Plan, error) {
				return build.Plan{}, tc.err
			}
			code := h.run(t, "--recipes", "a.org@=1.0", "--no-closure")
			if code != tc.want {
				t.Fatalf("code = %d, want %d; stderr = %s", code, tc.want, h.errb.String())
			}
			if tc.want == 1 && !strings.Contains(h.errb.String(), "lock pin was refused") {
				t.Errorf("stderr: %s", h.errb.String())
			}
			if len(h.built) != 0 {
				t.Fatalf("built %v", h.built)
			}
		})
	}
}

func TestIsLockRefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":             {nil, false},
		"mismatch":        {build.TagMismatch("a.org", "1.0", "x"), true},
		"wrapped":         {fmt.Errorf("plan: %w", build.PinWithoutTag("a.org", "1.0")), true},
		"another failure": {errors.New("resolve version: boom"), false},
	} {
		if got := isLockRefusal(tc.err); got != tc.want {
			t.Errorf("%s: isLockRefusal = %v, want %v", name, got, tc.want)
		}
	}
}

func TestCheckLockTagsMatch(t *testing.T) {
	rec := &pantry.Recipe{Versions: map[string]any{"github": "a/b", "strip": "/^tool-/"}}
	load := func(string) (*pantry.Recipe, error) { return rec, nil }
	tags := map[string]build.LockedTag{"a.org": {Version: "1.0", Tag: "tool-1.0"}}
	if err := checkLockTagsMatch([]string{"a.org"}, map[string]string{"a.org": "=1.0"}, tags, load); err != nil {
		t.Errorf("a matching tag was refused: %v", err)
	}
	tags["a.org"] = build.LockedTag{Version: "1.0", Tag: "tool-2.0"}
	err := checkLockTagsMatch([]string{"a.org"}, map[string]string{"a.org": "=1.0"}, tags, load)
	if err == nil || !strings.HasPrefix(err.Error(), "LOCK-TAG-MISMATCH: ") {
		t.Errorf("a wrong tag: %v", err)
	}
	// Not judged here: a range, a project outside the run's pins, an unloadable recipe.
	bad := func(string) (*pantry.Recipe, error) { return nil, errors.New("no recipe") }
	for name, c := range map[string]struct {
		pins map[string]string
		load func(string) (*pantry.Recipe, error)
	}{
		"range":     {map[string]string{"a.org": "^1"}, load},
		"no pin":    {map[string]string{}, load},
		"no recipe": {map[string]string{"a.org": "=1.0"}, bad},
	} {
		if err := checkLockTagsMatch([]string{"a.org"}, c.pins, tags, c.load); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A legacy lock pin with no tag, and a lock pin for another version than the
	// planned one, are skipped, not judged: the recipe below would refuse them
	// as a mismatch, and loading it would prove the guard was bypassed.
	mustNotLoad := func(string) (*pantry.Recipe, error) {
		t.Error("the recipe was loaded for a pin that is not judged here")
		return nil, errors.New("must not load")
	}
	for name, lt := range map[string]build.LockedTag{
		"legacy pin without a tag": {Version: "1.0"},
		"another version":          {Version: "2.0", Tag: "tool-9.9"},
	} {
		skipped := map[string]build.LockedTag{"a.org": lt}
		if err := checkLockTagsMatch([]string{"a.org"}, map[string]string{"a.org": "=1.0"}, skipped, mustNotLoad); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	invalid := &pantry.Recipe{Versions: map[string]any{"strip": "/(/"}}
	err = checkLockTagsMatch([]string{"a.org"}, map[string]string{"a.org": "=1.0"}, tags, func(string) (*pantry.Recipe, error) { return invalid, nil })
	if err == nil || !strings.HasPrefix(err.Error(), "LOCK-TAG-MISMATCH: ") || !strings.Contains(err.Error(), "reading the recipe's strip rules") {
		t.Errorf("an invalid strip rule: %v", err)
	}
}

// A lock the pins were read from but whose tags then cannot be read must stop
// the run (exit 1): going on with no tags would turn every pin into a refusal
// later, or worse, into a network listing.
func TestFactoryStopsWhenTheLockTagsCannotBeRead(t *testing.T) {
	h := newFactoryHarness(t)
	writeClosureRecipe(t, h.pantry, "a.org", "versions:\n  github: a/lib/tags\nbuild: make\n")
	lock := writeTestLock(t, artifact.LockPin{Project: "a.org", Version: "1.0", Spec: "sha256:a", Tag: "v1.0"})
	prev := osReadFile
	t.Cleanup(func() { osReadFile = prev })
	reads := 0
	osReadFile = func(p string) ([]byte, error) {
		if p == lock {
			reads++
			if reads > 1 {
				return nil, errors.New("lock vanished")
			}
		}
		return prev(p)
	}
	code := h.run(t, "--lock", lock, "--no-closure")
	if code != 1 || !strings.Contains(h.errb.String(), "lock vanished") {
		t.Fatalf("code = %d (want 1); stderr = %s", code, h.errb.String())
	}
}

// The lock records the tag the version resolved from, so a later registry-only
// run can fetch it without listing the upstream.
func TestLockRecordsTheUpstreamTag(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	var out, errb bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "--platform", "linux/x86-64", "lib.org"}, &out, &errb); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), `tag = "1.2.4"`) {
		t.Errorf("the lock does not record the tag:\n%s", out.String())
	}
	d, err := artifact.ParseLock(out.Bytes(), "x")
	if err != nil || len(d.Pins) != 1 || d.Pins[0].Tag != "1.2.4" {
		t.Errorf("round trip: %+v, %v", d.Pins, err)
	}
}

// A tag ReadLock would refuse is left out of the lock, so the lock stays
// readable; the pin then only costs a listing at fetch time.
func TestLockOmitsATagItsOwnReaderWouldRefuse(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	prev := lockResolve
	lockResolve = func(any, string) (string, string, error) {
		return "1.2.4", "../" + strings.Repeat("t", 200), nil
	}
	t.Cleanup(func() { lockResolve = prev })
	var out, errb bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "--platform", "linux/x86-64", "lib.org"}, &out, &errb); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if strings.Contains(out.String(), "tag =") {
		t.Errorf("an invalid tag was recorded:\n%s", out.String())
	}
	if _, err := artifact.ParseLock(out.Bytes(), "x"); err != nil {
		t.Errorf("the lock is not readable: %v", err)
	}
}

func TestCheckPinsHaveTags(t *testing.T) {
	tags := map[string]build.LockedTag{"a.org": {Version: "1.0", Tag: "v1.0"}, "c.org": {Version: "1.0"}}
	if err := checkPinsHaveTags(map[string]string{"a.org": "=1.0", "z.org": "^2"}, tags); err != nil {
		t.Errorf("a tagged pin and a range were refused: %v", err)
	}
	for name, pins := range map[string]map[string]string{
		"absent":        {"b.org": "=1.0"},
		"empty tag":     {"c.org": "=1.0"},
		"other version": {"a.org": "=1.1"},
	} {
		err := checkPinsHaveTags(pins, tags)
		if err == nil || !strings.HasPrefix(err.Error(), "PASS2-PIN-WITHOUT-TAG: ") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := checkPinsHaveTags(map[string]string{"b.org": "=1", "a.org": "=9"}, tags); err == nil || !strings.Contains(err.Error(), "a.org") {
		t.Errorf("the first project in sorted order must be named: %v", err)
	}
	if m, err := lockTagsOf(" "); m != nil || err != nil {
		t.Errorf("no lock = %v, %v", m, err)
	}
	if _, err := lockTagsOf(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("an unreadable lock was accepted")
	}
}
