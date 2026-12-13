package hcl

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-zpkg/artifact"
)

// ZPKB_BENCH_RECIPES names a checkout of go-zpkg/recipes' projects directory;
// without it the benchmarks skip. They compare reading every recipe through
// artifact alone (no check) with ToYAML (the check, then artifact).
func benchRecipes(b *testing.B) (names []string, srcs [][]byte) {
	b.Helper()
	dir := os.Getenv("ZPKB_BENCH_RECIPES")
	if dir == "" {
		b.Skip("ZPKB_BENCH_RECIPES not set")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "package.hcl"))
	if err != nil || len(paths) == 0 {
		b.Skipf("no recipes under %s (%v)", dir, err)
	}
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			b.Fatal(err)
		}
		names = append(names, p)
		srcs = append(srcs, src)
	}
	return names, srcs
}

func BenchmarkRecipesArtifactOnly(b *testing.B) {
	names, srcs := benchRecipes(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for i, src := range srcs {
			if _, err := artifact.HCLToYAML(src, names[i]); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkRecipesToYAML(b *testing.B) {
	names, srcs := benchRecipes(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for i, src := range srcs {
			if _, err := ToYAML(src, names[i]); err != nil {
				b.Fatal(err)
			}
		}
	}
}
