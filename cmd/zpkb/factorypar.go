package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/recipefile"
	"github.com/go-zpkg/zpkb/target"
)

// Concurrent factory: what turns the sequential loop into scheduler tasks.
//
// Every package of the closure list is ONE task (sched.go). A task works on its
// own fork of the factory — own stdout and stderr, own tallies, own failure
// text, own stage entries, own copy of the Runner — and the fork is folded back
// into the real factory, in list order, when it is that package's turn. So the
// log, failures.txt, failures-detail.txt, tests.txt, the stage plan and the
// summary are exactly what the sequential loop produced, whatever order the
// builds finished in.

// outGate holds a fork's output back until it is the package's turn, then
// writes through. The package at the head of the list therefore streams live —
// a one-hour llvm build is not silent for an hour — and the others replay when
// they reach the head.
type outGate struct {
	mu   sync.Mutex
	w    io.Writer
	buf  bytes.Buffer
	live bool
}

func (g *outGate) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.live {
		return g.w.Write(p)
	}
	return g.buf.Write(p)
}

// open flushes what was held back and goes live. It is safe to call twice.
func (g *outGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.live {
		return
	}
	g.w.Write(g.buf.Bytes())
	g.buf = bytes.Buffer{}
	g.live = true
}

// forker makes the per-package forks of one factory.
//
// proto is a copy of the factory taken before any package ran, with the
// per-run state zeroed; it is never written, so forks may copy it from any
// goroutine. runner is the shared Runner, whose only field a build writes that
// a later build reads is Built (the hash of each project built so far, which a
// dependent finds its dependency by). It is guarded by mu: a fork takes a
// snapshot when it starts, and hands its additions back when it ends, which is
// before any dependent can start.
type forker struct {
	mu     sync.Mutex
	proto  factory
	runner *build.Runner
}

func newForker(f *factory) *forker {
	p := *f
	p.failures, p.failuresDetail, p.tests = bytes.Buffer{}, bytes.Buffer{}, bytes.Buffer{}
	p.ok, p.skipped, p.failed = 0, 0, 0
	p.lockRefused = false
	p.testCounts, p.pushed = nil, nil
	if f.stage != nil {
		// Only the header (dist, platform, seed) is what a fork's entries are
		// validated against; the entries themselves come back through absorb.
		h := *f.stage
		h.Artifacts = nil
		p.stage = &h
	}
	return &forker{proto: p, runner: f.runner}
}

// fork returns a factory that writes to stdout and stderr, builds with jobs
// (0 = keep the runner's own setting) and shares nothing mutable with the rest.
func (k *forker) fork(stdout, stderr io.Writer, jobs int) *factory {
	c := k.proto
	c.stdout, c.stderr = stdout, stderr
	c.testCounts = map[testState]int{}
	if k.proto.stage != nil {
		h := *k.proto.stage
		c.stage = &h
	}
	k.mu.Lock()
	r := *k.runner
	r.Built = maps.Clone(k.runner.Built)
	k.mu.Unlock()
	if jobs > 0 {
		r.Concurrency = jobs
	}
	c.runner = &r
	return &c
}

// publishBuilt hands a fork's Built entries back to the shared runner.
func (k *forker) publishBuilt(c *factory) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.runner.Built == nil {
		k.runner.Built = map[string]string{}
	}
	maps.Copy(k.runner.Built, c.runner.Built)
}

// absorb folds a finished fork's tallies into f. Called in list order, from one
// goroutine, so f needs no lock.
func (f *factory) absorb(c *factory) {
	f.ok += c.ok
	f.skipped += c.skipped
	f.failed += c.failed
	f.lockRefused = f.lockRefused || c.lockRefused
	f.failures.Write(c.failures.Bytes())
	f.failuresDetail.Write(c.failuresDetail.Bytes())
	f.tests.Write(c.tests.Bytes())
	for s, n := range c.testCounts {
		f.testCounts[s] += n
	}
	f.pushed = append(f.pushed, c.pushed...)
	if f.stage != nil {
		for _, e := range c.stage.Artifacts {
			f.stage.put(e)
		}
	}
}

// projectEnv is what visiting one project reads that is not on the factory.
type projectEnv struct {
	logical     *logical.Set
	overlayDir  string
	pantryDir   string
	maxVersions int
}

// recipeOf is the recipe of project p as a consumer reads it (the overlay merged
// over upstream), or nil when it cannot be read: the audit then credits nothing
// for p instead of guessing.
func (env projectEnv) recipeOf(p string) *pantry.Recipe {
	// The loaders return a nil recipe with every error (pantry.Parse never
	// returns a partial one), so the error needs no second guard here.
	if env.overlayDir != "" {
		r, _ := recipefile.LoadMerged(env.logical, env.overlayDir, env.pantryDir, p)
		return r
	}
	r, _ := recipefile.LoadOverridden(env.logical, env.pantryDir, p)
	return r
}

