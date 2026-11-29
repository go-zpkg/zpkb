package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// seedTree poses the pass-1h seed in small: glibc (libc.so.6 in lib/glibc-2.44),
// pcre in its own carried prefix, and grep with NO RUNPATH needing libpcre. The
// declared closure of every package is what deps says.
func seedTree(t *testing.T, deps map[string][]artifact.Resolved) (zpkgDir string, o stageOptions) {
	t.Helper()
	prev := depClosureOf
	t.Cleanup(func() { depClosureOf = prev })
	depClosureOf = func(proj, ver, osn, arch string) ([]artifact.Resolved, error) {
		return deps[proj], nil
	}
	root := t.TempDir()
	zpkgDir = filepath.Join(root, "zpkg")
	writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44/libc.so.6"))
	writeELFNeeded(t, filepath.Join(zpkgDir, "pcre.org/v2/v10.47-hpcre/lib/libpcre2-8.so.0"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/grep/v3.12.0-hgrep/bin/grep"), "libpcre2-8.so.0", "libc.so.6")
	return zpkgDir, stageOptions{Root: root, OS: "linux", Arch: "x86-64", Log: func(string) {}}
}

// The pass-1h failure: the file is in the rootfs, the loader cannot reach it.
// The old census answered "provided"; it must be the one that is wrong here,
// and the loader-path census must be the one that says so.
func TestCensusLoaderFlagsALibraryStagedOffThePath(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)

	if got := auditStagedSonames(zpkgDir); !strings.Contains(got, "every NEEDED soname is provided") {
		t.Fatalf("the fixture must fool the old census, or it tests nothing:\n%s", got)
	}
	c := censusLoader(o, zpkgDir)
	if _, ok := c.unresolved["libpcre2-8.so.0"]; !ok {
		t.Fatalf("grep cannot find libpcre2-8.so.0 and the census says it can: %+v", c.unresolved)
	}
	if _, ok := c.unresolved["libc.so.6"]; ok {
		t.Errorf("libc.so.6 is on every path: %+v", c.unresolved)
	}
	if r := c.report("builder", zpkgDir); !strings.Contains(r, "libpcre2-8.so.0 <- gnu.org/grep/v3.12.0-hgrep/bin/grep") {
		t.Errorf("report: %s", r)
	}
}

// A declared runtime dependency puts the dependency's lib on the path.
func TestCensusLoaderCountsDeclaredDependencies(t *testing.T) {
	deps := map[string][]artifact.Resolved{
		"gnu.org/grep": {{Project: "pcre.org/v2", Version: artifact.ParseVer("10.47")}},
	}
	zpkgDir, o := seedTree(t, deps)
	if c := censusLoader(o, zpkgDir); len(c.unresolved) != 0 {
		t.Fatalf("a declared dependency is on the path: %+v", c.unresolved)
	}
}

// A RUNPATH with $ORIGIN reaches a sibling prefix, as ld.so does.
func TestCensusLoaderHonoursRunpathOrigin(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFRunpath(t, filepath.Join(zpkgDir, "gnu.org/grep/v3.12.0-hgrep/bin/grep"),
		"$ORIGIN/../../../../pcre.org/v2/v10.47-hpcre/lib", "libpcre2-8.so.0", "libc.so.6")
	if c := censusLoader(o, zpkgDir); len(c.unresolved) != 0 {
		t.Fatalf("RUNPATH $ORIGIN not honoured: %+v", c.unresolved)
	}
}

// The carry: the library becomes reachable through the libc directory, by a
// relative link, in one step, and nothing existing is replaced.
func TestLinkOffPathMakesItReachable(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	n := linkOffPath(o, zpkgDir)
	if n != 1 {
		t.Fatalf("made %d links, want 1", n)
	}
	link := filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44/libpcre2-8.so.0")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(target) {
		t.Errorf("link %q is absolute: the rootfs would not be relocatable", target)
	}
	if _, err := os.Stat(link); err != nil {
		t.Errorf("the link does not reach the library: %v", err)
	}
	if c := censusLoader(o, zpkgDir); len(c.unresolved) != 0 {
		t.Errorf("still unresolved after the carry: %+v", c.unresolved)
	}
	if again := linkOffPath(o, zpkgDir); again != 0 {
		t.Errorf("second run made %d links", again)
	}
}

// What nothing provides stays unresolved: the carry never invents a library.
func TestLinkOffPathLeavesWhatNothingProvides(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFNeeded(t, filepath.Join(zpkgDir, "x.org/t/v1-hx/bin/t"), "libghost.so.9")
	linkOffPath(o, zpkgDir)
	if c := censusLoader(o, zpkgDir); len(c.unresolved["libghost.so.9"]) != 1 {
		t.Errorf("libghost.so.9 must stay unresolved: %+v", c.unresolved)
	}
}

// Relative entries depend on the cwd and are not counted; absolute ones are read
// inside the rootfs.
func TestExpandOriginKeepsOnlyAbsoluteEntries(t *testing.T) {
	got := expandOrigin([]string{"$ORIGIN/../lib:rel/dir:/opt/x"}, "/r/zpkg/p/v1-h/bin/t", "/r")
	want := []string{"/r/zpkg/p/v1-h/lib", "/r/opt/x"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %v want %v", got, want)
	}
}
