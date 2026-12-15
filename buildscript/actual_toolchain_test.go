package buildscript

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestActualToolchainRuntime(t *testing.T) {
	withLibcxx := t.TempDir()
	if err := os.MkdirAll(filepath.Join(withLibcxx, "libcxx.llvm.org", "v19.1.0-aaaaaaaaaaaaaaaa"), 0o755); err != nil {
		t.Fatal(err)
	}
	without := t.TempDir()
	// A directory that is not a version does not count as a libcxx.
	if err := os.MkdirAll(filepath.Join(without, "libcxx.llvm.org", "junk"), 0o755); err != nil {
		t.Fatal(err)
	}
	fb := LibstdcxxFallbackProjects()
	cases := []struct {
		name     string
		dir      string
		zpkx     bool
		platform string
		want     []string
	}{
		{"zpkx linux with libcxx", withLibcxx, true, "linux", []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		{"zpkx linux without libcxx", without, true, "linux", append([]string{"gnu.org/glibc"}, fb...)},
		{"host libc", withLibcxx, false, "linux", nil},
		{"darwin", withLibcxx, true, "darwin", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ActualToolchainRuntime(c.dir, c.zpkx, c.platform)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestBuildOnlyProjectsAreAmbient(t *testing.T) {
	amb := ZpkxAmbientProjects()
	for _, p := range ZpkxBuildOnlyProjects() {
		if !slices.Contains(amb, p) {
			t.Errorf("%s is build-only but not ambient", p)
		}
	}
}
