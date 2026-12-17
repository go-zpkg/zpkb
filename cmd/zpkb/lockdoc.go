package main

import (
	"fmt"
	"io"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/go-versions/semver"
	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
	"github.com/go-zpkg/zpkb/versions"
)

// lockedPin and lockDoc are artifact's types under the names this file has
// always used.
//
// The FORMAT moved to artifact so that pkgx could read a lock at all: the
// reader lived in this `package main`, which is importable by nothing, and
// a lock only means something once something ELSE acts on it. The
// RESOLUTION stays here, because deciding what a set means today needs a
// pantry, an overrides set and a version resolver, none of which belong in
// an artifact client.
//
// Aliases rather than a rename, so this diff is the move and nothing else.
type lockedPin = artifact.LockPin

// lockDoc is artifact.Lock under the name this file has always used.
type lockDoc = artifact.Lock

// lockResolve is versions.Resolve, a variable so a test can hand resolveLock a
// tag no recipe reachable offline produces (one longer than a lock may hold).
var lockResolve = versions.Resolve

// lockList is versions.List, a seam for the same reason: the candidates a
// constrained pick filters.
var lockList = versions.List

// lockCandidates lists the versions a project may be pinned to, newest first.
//
// first is what is known without looking further: with nothing demanded, the
// newest (versions.Resolve); with demands, every candidate that satisfies EVERY
// one — the filter `zpkb factory` already applies (satisfyingAll), so a lock and
// a build cannot disagree about the same demands. more, when not nil, reads the
// older ones, and only a search that has run out of first calls it. conflict is
// the reason nothing qualifies, naming the constraints: a lock that pinned the
// newest regardless wrote an inconsistent closure (go-zpkg/packages#601: zlib.net
// 1.4 beside a dependent that asks for =1.3.1). err is a failure to read the
// versions at all.
//
// pins are the recipe's sha256 entries. A version the build would refuse
// (build.PinnedDigest, the builder's own rule) is NOT a candidate, however well
// it satisfies the demands: a lock must not pin what the build refuses. A recipe
// with no pins filters nothing. list reads the versions (lockList, or the
// solver's memo of it).
func lockCandidates(spec any, pins []pinEntry, list func(any) ([]versions.VersionTag, error), rootPin string, cs []string) (first []lockCand, more func() ([]lockCand, error), conflict string, err error) {
	if rootPin != "" {
		// The operator was specific, so the root's constraint chooses; a
		// dependent that disagrees is a conflict to name, not to override.
		v, tag, err := lockResolve(spec, rootPin)
		if err != nil {
			return nil, nil, "", err
		}
		if len(satisfyingAll([]string{v}, cs)) == 0 {
			return nil, nil, fmt.Sprintf("the root constraint %q picks %s, which does not satisfy every demand: %s",
				rootPin, v, strings.Join(cs, " and ")), nil
		}
		if perr := pinRefusal(pins, v); perr != nil {
			if older := olderRootCandidates(spec, pins, list, rootPin, cs); len(older) > 0 {
				return older, nil, "", nil
			}
			return nil, nil, fmt.Sprintf("the root constraint %q picks %s, which the build refuses: %v", rootPin, v, perr), nil
		}
		return []lockCand{{v, tag}}, nil, "", nil
	}
	if len(cs) == 0 && len(pins) == 0 {
		v, tag, err := lockResolve(spec, "")
		if err != nil {
			return nil, nil, "", err
		}
		return []lockCand{{v, tag}}, func() ([]lockCand, error) {
			vts, err := list(spec)
			if err != nil {
				return nil, err
			}
			var rest []lockCand
			for _, vt := range vts {
				if vt.Version != v {
					rest = append(rest, lockCand{vt.Version, vt.Tag})
				}
			}
			return rest, nil
		}, "", nil
	}
	vts, err := list(spec)
	if err != nil {
		return nil, nil, "", err
	}
	all := make([]string, 0, len(vts))
	tags := make(map[string]string, len(vts))
	for _, vt := range vts {
		all = append(all, vt.Version)
		tags[vt.Version] = vt.Tag
	}
	for _, v := range satisfyingAll(all, cs) {
		first = append(first, lockCand{v, tags[v]})
	}
	if len(first) == 0 {
		return nil, nil, fmt.Sprintf("no version satisfies every demand: %s (%d candidate(s))",
			strings.Join(cs, " and "), len(all)), nil
	}
	// Of the versions the demands allow, only those the build accepts.
	allowed := first[:0:0]
	var refusal error
	for _, c := range first {
		perr := pinRefusal(pins, c.version)
		if perr == nil {
			allowed = append(allowed, c)
		} else if refusal == nil {
			refusal = perr
		}
	}
	if len(allowed) == 0 {
		return nil, nil, noPinnedVersion(pins, cs, refusal), nil
	}
	return allowed, nil, "", nil
}

