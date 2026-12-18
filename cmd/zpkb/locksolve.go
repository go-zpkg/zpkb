package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
	"github.com/go-zpkg/zpkb/versions"
)

// lockSearchBudget bounds the backtracking of lockSolver, in projects tried. A
// closure whose constraints cannot be met without an exhaustive search is
// reported as unresolved, not searched until the CI timeout: the answer "the
// search was cut" is a refusal, never a pin.
//
// A variable only so that a test can make the budget small enough to be met.
var lockSearchBudget = 200000

// lockCand is one version a project may be pinned to, with the tag its recipe
// derives for it.
type lockCand struct{ version, tag string }

// lockSolver chooses the version of every project of a closure so that each
// choice satisfies what the projects already chosen demand of it.
//
// WHY THIS IS A SEARCH AND NOT ONE PASS. What a dependent demands depends on the
// dependent's own version: the recipe's `dependencies:` and `build:` blocks are
// scoped (`darwin:`, `linux/aarch64:`, `<1.20:`), and a scope that holds at 1.4
// may not at 1.3.1. A constraint therefore has to be read at the version the
// dependent was CHOSEN at (build.ReduceDepsAt), and so the dependent has to be
// chosen first. Projects are visited dependents-first (the reverse of the
// closure's own order), each picks its newest version satisfying every demand
// already made of it, and the next one is then judged by that choice.
//
// That greedy walk is not complete: a dependent's newest version can ask for
// something its dependency has no version of, while an older dependent would
// not. One pass cannot know, so a dead end hands control back to the projects
// that spoke in it (backjumping: a project that made no demand on the one that
// failed is not tried again) and they try their next older version. The search
// is bounded by lockSearchBudget. When it fails, nothing is relaxed: every
// project the greedy walk could not place is reported with the constraints and
// the dependents that made them.
type lockSolver struct {
	tgt      target.Target
	rev      []string // dependents before their dependencies
	recipes  map[string]*pantry.Recipe
	rootPins map[string]string
	chosen   map[string]lockCand
	errs     map[string]error // a project whose versions could not be read at all
	edgesAt  map[string]map[string][]string
	// moreErr is a project whose OLDER versions could not be listed when a later
	// project's failure asked for them: the search stopped there, and run says so.
	moreErr   map[string]error
	edgeReads int // how many times a recipe's edges were computed, not cached
	steps     int
	cut       bool
	// listed memoises a project's version listing: backtracking asks for the
	// same project's versions once per visit, and each unmemoised ask is a
	// remote read (versions.List).
	listed map[string]listing
	// pins are each project's sha256 entries, read once.
	pins map[string][]pinEntry
	// lists counts the listings really made (not memoised); a test reads it.
	lists int
}

// listing is one memoised answer of lockList, error included: a registry that
// failed is not asked again in the same run.
type listing struct {
	vts []versions.VersionTag
	err error
}

// listFor is lockList for project, asked at most once per solver.
func (s *lockSolver) listFor(project string) func(any) ([]versions.VersionTag, error) {
	return func(spec any) ([]versions.VersionTag, error) {
		if l, ok := s.listed[project]; ok {
			return l.vts, l.err
		}
		s.lists++
		vts, err := lockList(spec)
		s.listed[project] = listing{vts, err}
		return vts, err
	}
}

// candidates is lockCandidates for project, with its sha256 pins and the memo.
func (s *lockSolver) candidates(project string, cs []string) ([]lockCand, func() ([]lockCand, error), string, error) {
	return lockCandidates(s.recipes[project].Versions, s.pins[project], s.listFor(project), s.rootPins[project], cs)
}

// lockObserve is called with the solver once it has run; a test reads its
// counters (steps, edgeReads) and asks it what a project demanded.
var lockObserve = func(*lockSolver) {}

func newLockSolver(tgt target.Target, order []string, recipes map[string]*pantry.Recipe, rootPins map[string]string) *lockSolver {
	s := &lockSolver{
		tgt: tgt, recipes: recipes, rootPins: rootPins,
		chosen:  map[string]lockCand{},
		errs:    map[string]error{},
		moreErr: map[string]error{},
		edgesAt: map[string]map[string][]string{},
		listed:  map[string]listing{},
		pins:    map[string][]pinEntry{},
	}
	for p, r := range recipes {
		s.pins[p] = pinEntries(r.Distributable, r.Sources)
	}
	s.rev = dependentsFirst(tgt, order, recipes)
	return s
}

// dependentsFirst orders the projects so that a project comes before everything
// it depends on, by ANY edge a build reads: runtime, build and base-toolchain.
// The closure's own order follows runtime dependencies only, so a build
// dependency (cmake for libcxx) could be chosen BEFORE the project that
// constrains it and the constraint would never reach the choice. Edges are the
// union over versions, which can only over-order, never under-order; a cycle is
// broken where the depth-first walk meets it again.
func dependentsFirst(tgt target.Target, order []string, recipes map[string]*pantry.Recipe) []string {
	deps := func(p string) []string {
		r := recipes[p]
		var out []string
		for d := range build.ReduceDeps(r.Dependencies, tgt) {
			out = append(out, d)
		}
		for d := range build.ReduceDeps(build.BuildDeps(r), tgt) {
			out = append(out, d)
		}
		for _, t := range build.BaseToolchain() {
			d, _, _ := strings.Cut(t, "@")
			out = append(out, d)
		}
		slices.Sort(out)
		return out
	}
	seen := map[string]bool{}
	var post []string
	var visit func(p string)
	visit = func(p string) {
		if seen[p] || recipes[p] == nil {
			return
		}
		seen[p] = true
		for _, d := range deps(p) {
			visit(d)
		}
		post = append(post, p)
	}
	for _, p := range order {
		visit(p)
	}
	slices.Reverse(post)
	return post
}

