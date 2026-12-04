package main

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// schedRecorder is a fake task set: it records when each task started and
// finished, and how much of the budget was held at once.
type schedRecorder struct {
	mu       sync.Mutex
	started  map[string]int
	finished map[string]int
	tick     int
	held     int
	maxHeld  int
	running  int
	maxRun   int
	sleep    func(name string) time.Duration
	fail     map[string]error
	panics   map[string]bool
}

func newSchedRecorder() *schedRecorder {
	return &schedRecorder{started: map[string]int{}, finished: map[string]int{}}
}

func (r *schedRecorder) run(name string, jobs int) error {
	r.mu.Lock()
	r.tick++
	r.started[name] = r.tick
	r.held += jobs
	r.running++
	r.maxHeld = max(r.maxHeld, r.held)
	r.maxRun = max(r.maxRun, r.running)
	r.mu.Unlock()
	if r.sleep != nil {
		time.Sleep(r.sleep(name))
	}
	r.mu.Lock()
	r.tick++
	r.finished[name] = r.tick
	r.held -= jobs
	r.running--
	r.mu.Unlock()
	if r.panics[name] {
		panic("boom " + name)
	}
	return r.fail[name]
}

func names(nodes []schedNode) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.Name)
	}
	return out
}

// diamond: a -> (b, c) -> d, plus an independent chain x -> y -> z.
func diamondNodes() []schedNode {
	return []schedNode{
		{Name: "a"},
		{Name: "b", Deps: []string{"a"}},
		{Name: "c", Deps: []string{"a"}},
		{Name: "d", Deps: []string{"b", "c"}},
		{Name: "x"},
		{Name: "y", Deps: []string{"x"}},
		{Name: "z", Deps: []string{"y"}},
	}
}

