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

// ⛔ Plan.Toolchain is what the WRAPPER links, not what the recipe declares
// (go-zpkg/zpkb#620 review): a recipe naming only zlib still gets glibc and the
// C++ runtime from the wrapper.
func TestPlanRecordsTheToolchainTheWrapperActuallyUses(t *testing.T) {
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	recipe := &pantry.Recipe{
		Distributable: map[string]any{"url": "https://x/v{{version.raw}}.tar.gz", "strip-components": 1},
		Build:         map[string]any{"script": []any{"make install"}},
	}
	cases := []struct {
		name   string
		mode   string
		libcxx bool
		want   []string
	}{
		{"zpkx with libcxx", "zpkx", true, []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		{"zpkx without libcxx", "zpkx", false, append([]string{"gnu.org/glibc"}, buildscript.LibstdcxxFallbackProjects()...)},
		{"host libc", "", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tenv(t)
			if c.libcxx {
				dir := filepath.Join(os.Getenv("ZPKG_DIR"), "libcxx.llvm.org", "v19.1.0-aaaaaaaaaaaaaaaa")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			r := okRunner("app.example", tgt)
			r.LibcMode = c.mode
			p, err := r.Plan(recipe, "app.example", "*", tgt)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(p.Toolchain, c.want) {
				t.Fatalf("Plan.Toolchain = %v, want %v", p.Toolchain, c.want)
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
