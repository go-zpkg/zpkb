package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

// realPlan returns the Plan of a recipe declaring ONLY zlib, planned by the real
// Runner.Plan under --libc=zpkx, with or without a libcxx in the store. No field
// of it is written by the test: the audit and the writer see what the build sees.
func realPlan(t *testing.T, withLibcxx bool) (build.Plan, string) {
	t.Helper()
	store := filepath.Join(t.TempDir(), "pkgx")
	t.Setenv("ZPKG_DIR", store)
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("ZPKG_RECIPE_DIR", "")
	t.Setenv("ZPKG_RECIPES_PATH", "")
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	zlib := artifact.StoreBuildPrefix(store, "zlib.net", artifact.Ver{Raw: "1.3.1"}, "zzzzzzzzzzzzzzzz")
	if err := os.MkdirAll(zlib, 0o755); err != nil {
		t.Fatal(err)
	}
	if withLibcxx {
		if err := os.MkdirAll(artifact.StoreBuildPrefix(store, "libcxx.llvm.org", artifact.Ver{Raw: "19.1.0"}, "cccccccccccccccc"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &build.Runner{
		PickVersion:    func(string, string) (string, error) { return "1.2.3", nil },
		ResolveVersion: func(any, string) (string, string, error) { return "1.2.3", "v1.2.3", nil },
		ResolveDep:     func(string, string) (string, error) { return "1.3.1", nil },
		Fetch:          func(string, string, int) (string, error) { return "", nil },
		FetchGit:       func(string, string, string) (string, error) { return "", nil },
		FetchFile:      func(string, string) (string, error) { return "", nil },
		ZpkxBin:        "/pkgx/bin/pkgx", BashPath: "/bin/bash",
		LibcMode: "zpkx",
	}
	recipe := &pantry.Recipe{
		Distributable: map[string]any{"url": "https://x/v{{version.raw}}.tar.gz", "strip-components": 1},
		Dependencies:  map[string]any{"zlib.net": "*"},
		Build:         map[string]any{"script": []any{"make install"}},
	}
	p, err := r.Plan(recipe, "app.example", "*", tgt)
	if err != nil {
		t.Fatal(err)
	}
	return p, store
}

// ⛔ The reviewer's repro (go-zpkg/zpkb#620): BuildEnv = [zlib.net] and an ELF that
// needs libc.so.6. The wrapper put glibc in that build, so the audit is clean and
// the writer declares it; nothing is added to BuildEnv by hand.
func TestRealPlanToolchainCoversLibcAndLibcxxNotDeclaredByTheRecipe(t *testing.T) {
	p, store := realPlan(t, true)
	if len(p.BuildEnv) != 1 || p.BuildEnv[0].Project != "zlib.net" {
		t.Fatalf("BuildEnv = %+v, want only the declared zlib.net", p.BuildEnv)
	}
	if !slices.Equal(p.Toolchain, []string{"gnu.org/glibc", "libcxx.llvm.org"}) {
		t.Fatalf("Toolchain = %v", p.Toolchain)
	}
	install := t.TempDir()
	writeELFNeeded(t, filepath.Join(install, "bin", "x"), "libc.so.6", "libc++.so.1")
	if got := auditNeededFor(install, store, "app.example", p.BuildEnv, p.Toolchain, nil, nil); len(got) != 0 {
		t.Fatalf("audit of a toolchain-linked ELF: %q", got)
	}
	got, err := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6", "libc++.so.1")})), p.Toolchain)
	if err != nil {
		t.Fatal(err)
	}
	if rd := artifact.ParseRuntimeDeps(got[artifact.RuntimeDepsAnnotation]); !slices.Equal(rd, []string{"gnu.org/glibc", "libcxx.llvm.org"}) {
		t.Errorf("declared = %v", rd)
	}
}

// With no libcxx in the store the wrapper links libstdc++/libgcc_s: the Plan says
// so, the audit accepts them and the writer declares them.
func TestRealPlanToolchainFallsBackToLibstdcxxWithoutLibcxx(t *testing.T) {
	p, store := realPlan(t, false)
	want := append([]string{"gnu.org/glibc"}, buildscript.LibstdcxxFallbackProjects()...)
	if !slices.Equal(p.Toolchain, want) {
		t.Fatalf("Toolchain = %v, want %v", p.Toolchain, want)
	}
	install := t.TempDir()
	writeELFNeeded(t, filepath.Join(install, "bin", "x"), "libc.so.6", "libstdc++.so.6", "libgcc_s.so.1")
	if got := auditNeededFor(install, store, "app.example", p.BuildEnv, p.Toolchain, nil, nil); len(got) != 0 {
		t.Fatalf("audit under the fallback: %q", got)
	}
	// And libc++ is NOT covered when the build never had it.
	writeELFNeeded(t, filepath.Join(install, "bin", "y"), "libc++.so.1")
	if got := auditNeededFor(install, store, "app.example", p.BuildEnv, p.Toolchain, nil, nil); len(got) != 1 {
		t.Fatalf("libc++ without a libcxx in the build must be refused: %q", got)
	}
}