// processProject is one iteration of the factory's loop: mirror, or load the
// recipe, pick the versions and build each. It is the loop body unchanged, only
// moved onto the fork it runs on.
func (f *factory) processProject(proj string, env projectEnv) {
	if f.mirror != "" {
		vers, err := f.mirrorVersionsFor(proj, f.requested[proj], env.maxVersions)
		if err != nil {
			f.fail(proj, "", "versions", err)
			return
		}
		for _, v := range vers {
			f.mirrorOne(proj, v)
		}
		return
	}
	rec, recDir, err := recipefile.LoadBuildRecipe(env.logical, env.overlayDir, env.pantryDir, proj)
	switch {
	case errors.Is(err, recipefile.ErrNoRecipe):
		// A pantry need not be complete: the closure walk names projects
		// that resolve from upstream and have no recipe here.
		fmt.Fprintf(f.stdout, "SKIP %s (no recipe)\n", proj)
		return
	case err != nil:
		// A recipe that exists and does not parse is a failure worth
		// recording, not a gap worth skipping.
		f.fail(proj, "", "recipe", err)
		return
	}
	// `platforms:` was parsed and consulted by nobody, so a darwin run
	// attempted every linux-only recipe and collected the failures. Of the
	// 81 recipes whose platforms: excludes darwin, seven do have a darwin
	// artifact and all seven are MIRRORS — this factory has never built one,
	// so nothing that could succeed is being dropped here.
	if !pantry.Supports(rec, f.tgt.Platform, f.tgt.Arch) {
		fmt.Fprintf(f.stdout, "SKIP %s (recipe does not target %s)\n", proj, f.platform)
		f.skipped++
		return
	}
	vers, err := f.versionsToVisit(rec, proj, f.requested[proj], env.maxVersions)
	if err != nil {
		// In --test-only a version we cannot name is a test that never
		// ran, not a build that failed: nothing was going to be built.
		if f.testOnly {
			f.recordTest(testNotRun, proj, "", err)
			return
		}
		f.fail(proj, "", "versions", err)
		return
	}
	f.runner.RecipeDir = recDir
	// The same reading the closure walk makes: a consumer resolves the overlay
	// merged over upstream.
	f.recipeOf = env.recipeOf
	for _, v := range vers {
		f.buildOne(rec, proj, v)
	}
}

// listEdges is, for each project of list, the projects of list it waits for:
// its runtime and build dependencies, read off the recipes the closure walk
// already read (`read`, closureOf's third result) with the same reductions the
// walk and the builder use — build.DepSpecs over Dependencies, and over
// build.BuildDeps.
//
// Only a dependency that comes EARLIER in the list is a dependency edge. The
// list is the sequential order and a valid build order, so this keeps it a
// topological order, and it is what breaks the cycles the build graph has
// (gnu.org/gcc build-depends on itself): the edge that closes a cycle points
// forward. One that points forward becomes an ordering-only edge the other way
// (the later project waits for the earlier one, as it did sequentially), so
// nothing a project could see depends on which build finishes first.
//
// A project the walk did not read has no known dependencies, so it waits for
// the project before it — the sequential order, which is always safe. That is
// every project when there was no closure walk (--no-closure, where the
// operator's order is the order) and whenever `read` is nil.
//
// Every build's environment also holds the base toolchain (build.BaseToolchain),
// and with --libc=zpkx the gnu.org/glibc artifact, whether or not a recipe names
// them; so a project that is not itself one of them waits for the ones that come
// before it in the list.
//
// hard edges are dependencies: a failure skips the dependent. soft edges only
// order — the "wait for the previous entry" of an unread project — and never
// skip anything.
type listGraph struct{ hard, soft [][]int }

// orderOnly is the graph with every dependency demoted to an ordering edge.
func (g listGraph) orderOnly() listGraph {
	o := listGraph{hard: make([][]int, len(g.hard)), soft: make([][]int, len(g.soft))}
	for i := range g.hard {
		o.soft[i] = append(slices.Clone(g.soft[i]), g.hard[i]...)
	}
	return o
}

