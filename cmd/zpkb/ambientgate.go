package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/go-zpkg/zpkb/buildscript"
)

// refusalAmbientMissing is the stable code of the refusal below; it is
// documented in docs/refusal-codes.md and a script may match on it.
const refusalAmbientMissing = "FACTORY-AMBIENT-MISSING"

// ⛔ A SEED PASS MUST BUILD EVERY PROJECT ITS WRAPPER HANDS TO EVERY BUILD.
// Under --libc=zpkx the wrapper (buildscript.ZpkxAmbientProjects) injects the
// C library, the kernel headers, binutils and the C++ runtime into each linux
// build's environment, and takes them from the bootstrap dist when the run did
// not build them. Seed pass 1z (2026-12-04) listed 26 recipes without
// libcxx.llvm.org: every C++ product (clang, ncurses++, libasprintf) linked
// libc++/libc++abi/libunwind from the bootstrap dist, pass 1 neither rebuilt nor
// published them and no product declared them, and pass 2 died on
// `no libcxx.llvm.org for linux/x86-64`, a day later and hours into the run. The
// rule lived in go-zpkg/packages seed/order.txt as prose; this is the refusal.

// checkAmbientPresent returns the refusal, or nil. list is the run's project
// list; have is what an earlier chunk of the same stage already holds.
func checkAmbientPresent(list, have []string) error {
	var missing []string
	for _, p := range buildscript.ZpkxAmbientProjects() {
		if !slices.Contains(list, p) && !slices.Contains(have, p) {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s: a seed run under --libc=zpkx must build the projects its wrapper puts in every build's environment, and this list lacks %s. "+
		"Add %s to the recipe list, in order after llvm.org (and after gnu.org/glibc for the runtime), or the run links against copies from the bootstrap dist that no pass publishes. "+
		"See docs/refusal-codes.md",
		refusalAmbientMissing, strings.Join(missing, ", "), strings.Join(missing, ", "))
}

// ambientGateApplies says whether the gate is in force: a linux build under
// --libc=zpkx that is a seed run — a seed ledger, --bootstrap, or the operator
// asking with --require-ambient — and that really builds (a mirror copies, a
// test-only run builds nothing).
func ambientGateApplies(libc, platform string, seedLedger, bootstrap, require, mirror, testOnly bool) bool {
	return libc == "zpkx" && platform == "linux" && !mirror && !testOnly &&
		(seedLedger || bootstrap || require)
}

// stageHas lists the projects a stage plan already carries.
func stageHas(p *stagePlan) []string {
	if p == nil {
		return nil
	}
	var out []string
	for _, e := range p.Artifacts {
		out = append(out, e.Project)
	}
	return out
}
