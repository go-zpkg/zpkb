package build

import (
	"strings"
	"testing"
)

// The constraint of a build dependency is the recipe's own, not the tail of a
// rendered spec: depSpec writes a bare number and `=X` as `project@X`, and the
// tail of that is "@1", which nothing satisfies.
func TestEvalToolConstraintsAtKeepsTheRecipesOwnConstraint(t *testing.T) {
	buildDeps := map[string]any{
		"ninja-build.org": 1,
		"cmake.org":       ">=3<3.29",
		"gnu.org/m4":      "=1.4.19",
	}
	runtime := map[string]any{"zlib.net": "^1"}
	got := EvalToolConstraintsAt("x.org", runtime, buildDeps, lin(), "1.0")
	for p, want := range map[string]string{
		"ninja-build.org": "1",
		"cmake.org":       ">=3<3.29",
		"gnu.org/m4":      "=1.4.19", // the recipe's own: the toolchain's m4 is replaced
	} {
		if got[p] != want {
			t.Errorf("%s: constraint %q, want %q", p, got[p], want)
		}
	}
	if _, ok := got["zlib.net"]; ok {
		t.Errorf("a runtime dependency is not a tool dependency: %v", got)
	}
	if got["gnu.org/gawk"] != ToolchainGawk || got["gnu.org/make"] != "" {
		t.Errorf("the toolchain members the recipe does not name: gawk %q make %q", got["gnu.org/gawk"], got["gnu.org/make"])
	}
	// A project the recipe names at runtime replaces the toolchain's entry too.
	if _, ok := EvalToolConstraintsAt("x.org", map[string]any{"gnu.org/make": "4"}, nil, lin(), "1.0")["gnu.org/make"]; ok {
		t.Error("a recipe naming a toolchain project at runtime must replace it")
	}
	// The rendered form is the same set, so the two cannot drift.
	if specs := EvalToolDepsAt("x.org", runtime, buildDeps, lin(), "1.0"); len(specs) != len(got) {
		t.Errorf("%d specs for %d constraints", len(specs), len(got))
	}
}

// Slicing the project off a toolchain spec is exact only while no member is
// written with `@` or `=`.
func TestBaseToolchainIsWrittenInOperatorForm(t *testing.T) {
	for _, s := range BaseToolchain() {
		if rest := s[len(SpecProject(s)):]; strings.ContainsAny(rest, "@=") {
			t.Errorf("%q: the constraint %q would not survive the slice", s, rest)
		}
	}
}
