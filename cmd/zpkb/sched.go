package main

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"slices"
)

// A dependency-graph scheduler for `zpkb factory`.
//
// It knows nothing about packages: nodes, the nodes each one waits for, a run
// function, and a budget. That is what makes it testable with fake tasks.
//
// Semantics (the reference is golang.org/x/sync/semaphore's weighted budget,
// kept here as plain integers owned by ONE dispatcher goroutine, so there is no
// lock to get wrong):
//
//   - a node starts when every dependency finished WITHOUT error;
//   - at most Parallel nodes run at once, and the shares handed to the running
//     nodes never add up to more than Budget;
//   - a node whose dependency failed (or was itself skipped) is not run: it is
//     reported as skipped, naming the dependency, and its own dependents follow;
//   - a panic in a node is a failure of that node, not of the process;
//   - Done is called in the order of the input slice, on the dispatcher
//     goroutine, as soon as the node and every node before it are finished —
//     never interleaved, whatever order the nodes actually finished in;
//   - Turn is called, also in input order, when a node becomes the next to be
//     reported, so its output can go live instead of waiting for Done.

// schedNode is one unit of work and the names it waits for.
type schedNode struct {
	Name string
	// Deps are the nodes this one needs: it starts after they succeed and is
	// skipped, never run, when one of them fails or is skipped.
	Deps []string
	// After are nodes this one only follows: it starts after they have finished,
	// whatever became of them. A name in both lists is a dependency.
	After []string
}

// schedOutcome is what Done is told about a node.
type schedOutcome struct {
	Name string
	// Err is why the node failed or was skipped; nil = it ran and succeeded.
	Err error
	// Skipped means Run was never called: Blocker names the dependency that
	// failed or was skipped.
	Skipped bool
	Blocker string
	// Panicked means Err is a recovered panic.
	Panicked bool
	// Jobs is the share the node ran with (0 for a skipped node).
	Jobs int
}

// schedOptions bounds the run.
type schedOptions struct {
	// Parallel is the most nodes running at once; < 1 means 1.
	Parallel int
	// Budget is the total number of jobs (make -j) the running nodes share;
	// < 1 means 1.
	Budget int
}

// schedHooks is what the scheduler calls. Run is required.
type schedHooks struct {
	// Run executes one node with a share of the budget. It runs on its own
	// goroutine.
	Run func(name string, jobs int) error
	// Turn and Done are optional; both run on the dispatcher goroutine.
	Turn func(name string)
	Done func(o schedOutcome)
}

// checkSchedGraph refuses a graph the scheduler cannot run: a repeated name, a
// dependency nobody declares, or a cycle. It returns, per node index, the
// indexes of its dependencies.
func checkSchedGraph(nodes []schedNode) ([][]int, error) {
	idx := make(map[string]int, len(nodes))
	for i, n := range nodes {
		if _, dup := idx[n.Name]; dup {
			return nil, fmt.Errorf("sched: node %q is declared twice", n.Name)
		}
		idx[n.Name] = i
	}
	deps := make([][]int, len(nodes))
	for i, n := range nodes {
		for _, d := range slices.Concat(n.Deps, n.After) {
			j, ok := idx[d]
			if !ok {
				return nil, fmt.Errorf("sched: node %q waits for %q, which is not a node", n.Name, d)
			}
			if !slices.Contains(deps[i], j) {
				deps[i] = append(deps[i], j)
			}
		}
	}
	// Kahn's algorithm: whatever is left over sits on a cycle.
	indeg := make([]int, len(nodes))
	users := make([][]int, len(nodes))
	for i, ds := range deps {
		indeg[i] = len(ds)
		for _, j := range ds {
			users[j] = append(users[j], i)
		}
	}
	var queue []int
	for i, d := range indeg {
		if d == 0 {
			queue = append(queue, i)
		}
	}
	seen := 0
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		seen++
		for _, u := range users[i] {
			if indeg[u]--; indeg[u] == 0 {
				queue = append(queue, u)
			}
		}
	}
	if seen != len(nodes) {
		for i, d := range indeg {
			if d > 0 {
				return nil, fmt.Errorf("sched: dependency cycle through %q", nodes[i].Name)
			}
		}
	}
	return deps, nil
}

// shareFor is the part of the budget a node starting now takes: the budget split
// across the nodes that will be running together — those already running plus
// the ones ready to start, at most parallel — and never less than 1 nor more
// than what is free. A node that starts while nothing else is ready therefore
// gets the whole machine, which is what a long serial chain wants.
func shareFor(budget, free, parallel, running, ready int) int {
	n := max(1, min(parallel, running+ready))
	return min(max(1, budget/n), free)
}

