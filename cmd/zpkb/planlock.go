package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/target"
	"github.com/go-zpkg/zpkb/versions"
)

// planLock is the factory's own planning step (build.Runner.Plan, the code that
// prints "PLAN FAIL … resolve deps") run over a whole lock, with no network and
// no build, and it keeps going past a failure so every one is listed.
//
// What differs from a pass is ONE function, the dependency resolver. A pass asks
// the seed registries ("does not carry it"); this asks the lock, because a lock
// is what a pass is told to build: every dependency a recipe names, runtime or
// build, and every member of the base toolchain, must be a project the lock pins
// at a version the constraint accepts. Everything else (the version and upstream
// tag a pin derives to, the closure's identity) is the planner's own code.
//
// A dependency the lock does not pin is a failure, not a skip: a pass has only
// the lock and its seed, and "the seed may carry it" cannot be known offline.
// Said in the line, so a reader can tell it from a constraint that is violated.
//
// A line is "PLAN FAIL <project> <version>: <reason>", the words a pass prints.
func planLock(set *logical.Set, overlayDir, pantryDir string, tgt target.Target, d lockDoc) []string {
	at := make(map[string]string, len(d.Pins))
	tags := make(map[string]build.LockedTag, len(d.Pins))
	for _, p := range d.Pins {
		at[p.Project] = p.Version
		tags[p.Project] = build.LockedTag{Version: p.Version, Tag: p.Tag}
	}
	var misses []string
	resolve := func(project, constraint string) (string, error) {
		dv, pinned := at[project]
		switch {
		case !pinned:
			misses = append(misses, fmt.Sprintf("%s %q: the lock does not pin it (a pass has the lock and its seed; whether the seed carries it cannot be known offline)", project, constraint))
			return "0", nil
		case artifact.ParseVer(dv).Raw == "":
			misses = append(misses, fmt.Sprintf("%s %q: the lock pins %q, which is not a version", project, constraint, dv))
		case constraint != "" && constraint != "*" && !artifact.ParseVer(dv).Satisfies(constraint):
			misses = append(misses, fmt.Sprintf("no version of %s satisfies %q: the lock pins %s", project, constraint, dv))
		}
		return dv, nil
	}
	runner := &build.Runner{
		ResolveVersion: versions.Resolve,
		ResolveDep:     resolve,
		Offline:        true,
		RequireLockTag: true,
		LockTags:       tags,
	}

	pins := append([]lockedPin(nil), d.Pins...)
	sort.Slice(pins, func(i, j int) bool { return pins[i].Project < pins[j].Project })
	var out []string
	for _, p := range pins {
		fail := func(why string) {
			out = append(out, fmt.Sprintf("PLAN FAIL %s %s: %s", p.Project, p.Version, why))
		}
		r, _, err := recipeLoader(set, overlayDir, pantryDir, p.Project)
		if err != nil || r == nil {
			fail(fmt.Sprintf("no recipe: %v", err))
			continue
		}
		// The builder's own sha256 rule (build.PinnedDigest): a recipe that pins
		// versions refuses one it does not name, so a lock that pins it is a lock
		// whose build is refused after the plan said yes.
		if rerr := recipePinRefusal(r, p.Version); rerr != nil {
			fail("the build would refuse this version: " + rerr.Error())
		}
		misses = nil
		_, perr := runner.Plan(r, p.Project, "="+p.Version, tgt)
		// The base toolchain is injected into every build's environment and is
		// not part of Plan's closure; the same question is put to it here, from
		// the (project, constraint) pairs and never from a rendered spec, which
		// writes a bare number as `project@1`.
		tool := build.EvalToolConstraintsAt(p.Project, r.Dependencies, build.BuildDeps(r), tgt, p.Version)
		for _, proj := range slices.Sorted(maps.Keys(tool)) {
			_, _ = resolve(proj, tool[proj])
		}
		seen := map[string]bool{}
		for _, m := range misses {
			if !seen[m] {
				seen[m] = true
				fail("resolve deps: " + m)
			}
		}
		// Plan's own error is printed beside the misses, never instead of them:
		// a pin without a tag and a dependency out of range are two failures,
		// and fixing the one must not be what reveals the other. The resolver
		// above never returns an error, so nothing Plan says is a repeat of a
		// miss.
		if perr != nil {
			fail(perr.Error())
		}
	}
	return out
}

// runPlan is `zpkb plan --lock F`: the planning step of a pass over a lock,
// offline, listing every failure. Exit 1 when there is one.
func runPlan(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lockFile := fs.String("lock", "", "the lock to plan (required)")
	pantryDir := fs.String("recipe-dir", envOr("RECIPE_DIR", "recipes"), "recipe checkout dir, at the commit the lock names")
	overlayDir := fs.String("overlay", envOr("RECIPE_OVERLAY_DIR", ""), "an overlay checkout, at the commit the lock names")
	overridesDir := fs.String("overrides", envOr("OVERRIDES", ""), "directory of *.hcl logical recipe overrides")
	platform := fs.String("platform", "", "target os/arch (default: the lock's own)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *lockFile == "" {
		fmt.Fprintln(stderr, "plan: --lock is required: there is nothing to plan without it")
		return 2
	}
	d, err := readLock(*lockFile)
	if err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return 2
	}
	plat := *platform
	if plat == "" {
		plat = d.Platform
	}
	osn, arch, ok := strings.Cut(plat, "/")
	if !ok {
		fmt.Fprintf(stderr, "plan: platform %q is not os/arch (the lock names none; pass --platform)\n", plat)
		return 2
	}
	// The recipes the plan reads must be the ones the lock was made from; a
	// moved checkout answers about other recipes and would say "clean".
	for _, r := range []struct{ name, want, got string }{
		{"pantry", d.Pantry, gitRevOf(*pantryDir)},
		{"overlay", d.Overlay, gitRevOf(*overlayDir)},
	} {
		if r.want != r.got {
			fmt.Fprintf(stderr, "plan: the %s checkout is at %s, the lock was made from %s: check out that commit and plan again\n", r.name, r.got, r.want)
			return 2
		}
	}
	if err := checkOverridesDir(*overridesDir); err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return 2
	}
	set, err := logical.LoadDir(*overridesDir)
	if err != nil {
		fmt.Fprintln(stderr, "plan:", err)
		return 2
	}
	fails := planLock(set, *overlayDir, *pantryDir, target.Target{Platform: osn, Arch: arch}, d)
	for _, f := range fails {
		fmt.Fprintln(stdout, f)
	}
	if len(fails) > 0 {
		fmt.Fprintf(stderr, "plan: %d failure(s) over %d pin(s) for %s\n", len(fails), len(d.Pins), plat)
		return 1
	}
	fmt.Fprintf(stdout, "plan: %d pin(s) for %s plan cleanly\n", len(d.Pins), plat)
	return 0
}