func listEdges(list []string, read map[string][]*pantry.Recipe, tgt target.Target, zpkxLibc bool) listGraph {
	pos := make(map[string]int, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		pos[list[i]] = i // the first occurrence wins
	}
	ambient := map[string]bool{}
	for _, spec := range build.BaseToolchain() {
		ambient[depName(spec)] = true
	}
	// buildscript/wrapper.go adds +llvm.org to every Linux build, and under
	// --libc=zpkx glibc, the kernel headers, binutils and libcxx as well.
	ambient["llvm.org"] = true
	if zpkxLibc {
		for _, name := range buildscript.ZpkxAmbientProjects() {
			ambient[name] = true
		}
	}
	g := listGraph{hard: make([][]int, len(list)), soft: make([][]int, len(list))}
	for i, p := range list {
		seen := map[int]bool{}
		add := func(name string) {
			j, in := pos[name]
			switch {
			case !in || j == i || seen[j]:
			case j < i:
				seen[j] = true
				g.hard[i] = append(g.hard[i], j)
			default:
				// A dependency listed AFTER its dependent: sequentially the
				// dependent ran first, so the dependency waits for it (ordering
				// only), or what the dependent saw would depend on timing.
				seen[j] = true
				g.soft[j] = append(g.soft[j], i)
			}
		}
		// A toolchain project's own environment holds the other members too
		// (only itself is left out), so it waits for the earlier ones.
		for name := range ambient {
			add(name)
		}
		recs, ok := read[p]
		if !ok && i > 0 {
			g.soft[i] = []int{i - 1}
		}
		for _, rec := range recs {
			for _, deps := range []map[string]any{rec.Dependencies, build.BuildDeps(rec)} {
				for _, spec := range build.DepSpecs(deps, tgt) {
					add(depName(spec))
				}
			}
		}
		slices.Sort(g.hard[i]) // map order must not reach the graph
	}
	for i := range g.soft {
		slices.Sort(g.soft[i])
		g.soft[i] = slices.Compact(g.soft[i])
	}
	return g
}

// errPackageFailed is what a package's task returns when one of its versions
// failed, so the scheduler holds back its dependents. The failure itself is
// already in the fork's tallies.
var errPackageFailed = errors.New("a version failed")

// runProjects visits every project of list, up to par at a time, and leaves f
// exactly as the sequential loop would have: output, tallies, failure text,
// tests and stage entries all arrive in list order. budget is the total number
// of jobs the builds running together share; with par == 1 each build keeps the
// runner's own setting (--jobs, 0 = one per CPU) instead.
//
// With par == 1 nothing is ever skipped: every edge only orders, which is what
// the sequential loop always did.
func (f *factory) runProjects(list []string, g listGraph, env projectEnv, par, budget int) {
	if par == 1 {
		g = g.orderOnly()
	}
	if par > 1 {
		fmt.Fprintf(f.stdout, "parallel: up to %d package(s) at once, sharing %d job(s)\n", par, budget)
	}
	k := newForker(f)
	outs := make([]*outGate, len(list))
	errs := make([]*outGate, len(list))
	forks := make([]*factory, len(list))
	for i := range list {
		outs[i], errs[i] = &outGate{w: f.stdout}, &outGate{w: f.stderr}
	}
	index := func(name string) int {
		i, _ := strconv.Atoi(name)
		return i
	}
	err := runSched(listNodes(list, g), schedOptions{Parallel: par, Budget: budget}, schedHooks{
		Run: func(name string, jobs int) error {
			i := index(name)
			if par == 1 {
				jobs = 0
			}
			c := k.fork(outs[i], errs[i], jobs)
			forks[i] = c
			c.processProject(list[i], env)
			k.publishBuilt(c)
			if c.failed > 0 {
				return errPackageFailed
			}
			return nil
		},
		Turn: func(name string) {
			i := index(name)
			outs[i].open()
			errs[i].open()
		},
		Done: func(o schedOutcome) {
			i := index(o.Name)
			outs[i].open()
			errs[i].open()
			if forks[i] != nil && !o.Panicked {
				f.absorb(forks[i])
			}
			switch {
			case o.Panicked:
				f.fail(list[i], "", "panic", o.Err)
			case o.Skipped:
				f.fail(list[i], "", "dependency", fmt.Errorf("not attempted: %s did not succeed", list[index(o.Blocker)]))
			}
		},
	})
	if err != nil {
		// The edges only ever point to an earlier entry of the list, so the
		// graph cannot be refused; this is the guard if that ever changes.
		f.fail("scheduler", "", "graph", err)
	}
}

// listNodes is the scheduler graph of list: one node per entry, named by its
// index (a project can appear twice in an operator's --recipes, and the
// sequential loop visited it twice).
func listNodes(list []string, g listGraph) []schedNode {
	nodes := make([]schedNode, len(list))
	for i := range list {
		nodes[i].Name = fmt.Sprint(i)
		for _, j := range g.hard[i] {
			nodes[i].Deps = append(nodes[i].Deps, fmt.Sprint(j))
		}
		for _, j := range g.soft[i] {
			nodes[i].After = append(nodes[i].After, fmt.Sprint(j))
		}
	}
	return nodes
}