// edges is what dependent asks of every project, at the version it is chosen
// at: its runtime dependencies, its build dependencies and the base toolchain
// the build injects. Read from (project, constraint) pairs, so a bare `1` stays
// `1`.
func (s *lockSolver) edges(dependent, version string) map[string][]string {
	key := dependent + "\x00" + version
	if m, ok := s.edgesAt[key]; ok {
		return m
	}
	s.edgeReads++
	r := s.recipes[dependent]
	m := map[string][]string{}
	add := func(dep, c string) {
		if c == "" || c == "*" || dep == dependent || slices.Contains(m[dep], c) {
			return
		}
		m[dep] = append(m[dep], c)
	}
	for dep, c := range build.ReduceDepsAt(r.Dependencies, s.tgt, version) {
		add(dep, c)
	}
	for dep, c := range build.EvalToolConstraintsAt(dependent, r.Dependencies, build.BuildDeps(r), s.tgt, version) {
		add(dep, c)
	}
	s.edgesAt[key] = m
	return m
}

// demandsOn collects what the projects rev[:upto] chose to ask of project: the
// constraints, the indices that asked (the conflict set) and who asked, for the
// message.
func (s *lockSolver) demandsOn(project string, upto int) (cs []string, srcs map[int]bool, from []string) {
	srcs = map[int]bool{}
	for j := 0; j < upto; j++ {
		d := s.rev[j]
		c, ok := s.chosen[d]
		if !ok {
			continue
		}
		for _, k := range s.edges(d, c.version)[project] {
			if !slices.Contains(cs, k) {
				cs = append(cs, k)
			}
			srcs[j] = true
			from = append(from, fmt.Sprintf("%q by %s %s", k, d, c.version))
		}
	}
	slices.Sort(cs)
	return cs, srcs, from
}

// solve chooses rev[i:] given rev[:i]; on failure it returns the earlier
// indices the failure depends on.
func (s *lockSolver) solve(i int) (bool, map[int]bool) {
	if i == len(s.rev) {
		return true, nil
	}
	if s.steps++; s.steps > lockSearchBudget {
		s.cut = true
		return false, nil
	}
	p := s.rev[i]
	cs, srcs, _ := s.demandsOn(p, i)
	// A conflict has no candidate (first and more are nil), so the loop below
	// does not run and the failure is the demands that caused it.
	first, more, _, err := s.candidates(p, cs)
	if err != nil {
		s.errs[p] = err
		return s.solve(i + 1)
	}
	conf := maps.Clone(srcs)
	cands := first
	for k := 0; ; k++ {
		if k == len(cands) {
			if more == nil {
				break
			}
			rest, err := more()
			more = nil
			if err != nil {
				// Said by run, beside the conflict it may have hidden.
				s.moreErr[p] = err
				break
			}
			if len(rest) == 0 {
				break
			}
			cands = append(cands, rest...)
		}
		s.chosen[p] = cands[k]
		ok, cf := s.solve(i + 1)
		if ok {
			return true, nil
		}
		delete(s.chosen, p)
		// A cut search returns a nil conflict set: none of this project's
		// versions is to be retried, so the test below returns it upward too.
		if !cf[i] {
			return false, cf
		}
		for j := range cf {
			if j != i {
				conf[j] = true
			}
		}
	}
	return false, conf
}

// run chooses every project. When no assignment satisfies every demand it falls
// back to the greedy walk, which places what it can and says, for each project
// it cannot, what was asked of it and by whom. The second result maps a project
// to the reason it has no pin.
func (s *lockSolver) run() (map[string]lockCand, map[string]string) {
	why := map[string]string{}
	if ok, _ := s.solve(0); ok {
		for p, err := range s.errs {
			why[p] = err.Error()
		}
		return s.chosen, why
	}
	reason := ""
	if s.cut {
		reason = fmt.Sprintf(" (the search was cut after %d steps)", lockSearchBudget)
	}
	for _, p := range slices.Sorted(maps.Keys(s.moreErr)) {
		reason += fmt.Sprintf(" (older versions of %s could not be listed: %v)", p, s.moreErr[p])
	}
	s.chosen = map[string]lockCand{}
	clear(s.errs)
	for i, p := range s.rev {
		cs, _, from := s.demandsOn(p, i)
		first, _, conflict, err := s.candidates(p, cs)
		switch {
		case err != nil:
			why[p] = err.Error()
		case conflict != "":
			// No dependent asked for anything: say nothing of who asked, rather
			// than leave "asked " dangling before the reason.
			asked := ""
			if len(from) > 0 {
				asked = ": asked " + strings.Join(from, ", ")
			} else if reason != "" {
				asked = ":"
			}
			why[p] = conflict + asked + reason
		default:
			s.chosen[p] = first[0]
		}
	}
	return s.chosen, why
}
