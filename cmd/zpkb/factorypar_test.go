package main

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

func TestOutGateHoldsThenStreams(t *testing.T) {
	var w bytes.Buffer
	g := &outGate{w: &w}
	g.Write([]byte("held "))
	if w.Len() != 0 {
		t.Fatalf("a closed gate wrote through: %q", w.String())
	}
	g.open()
	g.open() // idempotent: must not replay the buffer
	g.Write([]byte("live"))
	if got := w.String(); got != "held live" {
		t.Fatalf("got %q", got)
	}
}

type countingWriter struct{ writes []string }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes = append(c.writes, string(p))
	return len(p), nil
}

func TestOutGateOpenIsOneFlush(t *testing.T) {
	w := &countingWriter{}
	g := &outGate{w: w}
	g.Write([]byte("x"))
	g.open()
	g.open()
	g.open()
	if !reflect.DeepEqual(w.writes, []string{"x"}) {
		t.Fatalf("underlying writes = %q, want exactly one flush", w.writes)
	}
}

func TestForkIsolatesAndPublishesBuilt(t *testing.T) {
	r := &build.Runner{Concurrency: 7}
	f := &factory{runner: r, stage: &stagePlan{Dist: "d", Artifacts: []stageEntry{{Project: "old"}}}, testCounts: map[testState]int{}}
	f.failures.WriteString("keep\n")
	f.ok = 3
	k := newForker(f)

	var o1, e1, o2, e2 bytes.Buffer
	a := k.fork(&o1, &e1, 0)
	b := k.fork(&o2, &e2, 2)
	if a.runner == r || a.runner == b.runner {
		t.Fatal("forks share a Runner")
	}
	if a.runner.Concurrency != 7 || b.runner.Concurrency != 2 {
		t.Fatalf("concurrency = %d, %d", a.runner.Concurrency, b.runner.Concurrency)
	}
	if a.ok != 0 || a.failures.Len() != 0 || len(a.stage.Artifacts) != 0 || a.stage.Dist != "d" {
		t.Fatalf("a fork must start with zeroed tallies and the stage header: %+v", a)
	}
	if a.stage == b.stage || a.testCounts == nil {
		t.Fatal("forks share a stage plan or lack counters")
	}
	a.runner.Built = map[string]string{"x": "1"} // nil in the shared runner
	k.publishBuilt(a)
	if !reflect.DeepEqual(r.Built, map[string]string{"x": "1"}) {
		t.Fatalf("shared Built = %v", r.Built)
	}
	c := k.fork(&o1, &e1, 0)
	if c.runner.Built["x"] != "1" {
		t.Fatal("a later fork does not see what an earlier one built")
	}
	c.runner.Built["y"] = "2" // the snapshot is a copy
	if _, in := r.Built["y"]; in {
		t.Fatal("a fork wrote the shared Built")
	}
	k.publishBuilt(c) // non-nil target

	// No stage plan: a fork has none either.
	g := newForker(&factory{runner: &build.Runner{}})
	if g.fork(&o1, &e1, 0).stage != nil {
		t.Fatal("stage invented")
	}
}

func TestAbsorbFoldsInPlace(t *testing.T) {
	f := &factory{stage: &stagePlan{}, testCounts: map[testState]int{testNotRun: 1}}
	f.failures.WriteString("a\n")
	c := &factory{stage: &stagePlan{Artifacts: []stageEntry{{Project: "p", Version: "1"}}}, testCounts: map[testState]int{testNotRun: 2}}
	c.ok, c.skipped, c.failed = 1, 2, 3
	c.failures.WriteString("b\n")
	c.failuresDetail.WriteString("bd\n")
	c.tests.WriteString("bt\n")
	c.pushed = []published{{}}
	f.absorb(c)
	f.absorb(c) // same address twice: put replaces
	if f.ok != 2 || f.skipped != 4 || f.failed != 6 || f.testCounts[testNotRun] != 5 {
		t.Fatalf("tallies: %+v", f)
	}
	if f.failures.String() != "a\nb\nb\n" || f.failuresDetail.String() != "bd\nbd\n" || f.tests.String() != "bt\nbt\n" {
		t.Fatalf("text: %q %q %q", f.failures.String(), f.failuresDetail.String(), f.tests.String())
	}
	if len(f.pushed) != 2 || len(f.stage.Artifacts) != 1 {
		t.Fatalf("pushed %d, stage %d", len(f.pushed), len(f.stage.Artifacts))
	}
	// Without a stage plan nothing is collected.
	g := &factory{testCounts: map[testState]int{}}
	g.absorb(&factory{testCounts: map[testState]int{}})
}