// olderRootCandidates are the versions the root's constraint allows, the
// demands allow and the build accepts, newest first. The root's resolved
// version is only the NEWEST its constraint allows, and it is the one the build
// refuses; a range root ("^1") also allows older ones, so a conflict named
// because the newest is not pinned is a false one (go-zpkg/zpkb#626 review).
//
// The root is read by versions.Resolve's grammar (semver.ParseRange), where a
// bare 1.3.1 is EXACT and has no older candidate; the demands are artifact's
// (satisfyingAll), where a bare X is ^X. Mixing the two would swap the exact
// version the operator named for a newer one.
func olderRootCandidates(spec any, pins []pinEntry, list func(any) ([]versions.VersionTag, error), rootPin string, cs []string) []lockCand {
	rng, err := semver.ParseRange(rootPin)
	if err != nil {
		return nil
	}
	vts, err := list(spec)
	if err != nil {
		return nil
	}
	all := make([]string, 0, len(vts))
	tags := make(map[string]string, len(vts))
	for _, vt := range vts {
		all = append(all, vt.Version)
		tags[vt.Version] = vt.Tag
	}
	var out []lockCand
	for _, c := range satisfyingAll(all, cs) {
		if sv, err := semver.ParseVersion(c); err != nil || !rng.Satisfies(sv) {
			continue
		}
		if pinRefusal(pins, c) == nil {
			out = append(out, lockCand{c, tags[c]})
		}
	}
	return out
}

// lockPick chooses the version a project is pinned to given what is demanded of
// it: the first of lockCandidates.
func lockPick(spec any, rootPin string, cs []string) (string, string, error) {
	first, _, conflict, err := lockCandidates(spec, nil, lockList, rootPin, cs)
	switch {
	case err != nil:
		return "", "", err
	case conflict != "":
		return "", "", fmt.Errorf("%s", conflict)
	}
	return first[0].version, first[0].tag, nil
}

