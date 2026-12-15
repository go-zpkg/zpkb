package build

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

// ⛔ Result.Toolchain is read AFTER the build script, and is what the WRAPPER links, not what the recipe declares
// (go-zpkg/zpkb#620 review): a recipe naming only zlib still gets glibc and the
// C++ runtime from the wrapper.
func TestResultRecordsTheToolchainTheWrapperActuallyUsed(t *testing.T) {
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	recipe := &pantry.Recipe{
		Distributable: map[string]any{"url": "https://x/v{{version.raw}}.tar.gz", "strip-components": 1},
		Build:         map[string]any{"script": []any{"make install"}},
	}
	cases := []struct {
		name   string
		mode   string
		libcxx bool // in the store at Plan time
		during bool // installed by the build script itself (the first zpkx eval)
		want   []string
	}{
		{"zpkx with libcxx", "zpkx", true, false, []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		{"zpkx without libcxx", "zpkx", false, false, append([]string{"gnu.org/glibc"}, buildscript.LibstdcxxFallbackProjects()...)},
		// ⛔ The store gains libcxx between Plan and the build: the wrapper links
		// libc++, so the record must say so (a plan-time read says libstdc++).
		{"zpkx libcxx installed by the build", "zpkx", false, true, []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		{"host libc", "", true, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tenv(t)
			libcxxDir := filepath.Join(os.Getenv("ZPKG_DIR"), "libcxx.llvm.org", "v19.1.0-aaaaaaaaaaaaaaaa")
			if c.libcxx {
				if err := os.MkdirAll(libcxxDir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			r := okRunner("app.example", tgt)
			r.LibcMode = c.mode
			if c.during {
				inner := r.Run
				r.Run = func(script string, env []string) error {
					if err := os.MkdirAll(libcxxDir, 0o755); err != nil {
						return err
					}
					return inner(script, env)
				}
			}
			p, err := r.Plan(recipe, "app.example", "*", tgt)
			if err != nil {
				t.Fatal(err)
			}
			res, err := r.BuildPlan(p, recipe, "app.example", tgt, tgt, "")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Toolchain, c.want) {
				t.Fatalf("Result.Toolchain = %v, want %v", res.Toolchain, c.want)
			}
			if len(p.BuildEnv) != 0 {
				t.Fatalf("BuildEnv holds the toolchain: %+v (declared deps only)", p.BuildEnv)
			}
		})
	}
}