func TestListEdges(t *testing.T) {
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	rec := func(deps ...string) []*pantry.Recipe {
		d := map[string]any{}
		for _, s := range deps {
			d[s] = "*"
		}
		return []*pantry.Recipe{{Dependencies: d}}
	}
	list := []string{"lib", "tool", "app", "late", "lib"}
	read := map[string][]*pantry.Recipe{
		"lib":  rec(),
		"tool": rec("lib"),
		// app: runtime dep lib (twice, through two recipes), tool; "late" comes
		// AFTER app in the list, so that is no dependency edge; "nowhere" is not listed.
		"app":  append(rec("lib", "tool", "late", "nowhere"), rec("lib")...),
		"late": rec("app"),
	}
	got := listEdges(list, read, tgt, false)
	// The second "lib" has a read entry with no dependencies: no edges.
	want := [][]int{nil, {0}, {0, 1}, {2}, nil}
	if !reflect.DeepEqual(got.hard, want) {
		t.Fatalf("hard edges = %v, want %v", got.hard, want)
	}
	// app names "late", listed after it: late (3) waits for app (2), ordering
	// only; every other project is read and has no ordering edge.
	if wantSoft := [][]int{nil, nil, nil, {2}, nil}; !reflect.DeepEqual(got.soft, wantSoft) {
		t.Fatalf("soft edges = %v, want %v", got.soft, wantSoft)
	}

	// Without a read entry a project only FOLLOWS the one before it.
	chain := listEdges([]string{"a", "b", "c"}, nil, tgt, false)
	if !reflect.DeepEqual(chain.soft, [][]int{nil, {0}, {1}}) || len(chain.hard[1])+len(chain.hard[2]) != 0 {
		t.Fatalf("chain = %+v", chain)
	}
}

func TestListEdgesAddsTheAmbientToolchain(t *testing.T) {
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	list := []string{"gnu.org/make", "app.org", "gnu.org/glibc", "gnu.org/autoconf", "other.org"}
	read := map[string][]*pantry.Recipe{}
	for _, p := range list {
		read[p] = nil
	}
	// Every project waits for the base toolchain members listed before it,
	// toolchain members included: their own environment holds the others.
	plain := listEdges(list, read, tgt, false)
	if want := [][]int{nil, {0}, {0}, {0}, {0, 3}}; !reflect.DeepEqual(plain.hard, want) {
		t.Fatalf("hard = %v, want %v", plain.hard, want)
	}
	// With --libc=zpkx glibc is ambient too: later projects wait for it, and
	// it waits for the toolchain members before it.
	zpkx := listEdges(list, read, tgt, true)
	if want := [][]int{nil, {0}, {0}, {0, 2}, {0, 2, 3}}; !reflect.DeepEqual(zpkx.hard, want) {
		t.Fatalf("zpkx hard = %v, want %v", zpkx.hard, want)
	}
}

