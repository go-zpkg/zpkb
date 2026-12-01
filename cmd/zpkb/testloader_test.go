package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/recipefile"
	"github.com/go-zpkg/zpkb/target"
)

// runTestScript runs a recipe's test through runRecipeTest with the factory's
// wiring (Built, ResolveDep) and returns the script it generated.
func runTestScript(t *testing.T, recipe string, built map[string]string, resolve func(string, string) (string, error)) string {
	t.Helper()
	testTestbed(t)
	p := writeTestRecipe(t, recipe)
	rec, err := recipefile.LoadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := target.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	var script string
	var out, errOut bytes.Buffer
	state, err := runRecipeTest(testRequest{
		Recipe: rec, RecipeDir: filepath.Dir(p), Project: "proj.org", Version: "1.2.3", Target: tgt,
		Built: built, ResolveDep: resolve,
		Run: func(path string, _ []string) error {
			b, rerr := os.ReadFile(path)
			script = string(b)
			return rerr
		},
	}, &out, &errOut)
	if state != testPassed {
		t.Fatalf("state=%v err=%v stderr=%s", state, err, errOut.String())
	}
	return script
}

// The test environment is composed from a registry, and a dependency built
// earlier in the SAME run is in none: perl's `bin/perl: error while loading
// shared libraries: libcrypt.so.1` with libxcrypt built minutes before (seed
// pass 1f). The build appends its dependencies' lib directories to
// LD_LIBRARY_PATH; the test must do the same, by the hash of the build THIS run
// made.
func TestTestEnvironmentGetsTheBuildsLoaderPath(t *testing.T) {
	const recipe = "versions:\n  - 1.2.3\nbuild: make\ndependencies:\n  libx.org: 2\ntest: proj --version\n"
	v := artifact.Ver{Raw: "2.0.0"}
	built := map[string]string{build.BuiltKey("libx.org", "2.0.0"): "hbuiltinthisrun"}
	script := runTestScript(t, recipe, built, func(string, string) (string, error) { return "2.0.0", nil })

	prefix := artifact.StoreBuildPrefix(os.Getenv("ZPKG_DIR"), "libx.org", v, "hbuiltinthisrun")
	want := `export LD_LIBRARY_PATH="${LD_LIBRARY_PATH:+$LD_LIBRARY_PATH:}` + prefix + "/lib:" + prefix + "/lib64\""
	if !strings.Contains(script, want) {
		t.Errorf("the test script lacks the dependency's loader path\nwant: %s\n%s", want, script)
	}
}

// A test dependency's prefix is on the loader path too: it is a tool the test
// RUNS, and the closure composed by the registry may not hold what was built here.
func TestTestEnvironmentLoaderPathCoversTestDependencies(t *testing.T) {
	const recipe = "versions:\n  - 1.2.3\nbuild: make\ntest:\n  dependencies:\n    tool.org: 1\n  script: proj --version\n"
	built := map[string]string{build.BuiltKey("tool.org", "1.0.0"): "htool"}
	script := runTestScript(t, recipe, built, func(string, string) (string, error) { return "1.0.0", nil })
	prefix := artifact.StoreBuildPrefix(os.Getenv("ZPKG_DIR"), "tool.org", artifact.Ver{Raw: "1.0.0"}, "htool")
	if !strings.Contains(script, prefix+"/lib:"+prefix+"/lib64") {
		t.Errorf("a test dependency is not on the loader path:\n%s", script)
	}
}

// A standalone `zpkb test` (no resolver) adds nothing and resolves nothing.
func TestTestEnvironmentWithoutAResolverAddsNoLoaderPath(t *testing.T) {
	script := runTestScript(t, "versions:\n  - 1.2.3\nbuild: make\ndependencies:\n  libx.org: 2\ntest: proj --version\n", nil, nil)
	if strings.Contains(script, "LD_LIBRARY_PATH=\"${LD_LIBRARY_PATH:+$LD_LIBRARY_PATH:}") {
		t.Errorf("loader path added with no resolver:\n%s", script)
	}
}

// A dependency that cannot be resolved costs the extra directories, not the
// test: it still runs, without a loader path, and says why on stderr.
func TestTestEnvironmentResolutionFailureWarnsAndKeepsTheTest(t *testing.T) {
	testTestbed(t)
	p := writeTestRecipe(t, "versions:\n  - 1.2.3\nbuild: make\ndependencies:\n  libx.org: 2\ntest: proj --version\n")
	rec, err := recipefile.LoadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := target.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	var script string
	var out, errOut bytes.Buffer
	state, err := runRecipeTest(testRequest{
		Recipe: rec, RecipeDir: filepath.Dir(p), Project: "proj.org", Version: "1.2.3", Target: tgt,
		ResolveDep: func(string, string) (string, error) { return "", os.ErrNotExist },
		Run: func(path string, _ []string) error {
			b, rerr := os.ReadFile(path)
			script = string(b)
			return rerr
		},
	}, &out, &errOut)
	if state != testPassed {
		t.Fatalf("state=%v err=%v: a resolution failure must not fail the test", state, err)
	}
	if !strings.Contains(errOut.String(), "loader path of the test dependencies") {
		t.Errorf("no warning on stderr: %q", errOut.String())
	}
	if strings.Contains(script, "LD_LIBRARY_PATH=\"${LD_LIBRARY_PATH:+$LD_LIBRARY_PATH:}") {
		t.Errorf("loader path added after a failed resolution:\n%s", script)
	}
}

// The {{deps.<project>.prefix}} of a test is resolved from the same source as its
// loader path. mpfr's test names {{deps.gnu.org/gmp.prefix}}; gmp was staged in
// the same run and is in no registry, so the registry-only resolution left the
// test NOT-RUN and publish-stage refused it (seed pass 1u). Here the registry
// seam fails, and only the run's resolver and Built map know the dependency.
func TestTestDepTokensComeFromTheStagedSetNotOnlyTheRegistries(t *testing.T) {
	prev := resolveTestDep
	resolveTestDep = func(string, string) (string, error) {
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { resolveTestDep = prev })

	const recipe = "versions:\n  - 1.2.3\nbuild: make\ndependencies:\n  libx.org: 2\ntest: cc -I{{deps.libx.org.prefix}}/include t.c\n"
	built := map[string]string{build.BuiltKey("libx.org", "2.0.0"): "hstaged"}
	script := runTestScript(t, recipe, built, func(string, string) (string, error) { return "2.0.0", nil })

	prefix := artifact.StoreBuildPrefix(os.Getenv("ZPKG_DIR"), "libx.org", artifact.Ver{Raw: "2.0.0"}, "hstaged")
	if !strings.Contains(script, "-I"+prefix+"/include") {
		t.Errorf("the staged dependency's prefix did not render:\n%s", script)
	}
}