func TestSchedRespectsDependencies(t *testing.T) {
	r := newSchedRecorder()
	r.sleep = func(string) time.Duration { return 3 * time.Millisecond }
	nodes := diamondNodes()
	var done []schedOutcome
	err := runSchedT(t, nodes, schedOptions{Parallel: 4, Budget: 8}, schedHooks{
		Run:  r.run,
		Done: func(o schedOutcome) { done = append(done, o) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		for _, d := range n.Deps {
			if r.finished[d] >= r.started[n.Name] {
				t.Errorf("%s started (tick %d) before its dependency %s finished (tick %d)", n.Name, r.started[n.Name], d, r.finished[d])
			}
		}
	}
	if len(done) != len(nodes) {
		t.Fatalf("Done called %d times, want %d", len(done), len(nodes))
	}
	for _, o := range done {
		if o.Err != nil || o.Skipped || o.Panicked || o.Jobs < 1 {
			t.Errorf("outcome %+v: want a clean run with a share", o)
		}
	}
	if r.maxRun < 2 {
		t.Errorf("independent nodes never overlapped (max %d running)", r.maxRun)
	}
}

func TestSchedFailureSkipsDependentsOnly(t *testing.T) {
	r := newSchedRecorder()
	r.fail = map[string]error{"b": errors.New("b broke")}
	nodes := diamondNodes()
	got := map[string]schedOutcome{}
	var order []string
	err := runSchedT(t, nodes, schedOptions{Parallel: 4, Budget: 4}, schedHooks{
		Run: r.run,
		Done: func(o schedOutcome) {
			got[o.Name] = o
			order = append(order, o.Name)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := got["b"]; o.Err == nil || o.Skipped {
		t.Errorf("b: %+v, want a failure that ran", o)
	}
	for name, blocker := range map[string]string{"d": "b"} {
		o := got[name]
		if !o.Skipped || o.Blocker != blocker || o.Err == nil || o.Jobs != 0 {
			t.Errorf("%s: %+v, want skipped by %s", name, o, blocker)
		}
		if _, ran := r.started[name]; ran {
			t.Errorf("%s ran although its dependency failed", name)
		}
	}
	for _, name := range []string{"a", "c", "x", "y", "z"} {
		if o := got[name]; o.Err != nil || o.Skipped {
			t.Errorf("%s: %+v, want it unaffected", name, o)
		}
	}
	if !slices.Equal(order, names(nodes)) {
		t.Errorf("Done order %v, want the input order %v", order, names(nodes))
	}
}

func TestSchedSkipIsTransitive(t *testing.T) {
	r := newSchedRecorder()
	r.fail = map[string]error{"x": errors.New("x broke")}
	got := map[string]schedOutcome{}
	err := runSchedT(t, diamondNodes(), schedOptions{Parallel: 2, Budget: 2}, schedHooks{
		Run:  r.run,
		Done: func(o schedOutcome) { got[o.Name] = o },
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := got["y"]; !o.Skipped || o.Blocker != "x" {
		t.Errorf("y: %+v, want skipped by x", o)
	}
	if o := got["z"]; !o.Skipped || o.Blocker != "y" {
		t.Errorf("z: %+v, want skipped by y (a skipped node blocks its dependents too)", o)
	}
	if !strings.Contains(got["z"].Err.Error(), "y") {
		t.Errorf("z error %q does not name y", got["z"].Err)
	}
}

func TestSchedSkipWhileOtherDependencyStillRuns(t *testing.T) {
	// m waits for f (fails at once) and s (slow): m is skipped without waiting
	// for s, and s finishing afterwards must not revive it.
	slow := make(chan struct{})
	nodes := []schedNode{{Name: "f"}, {Name: "s"}, {Name: "m", Deps: []string{"f", "s"}}}
	var ranM atomic.Bool
	got := map[string]schedOutcome{}
	err := runSchedT(t, nodes, schedOptions{Parallel: 2, Budget: 2}, schedHooks{
		Run: func(name string, _ int) error {
			switch name {
			case "f":
				defer close(slow)
				return errors.New("f broke")
			case "s":
				<-slow
			case "m":
				ranM.Store(true)
			}
			return nil
		},
		Done: func(o schedOutcome) { got[o.Name] = o },
	})
	if err != nil {
		t.Fatal(err)
	}
	if ranM.Load() || !got["m"].Skipped || got["m"].Blocker != "f" {
		t.Errorf("m: %+v ran=%v, want skipped by f", got["m"], ranM.Load())
	}
}

func TestSchedBudgetAndParallelNeverExceeded(t *testing.T) {
	var nodes []schedNode
	for i := range 20 {
		nodes = append(nodes, schedNode{Name: fmt.Sprintf("n%02d", i)})
	}
	for _, c := range []struct{ parallel, budget int }{{4, 8}, {4, 3}, {3, 24}, {8, 5}, {1, 7}, {5, 1}} {
		r := newSchedRecorder()
		r.sleep = func(string) time.Duration { return 2 * time.Millisecond }
		if err := runSchedT(t, nodes, schedOptions{Parallel: c.parallel, Budget: c.budget}, schedHooks{Run: r.run}); err != nil {
			t.Fatal(err)
		}
		if r.maxHeld > c.budget {
			t.Errorf("parallel %d budget %d: %d jobs held at once", c.parallel, c.budget, r.maxHeld)
		}
		if r.maxRun > c.parallel {
			t.Errorf("parallel %d budget %d: %d nodes at once", c.parallel, c.budget, r.maxRun)
		}
		if r.maxRun != min(c.parallel, c.budget) {
			t.Errorf("parallel %d budget %d: peak %d nodes, want %d (every slot used)", c.parallel, c.budget, r.maxRun, min(c.parallel, c.budget))
		}
	}
}

func TestSchedLoneNodeGetsTheWholeBudget(t *testing.T) {
	var jobs int
	nodes := []schedNode{{Name: "llvm"}}
	err := runSchedT(t, nodes, schedOptions{Parallel: 4, Budget: 24}, schedHooks{
		Run: func(_ string, j int) error { jobs = j; return nil },
	})
	if err != nil || jobs != 24 {
		t.Fatalf("err %v, jobs %d, want 24", err, jobs)
	}
}

func TestSchedReplayOrderIsDeterministic(t *testing.T) {
	// The first node is the slowest, so they finish in reverse.
	var nodes []schedNode
	for i := range 6 {
		nodes = append(nodes, schedNode{Name: fmt.Sprintf("n%d", i)})
	}
	r := newSchedRecorder()
	r.sleep = func(name string) time.Duration {
		return time.Duration(6-int(name[1]-'0')) * 4 * time.Millisecond
	}
	var events []string
	err := runSchedT(t, nodes, schedOptions{Parallel: 6, Budget: 6}, schedHooks{
		Run:  r.run,
		Turn: func(name string) { events = append(events, "turn:"+name) },
		Done: func(o schedOutcome) { events = append(events, "done:"+o.Name) },
	})
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, n := range nodes {
		want = append(want, "turn:"+n.Name, "done:"+n.Name)
	}
	if !slices.Equal(events, want) {
		t.Errorf("events\n  %v\nwant\n  %v", events, want)
	}
	// And they really did finish out of order, or this proves nothing.
	if r.finished["n5"] > r.finished["n0"] {
		t.Errorf("n5 finished after n0 (ticks %d, %d): the test did not reverse them", r.finished["n5"], r.finished["n0"])
	}
}

// One at a time is the sequential factory: a panic crashes the run with the
// stack of the build, it is not turned into a failure line.
func TestSchedPanicAtParallelOneCrashesWithItsStack(t *testing.T) {
	r := newSchedRecorder()
	r.panics = map[string]bool{"b": true}
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "boom b") || !strings.Contains(msg, "stack of the build") || !strings.Contains(msg, "goroutine") {
			t.Fatalf("recovered %q, want the panic and the stack of the build", msg)
		}
	}()
	_ = runSched(diamondNodes(), schedOptions{Parallel: 1, Budget: 1}, schedHooks{Run: r.run})
	t.Fatal("runSched returned: the panic was swallowed")
}

func TestSchedPanicIsAFailureOfThatNode(t *testing.T) {
	r := newSchedRecorder()
	r.panics = map[string]bool{"b": true}
	got := map[string]schedOutcome{}
	err := runSchedT(t, diamondNodes(), schedOptions{Parallel: 4, Budget: 4}, schedHooks{
		Run:  r.run,
		Done: func(o schedOutcome) { got[o.Name] = o },
	})
	if err != nil {
		t.Fatal(err)
	}
	if o := got["b"]; !o.Panicked || o.Err == nil || !strings.Contains(o.Err.Error(), "boom b") {
		t.Errorf("b: %+v, want a recovered panic", o)
	}
	if o := got["d"]; !o.Skipped || o.Blocker != "b" {
		t.Errorf("d: %+v, want skipped by the panicking b", o)
	}
	if o := got["c"]; o.Err != nil {
		t.Errorf("c: %+v, want it unaffected", o)
	}
}

func TestSchedRefusesBadGraphs(t *testing.T) {
	for name, c := range map[string]struct {
		nodes []schedNode
		want  string
	}{
		"duplicate": {[]schedNode{{Name: "a"}, {Name: "a"}}, "declared twice"},
		"unknown":   {[]schedNode{{Name: "a", Deps: []string{"ghost"}}}, `"ghost", which is not a node`},
		"cycle":     {[]schedNode{{Name: "a", Deps: []string{"b"}}, {Name: "b", Deps: []string{"a"}}}, "cycle"},
		"self":      {[]schedNode{{Name: "a", Deps: []string{"a"}}}, "cycle"},
	} {
		var ran atomic.Int32
		err := runSchedT(t, c.nodes, schedOptions{Parallel: 2, Budget: 2}, schedHooks{
			Run: func(string, int) error { ran.Add(1); return nil },
		})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one containing %q", name, err, c.want)
		}
		if ran.Load() != 0 {
			t.Errorf("%s: %d node(s) ran although the graph was refused", name, ran.Load())
		}
	}
}

func TestSchedEmptyAndOptionalHooks(t *testing.T) {
	if err := runSchedT(t, nil, schedOptions{}, schedHooks{}); err != nil {
		t.Fatal(err)
	}
	var ran atomic.Int32
	err := runSchedT(t, []schedNode{{Name: "a"}, {Name: "b", Deps: []string{"a"}}}, schedOptions{}, schedHooks{
		Run: func(string, int) error { ran.Add(1); return nil },
	})
	if err != nil || ran.Load() != 2 {
		t.Fatalf("err %v, ran %d, want both nodes with no Turn/Done and zero options", err, ran.Load())
	}
}

func TestShareFor(t *testing.T) {
	for _, c := range []struct{ budget, free, parallel, running, ready, want int }{
		{24, 24, 4, 0, 1, 24}, // alone: the whole machine
		{24, 24, 4, 0, 3, 8},  // three ready: a third each
		{24, 16, 4, 1, 2, 8},  // one running, two ready
		{24, 24, 4, 0, 9, 6},  // capped by parallel
		{24, 5, 4, 3, 1, 5},   // never more than free
		{3, 3, 4, 0, 4, 1},    // never less than one
		{7, 7, 4, 0, 2, 3},    // floor
	} {
		if got := shareFor(c.budget, c.free, c.parallel, c.running, c.ready); got != c.want {
			t.Errorf("shareFor%+v = %d, want %d", c, got, c.want)
		}
	}
}

func TestFactoryParallelAndBudget(t *testing.T) {
	for _, c := range []struct{ requested, want int }{
		{0, 1}, {1, 1}, {7, 7},
	} {
		if got := factoryParallel(c.requested); got != c.want {
			t.Errorf("factoryParallel(%d) = %d, want %d", c.requested, got, c.want)
		}
	}
	if got := factoryBudget(6); got != 6 {
		t.Errorf("factoryBudget(6) = %d", got)
	}
	if got := factoryBudget(0); got != runtime.NumCPU() {
		t.Errorf("factoryBudget(0) = %d, want one per CPU (%d)", got, runtime.NumCPU())
	}
}

// synthetic is 12 packages shaped like a seed closure: a long chain (toolchain),
// a diamond, and independent leaves. Each sleeps the same time.
func syntheticNodes() []schedNode {
	return []schedNode{
		{Name: "m4"},
		{Name: "autoconf", Deps: []string{"m4"}},
		{Name: "automake", Deps: []string{"autoconf"}},
		{Name: "zlib"},
		{Name: "xz"},
		{Name: "libA", Deps: []string{"zlib"}},
		{Name: "libB", Deps: []string{"zlib"}},
		{Name: "app", Deps: []string{"libA", "libB", "xz"}},
		{Name: "perl"},
		{Name: "python", Deps: []string{"zlib", "xz"}},
		{Name: "tool1", Deps: []string{"automake"}},
		{Name: "tool2", Deps: []string{"perl"}},
	}
}

func runSynthetic(t testing.TB, parallel int, each time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	err := runSchedT(t, syntheticNodes(), schedOptions{Parallel: parallel, Budget: 8}, schedHooks{
		Run: func(string, int) error { time.Sleep(each); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return time.Since(start)
}

// TestSchedSpeedup measures parallel=1 against parallel=4 on the synthetic
// graph with sleeping tasks. The critical path is 4 tasks of 12, so the ideal
// speedup at 4 is 12/4 = 3x; the assertion is far below that, because a loaded
// CI machine must not turn a sound scheduler into a red test.
func TestSchedSpeedup(t *testing.T) {
	const each = 20 * time.Millisecond
	var seq, par time.Duration
	for range 3 { // interleaved rounds, best of each
		s, p := runSynthetic(t, 1, each), runSynthetic(t, 4, each)
		if seq == 0 || s < seq {
			seq = s
		}
		if par == 0 || p < par {
			par = p
		}
	}
	t.Logf("12 packages x %v: parallel=1 %v, parallel=4 %v, speedup %.2fx (ideal 3.00x)", each, seq, par, float64(seq)/float64(par))
	if float64(seq)/float64(par) < 1.8 {
		t.Errorf("speedup %.2fx, want at least 1.8x", float64(seq)/float64(par))
	}
}

func BenchmarkSchedSynthetic(b *testing.B) {
	for _, p := range []int{1, 2, 4} {
		b.Run(fmt.Sprintf("parallel=%d", p), func(b *testing.B) {
			for range b.N {
				runSynthetic(b, p, 5*time.Millisecond)
			}
		})
	}
}

// runSchedT is runSched under a deadline: a scheduler that stops making
// progress is a failed test, not a hung one.
func runSchedT(t testing.TB, nodes []schedNode, opt schedOptions, h schedHooks) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runSched(nodes, opt, h) }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler made no progress for 10s")
		return nil
	}
}

func TestSchedAfterOrdersButNeverSkips(t *testing.T) {
	// b only follows a; c needs a; d needs c (so is skipped with it); e both
	// follows and needs a (a dependency wins).
	nodes := []schedNode{
		{Name: "a"},
		{Name: "b", After: []string{"a"}},
		{Name: "c", Deps: []string{"a"}},
		{Name: "d", Deps: []string{"c"}},
		{Name: "e", Deps: []string{"a"}, After: []string{"a"}},
	}
	var mu sync.Mutex
	var ran []string
	got := map[string]schedOutcome{}
	err := runSchedT(t, nodes, schedOptions{Parallel: 4, Budget: 4}, schedHooks{
		Run: func(name string, _ int) error {
			mu.Lock()
			ran = append(ran, name)
			mu.Unlock()
			if name == "a" {
				time.Sleep(20 * time.Millisecond)
				return errors.New("a failed")
			}
			return nil
		},
		Done: func(o schedOutcome) { got[o.Name] = o },
	})
	if err != nil {
		t.Fatal(err)
	}
	if ran[0] != "a" || !slices.Contains(ran, "b") || slices.Contains(ran, "c") || slices.Contains(ran, "e") {
		t.Fatalf("ran = %v", ran)
	}
	if got["b"].Skipped || got["b"].Err != nil {
		t.Fatalf("b = %+v", got["b"])
	}
	if !got["c"].Skipped || !got["d"].Skipped || !got["e"].Skipped || got["e"].Blocker != "a" {
		t.Fatalf("c=%+v d=%+v e=%+v", got["c"], got["d"], got["e"])
	}
}