type schedState int

const (
	schedWaiting schedState = iota
	schedRunning
	schedDone
)

type schedEnd struct {
	i    int
	err  error
	pnc  bool
	jobs int

	stack []byte // of the panic, when pnc
}

// runSched runs the graph and returns once every node has been reported. The
// error is for a graph it refused; a node's failure is reported through Done.
func runSched(nodes []schedNode, opt schedOptions, h schedHooks) error {
	deps, err := checkSchedGraph(nodes)
	if err != nil {
		return err
	}
	parallel, budget := max(1, opt.Parallel), max(1, opt.Budget)
	n := len(nodes)
	users := make([][]int, n)
	for i, ds := range deps {
		for _, j := range ds {
			users[j] = append(users[j], i)
		}
	}
	// hard[u] holds the dependencies of u whose failure skips it; the other
	// entries of deps[u] (After) only order it.
	hard := make([]map[int]bool, n)
	for u, nd := range nodes {
		hard[u] = map[int]bool{}
		for _, d := range nd.Deps {
			for _, j := range deps[u] {
				if nodes[j].Name == d {
					hard[u][j] = true
				}
			}
		}
	}
	state := make([]schedState, n)
	out := make([]schedOutcome, n)
	for i := range out {
		out[i].Name = nodes[i].Name
	}
	pending := make([]int, n) // dependencies not yet finished
	for i, ds := range deps {
		pending[i] = len(ds)
	}
	ends := make(chan schedEnd, n)
	free, running, reported := budget, 0, 0

	// finish marks a node terminal and settles its dependents: the ones whose
	// last dependency it was become ready, or are skipped when it failed.
	var finish func(i int)
	finish = func(i int) {
		state[i] = schedDone
		for _, u := range users[i] {
			if out[i].Err != nil && hard[u][i] && !out[u].Skipped {
				out[u].Skipped, out[u].Blocker = true, nodes[i].Name
				out[u].Err = fmt.Errorf("dependency %s did not succeed", nodes[i].Name)
				finish(u)
				continue
			}
			pending[u]--
		}
	}
	report := func() {
		for reported < n && state[reported] == schedDone {
			if h.Done != nil {
				h.Done(out[reported])
			}
			reported++
			if reported < n && h.Turn != nil {
				h.Turn(nodes[reported].Name)
			}
		}
	}
	if h.Turn != nil && n > 0 {
		h.Turn(nodes[0].Name)
	}
	for reported < n {
		ready := 0
		for i := range nodes {
			if state[i] == schedWaiting && pending[i] == 0 {
				ready++
			}
		}
		for i := range nodes {
			if state[i] != schedWaiting || pending[i] != 0 {
				continue
			}
			if running >= parallel || free < 1 {
				break
			}
			jobs := shareFor(budget, free, parallel, running, ready)
			ready--
			state[i] = schedRunning
			free -= jobs
			running++
			go func(i, jobs int) {
				e := schedEnd{i: i, jobs: jobs}
				defer func() {
					if r := recover(); r != nil {
						e.err, e.pnc, e.stack = fmt.Errorf("panic: %v", r), true, debug.Stack()
					}
					ends <- e
				}()
				e.err = h.Run(nodes[i].Name, jobs)
			}(i, jobs)
		}
		// Dispatching changes no node to done, and the graph is acyclic, so while
		// reported < n at least one node is running to wait for.
		e := <-ends
		if e.pnc && parallel == 1 {
			// One at a time is the sequential factory, where a panic crashes the
			// run with its stack: it is not turned into a failure line.
			panic(fmt.Sprintf("%v\n\nstack of the build that panicked:\n%s", e.err, e.stack))
		}
		running--
		free += e.jobs
		out[e.i].Err, out[e.i].Panicked, out[e.i].Jobs = e.err, e.pnc, e.jobs
		finish(e.i)
		report()
	}
	return nil
}

// factoryParallel is the number of packages built at once when --parallel is not
// given: one. The edges the scheduler knows are the declared dependencies and
// the toolchain every build environment holds; a tool installed with its own
// runtime closure is not modelled, so concurrency is opt-in.
func factoryParallel(requested int) int {
	if requested > 0 {
		return requested
	}
	return 1
}

// factoryBudget is the total number of jobs the run may use: --jobs, or one per
// CPU when it is 0, as Runner.concurrency reads it.
func factoryBudget(jobs int) int {
	if jobs > 0 {
		return jobs
	}
	return runtime.NumCPU()
}