// pinViolations judges the pins against each other, EXACTLY the way a build
// reads them: every runtime and build dependency of a pinned project, reduced
// for the target at that project's PINNED version, must be satisfied by the
// version the lock pins for it. A pin that no longer satisfies its dependent is
// a hole, said by edge, not a lock to be committed.
//
// A dependency the lock does not pin is not judged here (it is not a version
// the lock chose); one whose pinned version cannot be parsed IS a violation,
// because "cannot compare" must not read as "holds".
func pinViolations(set *logical.Set, overlayDir, pantryDir string, tgt target.Target, pins []lockedPin) []string {
	at := make(map[string]string, len(pins))
	for _, p := range pins {
		at[p.Project] = p.Version
	}
	var out []string
	for _, p := range pins {
		r, _, err := recipeLoader(set, overlayDir, pantryDir, p.Project)
		if err != nil || r == nil {
			continue // already reported as unresolved by the pick
		}
		// The solver never offers an unpinned version, but a runnable lock swaps
		// in a PUBLISHED one afterwards: that one is judged here as well.
		if perr := recipePinRefusal(r, p.Version); perr != nil {
			out = append(out, fmt.Sprintf("%s %s: the build would refuse this version: %v", p.Project, p.Version, perr))
		}
		// The build's side is what the planner asks of the lock (`zpkb plan
		// --lock`): the build dependencies AND the base toolchain the build
		// injects, so a lock this writes is one that plan does not refuse.
		for _, kind := range []struct {
			name string
			deps map[string]string
		}{
			{"runtime", build.ReduceDepsAt(r.Dependencies, tgt, p.Version)},
			{"build", build.EvalToolConstraintsAt(p.Project, r.Dependencies, build.BuildDeps(r), tgt, p.Version)},
		} {
			for dep, cons := range kind.deps {
				dv, pinned := at[dep]
				if !pinned || cons == "" || cons == "*" {
					continue
				}
				if artifact.ParseVer(dv).Raw == "" || !artifact.ParseVer(dv).Satisfies(cons) {
					out = append(out, fmt.Sprintf("%s %s: %s dependency %s %q is not satisfied by the pinned %s",
						p.Project, p.Version, kind.name, dep, cons, dv))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// lockfileVersion is artifact's, so a bump cannot be made in one repository
// and missed in the other.
const lockfileVersion = artifact.LockfileVersion

// bkVersion is the module version of the running bk, which is what Spack
// records for the same reason: a lock is evidence about a resolution, and the
// resolver is part of it. A local build has no version stamped in, and saying
// `(devel)` is more honest than leaving the field out.
func bkVersion() string {
	if bi, ok := buildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(unknown)"
}

// buildInfo is a seam: a test binary's own build info is not bk's, and both
// branches above have to be reachable.
var buildInfo = debug.ReadBuildInfo

// resolveLock turns a closure order into pins, hashing as it goes.
//
// `order` is topological, deps first, so a dependency's spec hash is always
// already in hand when its dependent is hashed. That is why this loop is not
// sorted and the OUTPUT is.
// resolveLock pins every project in order.
//
// runnable chooses WHICH QUESTION the versions answer: false pins the newest
// the recipes can build (what `zpkb factory --lock` is about to build), true
// pins the newest published for the target (what `zpkx --lock` can install).
// They are different sets — see lockpublished.go, where the measurement is.
// rootPins carries the constraint a ROOT was named with, if any.
//
// The versions are chosen first, all of them, by lockSolver: what a project is
// asked is read from its dependents' recipes at the version each was chosen at
// (runtime dependencies, build dependencies and the base toolchain), and a
// root's own constraint is read by versions.Resolve's grammar, apart from the
// dependents', which are artifact's.
func resolveLock(set *logical.Set, overlayDir, pantryDir string, tgt target.Target,
	order []string, read map[string][]*pantry.Recipe, runnable bool,
	rootPins map[string]string) ([]lockedPin, []string) {
	var pins []lockedPin
	var unresolved []string
	hashes := map[string]string{}
	noRecipe := map[string]string{}
	recipes := map[string]*pantry.Recipe{}
	for _, proj := range order {
		r, _, err := recipeLoader(set, overlayDir, pantryDir, proj)
		if err != nil || r == nil {
			noRecipe[proj] = fmt.Sprintf("%s (no recipe: %v)", proj, err)
			continue
		}
		recipes[proj] = r
	}
	solver := newLockSolver(tgt, order, recipes, rootPins)
	chosen, why := solver.run()
	lockObserve(solver)
	for _, proj := range order {
		if msg, bad := noRecipe[proj]; bad {
			unresolved = append(unresolved, msg)
			continue
		}
		if msg, bad := why[proj]; bad {
			unresolved = append(unresolved, fmt.Sprintf("%s (%s)", proj, msg))
			continue
		}
		// Every project with a recipe is either chosen or in why (run sets one of
		// the two), so cand is never the zero value here.
		cand := chosen[proj]
		v, resolvedTag := cand.version, cand.tag
		if runnable {
			// What is demanded of it, from the dependents as chosen.
			cs, _, _ := solver.demandsOn(proj, len(solver.rev))
			if rp := rootPins[proj]; rp != "" {
				cs = append(cs, rp)
			}
			// A project with nothing published for this platform is a HOLE
			// in a runnable lock, not a pin to quietly leave at the recipe's
			// version: the whole promise of the mode is that `zpkx --lock`
			// can install every line.
			// OSDir, because this asks the registry for a path, and the path
			// carries the libc. Asking under "linux" for a musl lock would
			// resolve to glibc bottles and call the lock runnable.
			pv, perr := publishedVersionFor(proj, cs, tgt.OSDir(), tgt.Arch)
			if perr != nil {
				unresolved = append(unresolved, fmt.Sprintf("%s (nothing published for %s: %v)", proj, tgt.Slug(), perr))
				continue
			}
			if pv != v {
				// The tag belongs to the recipe's version, not to the
				// published one this lock pins instead.
				resolvedTag = ""
			}
			v = pv
		}
		// A tag that ReadLock would refuse is not recorded: the lock must
		// stay readable, and an absent tag only costs a listing.
		if artifact.ValidateLockTag(resolvedTag) != nil {
			resolvedTag = ""
		}
		// The recipes the closure itself read. Not re-read: the walk already
		// has them, and a project whose recipes do not load never reaches
		// `order`, so a second read could only fail in ways nothing can test.
		recs := read[proj]
		sh, err := specHash(recs, proj, v, tgt, hashes, specDeps(recs, tgt))
		if err != nil {
			unresolved = append(unresolved, fmt.Sprintf("%s (%v)", proj, err))
			continue
		}
		hashes[proj] = sh
		pins = append(pins, lockedPin{Project: proj, Version: v, Spec: sh, Tag: resolvedTag})
	}
	// Sorted, not closure order: a lock is a SET of facts and is read as a
	// diff. Topological order changes when an unrelated dependency moves, and
	// every line would then appear to have changed.
	sort.Slice(pins, func(i, j int) bool { return pins[i].Project < pins[j].Project })
	// After the pick, because a build dependency's constraint depends on the
	// version of the project that asks, which is only known now.
	unresolved = append(unresolved, pinViolations(set, overlayDir, pantryDir, tgt, pins)...)
	return pins, unresolved
}

// renderLock writes the lock, through artifact's one copy of the format.
func renderLock(d lockDoc) string { return artifact.RenderLock(d) }

// readLock parses a lock back, through ARTIFACT's parser and through bk's own
// file seam, so a test that stubs osReadFile still drives this path.
func readLock(path string) (lockDoc, error) {
	src, err := osReadFile(path)
	if err != nil {
		return lockDoc{}, err
	}
	return artifact.ParseLock(src, path)
}

// lockDrift is one disagreement between a lock and today.
type lockDrift struct{ project, was, now string }

// compareLock says what moved between a lock and a fresh resolution.
//
// # THE INTERESTING CASE IS THE ONE A VERSION CANNOT SEE
//
// A project whose VERSION is unchanged and whose SPEC HASH moved is a recipe
// that was edited under a pin. That is the case the spec hash exists for, and
// it is reported in its own words rather than as a hash diff nobody reads.
func compareLock(was, now []lockedPin) []lockDrift {
	index := func(ps []lockedPin) map[string]lockedPin {
		m := make(map[string]lockedPin, len(ps))
		for _, p := range ps {
			m[p.Project] = p
		}
		return m
	}
	a, b := index(was), index(now)
	var out []lockDrift
	for _, p := range was {
		q, ok := b[p.Project]
		if !ok {
			out = append(out, lockDrift{p.Project, p.Version, "(gone from the closure)"})
			continue
		}
		switch {
		case p.Version != q.Version:
			out = append(out, lockDrift{p.Project, p.Version, q.Version})
		case p.Spec != q.Spec:
			out = append(out, lockDrift{p.Project,
				"spec " + shortHash(p.Spec),
				"spec " + shortHash(q.Spec) + " — same version, so something it is built FROM changed"})
		}
	}
	for _, q := range now {
		if _, ok := a[q.Project]; !ok {
			out = append(out, lockDrift{q.Project, "(not in the lock)", q.Version})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].project < out[j].project })
	return out
}

// lockAge says how old a lock is, in artifact's words.
func lockAge(generated string, now time.Time) string { return artifact.LockAge(generated, now) }

// checkLock re-resolves a lock's own roots and says what moved.
//
// # WHOSE IDEA THIS IS
//
// Cargo's `--locked` and npm's `ci` both exist because a lock nobody verifies
// is a lock nobody can rely on: they refuse to run when the lock and a fresh
// resolution disagree. Spack keeps the same shape from the other end — it
// reuses a lockfile's concrete specs unless a run forces re-concretization.
//
// What is reported, and in this order of interest:
//
//	a version that moved          — the ordinary case, and the one a
//	                                version-only lock could also catch
//	a SPEC HASH that moved while  — a recipe edited UNDER a pin. This is the
//	the version did not             case the spec hash exists for, and the
//	                                only one nothing else here can see
//	a project that left or joined — the closure's SHAPE changed
//	a revision that differs       — said, never fatal on its own: a pantry
//	                                can move without moving any answer, and
//	                                calling that drift would make the check
//	                                cry wolf until nobody ran it
func checkLock(want lockDoc, roots []string, pantryDir, overlayDir, overridesDir, platform string,
	stdout, stderr io.Writer) int {
	lset, err := logical.LoadDir(overridesDir)
	if err != nil {
		fmt.Fprintln(stderr, "lock:", err)
		return 2
	}
	osn, arch, _ := strings.Cut(platform, "/")
	tgt := target.Target{Platform: osn, Arch: arch}
	warn := func(s string) { fmt.Fprintln(stderr, s) }

	// ⛔ --check MUST apply the roots' constraints too, and they come from the
	// FILE's own `roots`. Re-resolving `nodejs.org@22` without the `@22` would
	// pick 26 and report drift against a lock that is exactly right — a report
	// of movement that never happened, which is the one thing --check must not
	// produce.
	walk := walkLock(lset, overlayDir, pantryDir, tgt, roots, warn)
	order, read, rootPins := walk.order, walk.read, walk.rootPins
	if len(order) == 0 {
		fmt.Fprintln(stderr, "lock: the closure is empty — nothing was read, so this says nothing about the lock")
		return 2
	}
	// ⛔ RE-RESOLVE BY THE QUESTION THE FILE ANSWERS, which the file states.
	// Checked by the other question, a lock pinned to published versions
	// reports as drift on every project the recipes have moved ahead of —
	// a report of movement that never happened. `--check` refuses re-stated
	// roots and platform for the same reason, and takes the mode from the
	// file just as it takes those.
	mode := artifact.LockPinned(want)
	now, unresolved := resolveLock(lset, overlayDir, pantryDir, tgt, order, read, mode == artifact.PinsPublished, rootPins)

	fmt.Fprintf(stdout, "lock: %s · %s · %d pinned, %s · pinned from the %s\n",
		platform, want.Generated, len(want.Pins), lockAge(want.Generated, lockNow()), mode)
	for _, r := range []struct{ name, was, now string }{
		{"pantry", want.Pantry, gitRevOf(pantryDir)},
		{"overlay", want.Overlay, gitRevOf(overlayDir)},
	} {
		if r.was != r.now {
			fmt.Fprintf(stdout, "lock: %s revision differs: %s → %s\n", r.name, r.was, r.now)
		}
	}
	// An unresolved project is not drift — it is an answer nobody got — and
	// it must not be folded into the moved count, or a registry outage would
	// read as a pantry that changed.
	for _, u := range unresolved {
		fmt.Fprintf(stderr, "lock: unresolved: %s\n", u)
	}

	drift := compareLock(want.Pins, now)
	if len(drift) == 0 && len(unresolved) == 0 {
		fmt.Fprintf(stdout, "lock: %d project(s), none moved\n", len(now))
		return 0
	}
	for _, d := range drift {
		fmt.Fprintf(stdout, "  %-34s %s → %s\n", d.project, d.was, d.now)
	}
	if len(drift) > 0 {
		fmt.Fprintf(stdout, "lock: %d of %d moved\n", len(drift), len(want.Pins))
	}
	return 1
}