func TestListEdgesAddsTheCompilerEnvironment(t *testing.T) {
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	list := []string{"llvm.org", "kernel.org/linux-headers", "libcxx.llvm.org", "app"}
	// llvm.org is in every Linux build's environment; the headers and libcxx
	// only with --libc=zpkx.
	plain := listEdges(list, map[string][]*pantry.Recipe{"llvm.org": nil, "kernel.org/linux-headers": nil, "libcxx.llvm.org": nil, "app": nil}, tgt, false)
	if want := [][]int{nil, {0}, {0}, {0}}; !reflect.DeepEqual(plain.hard, want) {
		t.Fatalf("hard = %v, want %v", plain.hard, want)
	}
	zpkx := listEdges(list, map[string][]*pantry.Recipe{"llvm.org": nil, "kernel.org/linux-headers": nil, "libcxx.llvm.org": nil, "app": nil}, tgt, true)
	if want := [][]int{nil, {0}, {0, 1}, {0, 1, 2}}; !reflect.DeepEqual(zpkx.hard, want) {
		t.Fatalf("zpkx hard = %v, want %v", zpkx.hard, want)
	}
}

func TestListGraphOrderOnlyAndNodes(t *testing.T) {
	g := listGraph{hard: [][]int{nil, {0}, {0, 1}}, soft: [][]int{nil, nil, {1}}}
	got := listNodes([]string{"a", "a", "b"}, g)
	want := []schedNode{{Name: "0"}, {Name: "1", Deps: []string{"0"}}, {Name: "2", Deps: []string{"0", "1"}, After: []string{"1"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("nodes = %v", got)
	}
	o := g.orderOnly()
	if len(o.hard[1])+len(o.hard[2]) != 0 || !reflect.DeepEqual(o.soft, [][]int{nil, {0}, {1, 0, 1}}) {
		t.Fatalf("orderOnly = %+v", o)
	}
	if len(g.hard[2]) != 2 || len(g.soft[2]) != 1 {
		t.Fatal("orderOnly changed its receiver")
	}
}

func TestRunProjectsRefusesAForwardEdge(t *testing.T) {
	var out, errb bytes.Buffer
	f := &factory{stdout: &out, stderr: &errb, runner: &build.Runner{}, testCounts: map[testState]int{}}
	// 0 waits for 1 and 1 for 0: a cycle the sequential list order cannot make.
	f.runProjects([]string{"a", "b"}, listGraph{hard: [][]int{{1}, {0}}, soft: make([][]int, 2)}, projectEnv{}, 2, 2)
	if f.failed != 1 || !strings.Contains(f.failures.String(), "scheduler latest graph") {
		t.Fatalf("failed=%d failures=%q", f.failed, f.failures.String())
	}
}

// parallelHarness is a harness whose pantry holds three independent projects
// and one that needs the first two, with a build stub that can fail, panic and
// take time per project.
func parallelHarness(t *testing.T, behave func(project string) error) *factoryHarness {
	t.Helper()
	h := newFactoryHarness(t)
	yml := "versions:\n  github: a/x/tags\nbuild: make\n"
	writeClosureRecipe(t, h.pantry, "a.org", yml)
	writeClosureRecipe(t, h.pantry, "b.org", yml)
	writeClosureRecipe(t, h.pantry, "c.org", yml)
	writeClosureRecipe(t, h.pantry, "app.org", "dependencies:\n  a.org: '*'\n  b.org: '*'\n"+yml)
	inner := factoryBuild
	factoryBuild = func(r *build.Runner, p build.Plan, rec *pantry.Recipe, project string, a, b target.Target, out string) (build.Result, error) {
		if err := behave(project); err != nil {
			return build.Result{}, err
		}
		return inner(r, p, rec, project, a, b, out)
	}
	return h
}

func TestFactoryParallelReplaysInListOrder(t *testing.T) {
	// The first listed package is the slowest, so with real concurrency it
	// finishes last; the log must still read in list order.
	h := parallelHarness(t, func(p string) error {
		if p == "a.org" {
			time.Sleep(60 * time.Millisecond)
		}
		return nil
	})
	if code := h.run(t, "--parallel", "4", "--recipes", "a.org b.org c.org app.org", "--max-versions", "1"); code != 0 {
		t.Fatalf("code = %d\n%s%s", code, h.out.String(), h.errb.String())
	}
	out := h.out.String()
	if !strings.Contains(out, "parallel: up to ") {
		t.Fatalf("no parallel banner:\n%s", out)
	}
	if got := strings.Join(h.built, " "); !strings.Contains(got, "app.org@=2.0") || len(h.built) != 4 {
		t.Fatalf("built = %q", got)
	}
	prev := -1
	for _, p := range []string{"a.org", "b.org", "c.org", "app.org"} {
		i := strings.Index(out, p)
		if i < 0 || i < prev {
			t.Fatalf("%s is out of list order (at %d, previous %d):\n%s", p, i, prev, out)
		}
		prev = i
	}
}

func TestFactoryParallelFailureSkipsDependentsOnly(t *testing.T) {
	var mu sync.Mutex
	started := map[string]bool{}
	h := parallelHarness(t, func(p string) error {
		mu.Lock()
		started[p] = true
		mu.Unlock()
		if p == "a.org" {
			return errors.New("compiler exploded")
		}
		return nil
	})
	if code := h.run(t, "--parallel", "3", "--recipes", "a.org b.org c.org app.org", "--max-versions", "1"); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if got := h.failuresFile(t); got != "a.org 2.0 build\napp.org latest dependency\n" {
		t.Fatalf("failures.txt = %q", got)
	}
	if !started["b.org"] || !started["c.org"] || started["app.org"] {
		t.Fatalf("started = %v", started)
	}
	if d := h.detailFile(t); !strings.Contains(d, "not attempted: a.org did not succeed") {
		t.Fatalf("detail = %q", d)
	}
	if !strings.Contains(h.out.String(), "1 of 4") && !strings.Contains(h.out.String(), "fail") {
		t.Fatalf("summary missing:\n%s", h.out.String())
	}
}

func TestFactoryParallelPanicIsAFailure(t *testing.T) {
	h := parallelHarness(t, func(p string) error {
		if p == "c.org" {
			panic("boom")
		}
		return nil
	})
	if code := h.run(t, "--parallel", "4", "--recipes", "a.org c.org", "--max-versions", "1"); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if got := h.failuresFile(t); got != "c.org latest panic\n" {
		t.Fatalf("failures.txt = %q", got)
	}
}

func TestFactoryParallelFlagRefusesNegative(t *testing.T) {
	h := newFactoryHarness(t)
	if code := h.run(t, "--parallel", "-1", "--recipes", "a.org"); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
}

func TestFactoryParallelUnreadProjectsAreOrderedNotSkipped(t *testing.T) {
	// --no-closure: nothing was read, so each project only follows the one
	// before it. One failure must not stop the rest.
	for _, par := range []string{"1", "4"} {
		h := parallelHarness(t, func(p string) error {
			if p == "a.org" {
				return errors.New("compiler exploded")
			}
			return nil
		})
		if code := h.run(t, "--parallel", par, "--no-closure", "--recipes", "a.org b.org c.org", "--max-versions", "1"); code != 0 {
			t.Fatalf("parallel %s: code = %d", par, code)
		}
		if got := h.failuresFile(t); got != "a.org 2.0 build\n" {
			t.Fatalf("parallel %s: failures.txt = %q", par, got)
		}
		if got := strings.Join(h.built, " "); got != "b.org@=2.0 c.org@=2.0" {
			t.Fatalf("parallel %s: built = %q", par, got)
		}
	}
}

func TestFactoryParallelOneNeverSkips(t *testing.T) {
	h := parallelHarness(t, func(p string) error {
		if p == "a.org" {
			return errors.New("compiler exploded")
		}
		return nil
	})
	if code := h.run(t, "--parallel", "1", "--recipes", "a.org b.org c.org app.org", "--max-versions", "1"); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if got := h.failuresFile(t); got != "a.org 2.0 build\n" {
		t.Fatalf("failures.txt = %q (app.org must still be attempted, as the sequential factory did)", got)
	}
}
