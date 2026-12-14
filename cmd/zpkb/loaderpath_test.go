package main

import (
	"errors"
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
	prev := resolveClosureFor
	t.Cleanup(func() { resolveClosureFor = prev })
	resolveClosureFor = func(roots map[string]string, osn, arch string) ([]artifact.Resolved, error) {
		for proj := range roots {
			return deps[proj], nil
		}
		return nil, nil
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
	got := expandOrigin([]string{"$ORIGIN/../lib:rel/dir::/opt/x:"}, "/r/zpkg/p/v1-h/bin/t", "/r")
	want := []string{"/r/zpkg/p/v1-h/lib", "/r/opt/x"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("got %v want %v", got, want)
	}
}

// A tree that cannot be walked is an empty census, not a crash.
func TestCensusLoaderOnAMissingTree(t *testing.T) {
	_, o := seedTree(t, nil)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ASSERT a missing rootfs crashed the census (%T)", r)
		}
	}()
	c := censusLoader(o, filepath.Join(t.TempDir(), "nowhere"))
	if len(c.needed) != 0 || len(c.unresolved) != 0 {
		t.Errorf("got %+v", c)
	}
}

// stagedPackages on a tree that cannot be read lists nothing, and finds the
// package directories (and only them) of one that can.
func TestStagedPackagesGuards(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ASSERT stagedPackages crashed on a missing tree (%T)", r)
		}
	}()
	if got := stagedPackages(filepath.Join(t.TempDir(), "nowhere")); len(got) != 0 {
		t.Errorf("missing tree: %v", got)
	}
	zpkgDir, _ := seedTree(t, nil)
	got := stagedPackages(zpkgDir)
	if len(got) != 3 {
		t.Fatalf("want 3 packages, got %v", got)
	}
	for _, p := range got {
		if p.proj == "" || p.ver == "" || !strings.Contains(p.path, "-h") {
			t.Errorf("bad entry %+v", p)
		}
	}
}

// A symlink to a binary is not a second binary: it is one asker, not two.
func TestCensusLoaderCountsASymlinkedBinaryOnce(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	grep := filepath.Join(zpkgDir, "gnu.org/grep/v3.12.0-hgrep/bin/grep")
	if err := os.Symlink(grep, filepath.Join(filepath.Dir(grep), "egrep")); err != nil {
		t.Fatal(err)
	}
	c := censusLoader(o, zpkgDir)
	if got := len(c.unresolved["libpcre2-8.so.0"]); got != 1 {
		t.Errorf("%d askers, want 1: %v", got, c.unresolved["libpcre2-8.so.0"])
	}
}

// The all-clear and the refusal read differently, and the all-clear counts.
func TestLoaderCensusReport(t *testing.T) {
	zpkgDir, o := seedTree(t, map[string][]artifact.Resolved{
		"gnu.org/grep": {{Project: "pcre.org/v2", Version: artifact.ParseVer("10.47")}},
	})
	clean := censusLoader(o, zpkgDir).report("builder", zpkgDir)
	if !strings.Contains(clean, "resolves on the loader path") || !strings.Contains(clean, "(2 distinct)") || strings.Contains(clean, "<-") {
		t.Errorf("all-clear: %s", clean)
	}
	seed, o2 := seedTree(t, nil)
	bad := censusLoader(o2, seed).report("builder", seed)
	if strings.Contains(bad, "resolves on the loader path") || !strings.Contains(bad, "1 soname(s)") {
		t.Errorf("refusal: %s", bad)
	}
}

// The carry stops as soon as a round makes no link: with nothing to link, the
// census runs once per package, not once per round.
func TestLinkOffPathStopsWhenNothingMoves(t *testing.T) {
	zpkgDir, o := seedTree(t, map[string][]artifact.Resolved{
		"gnu.org/grep": {{Project: "pcre.org/v2", Version: artifact.ParseVer("10.47")}},
	})
	calls := 0
	inner := resolveClosureFor
	resolveClosureFor = func(r map[string]string, os, a string) ([]artifact.Resolved, error) {
		calls++
		return inner(r, os, a)
	}
	if n := linkOffPath(o, zpkgDir); n != 0 {
		t.Fatalf("made %d links in a clean tree", n)
	}
	if calls != len(stagedPackages(zpkgDir)) {
		t.Errorf("%d census calls, want one pass (%d packages)", calls, len(stagedPackages(zpkgDir)))
	}
}

// A file that is not an ELF is not an asker and not a crash.
func TestCensusLoaderSkipsWhatIsNotAnELF(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	if err := os.WriteFile(filepath.Join(zpkgDir, "gnu.org/grep/v3.12.0-hgrep/README"), []byte("not an ELF"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ASSERT a non-ELF file crashed the census (%T)", r)
		}
	}()
	if c := censusLoader(o, zpkgDir); len(c.needed) != 2 {
		t.Errorf("needed %v, want the 2 sonames of the ELFs", c.needed)
	}
}

// When the declared dependencies cannot be read, say so, and count every staged
// library directory rather than report the whole tree unresolved.
func TestCensusLoaderWhenTheClosureIsUnreadable(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	resolveClosureFor = func(map[string]string, string, string) ([]artifact.Resolved, error) {
		return nil, errNoRegistry
	}
	var logged []string
	o.Log = func(s string) { logged = append(logged, s) }
	if c := censusLoader(o, zpkgDir); len(c.unresolved) != 0 {
		t.Errorf("every staged directory is counted: %+v", c.unresolved)
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "declared dependencies unreadable") {
		t.Errorf("the degraded census must say so: %v", logged)
	}
}

var errNoRegistry = errors.New("no registry")

// A soname with many askers names three and counts the rest.
func TestLoaderCensusReportTruncatesAskers(t *testing.T) {
	c := loaderCensus{needed: map[string][]string{}, unresolved: map[string][]string{
		"libx.so.1": {"/r/e", "/r/d", "/r/c", "/r/b", "/r/a"},
	}}
	got := c.report("builder", "/r")
	if !strings.Contains(got, "libx.so.1 <- a b c (+2 more)") {
		t.Errorf("got %s", got)
	}
}

// Two staged copies of one library: the last by path is linked, and the log says so.
func TestLinkOffPathNamesTheCopiesItChoseFrom(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFNeeded(t, filepath.Join(zpkgDir, "pcre.org/v2/v10.48-hpcre2/lib/libpcre2-8.so.0"), "libc.so.6")
	var logged []string
	o.Log = func(s string) { logged = append(logged, s) }
	if n := linkOffPath(o, zpkgDir); n != 1 {
		t.Fatalf("made %d links, want 1", n)
	}
	target, err := os.Readlink(filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44/libpcre2-8.so.0"))
	if err != nil || !strings.Contains(target, "v10.48-hpcre2") {
		t.Errorf("target %q (%v), want the last by path", target, err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "2 staged copies") {
		t.Errorf("log: %v", logged)
	}
}

// ⛔ Seed pass 1n (curl job log :42262): libicuuc.so.71 was linked into the libc
// directory but its own NEEDED libicudata.so.71 was not, so a program that
// loaded it through that link died on the missing library. The whole closure
// follows, however deep, and a dependency nothing provides is left alone.
func TestLinkOffPathCarriesTheNeededClosure(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	icu := filepath.Join(zpkgDir, "icu.org/v71/v71.1-hicu/lib")
	writeELFNeeded(t, filepath.Join(icu, "libicuuc.so.71"), "libicudata.so.71", "libghost.so.1", "/abs/libpath.so", "libc.so.6")
	writeELFNeeded(t, filepath.Join(icu, "libicudata.so.71"), "libdeep.so.1", "libicuuc.so.71")
	writeELFNeeded(t, filepath.Join(icu, "libdeep.so.1"))
	if err := os.WriteFile(filepath.Join(icu, "notelf.so.9"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeELFNeeded(t, filepath.Join(zpkgDir, "curl.se/v8/v8.1-hcurl/bin/curl"), "libicuuc.so.71", "libc.so.6")
	libc := filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44")
	if n := linkOffPath(o, zpkgDir); n != 4 { // seedTree's grep needs libpcre2-8.so.0 as well
		t.Errorf("made %d links, want libicuuc, libicudata, libdeep and libpcre2-8", n)
	}
	for _, l := range []string{"libicuuc.so.71", "libicudata.so.71", "libdeep.so.1"} {
		if _, err := os.Stat(filepath.Join(libc, l)); err != nil {
			t.Errorf("%s does not reach its library through the libc directory: %v", l, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(libc, "libghost.so.1")); err == nil {
		t.Error("a library nothing provides was linked")
	}
	if c := censusLoader(o, zpkgDir); len(c.unresolved["libicudata.so.71"]) != 0 {
		t.Errorf("libicudata.so.71 is still unresolved: %+v", c.unresolved)
	}
	// A source that is not an ELF has no dependencies to carry.
	if n := carryNeeded(o, zpkgDir, libc, filepath.Join(icu, "notelf.so.9"), map[string]bool{}); n != 0 {
		t.Errorf("a file that is not an ELF carried %d links", n)
	}
}

// A dependency link that cannot be made is logged and not counted.
func TestCarryNeededLogsALinkItCannotMake(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only directory")
	}
	zpkgDir, o := seedTree(t, nil)
	icu := filepath.Join(zpkgDir, "icu.org/v71/v71.1-hicu/lib")
	writeELFNeeded(t, filepath.Join(icu, "libicuuc.so.71"), "libicudata.so.71")
	writeELFNeeded(t, filepath.Join(icu, "libicudata.so.71"))
	libc := filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44")
	if err := os.Chmod(libc, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(libc, 0o755) })
	var logged []string
	o.Log = func(s string) { logged = append(logged, s) }
	if n := carryNeeded(o, zpkgDir, libc, filepath.Join(icu, "libicuuc.so.71"), map[string]bool{}); n != 0 {
		t.Errorf("made %d links into a read-only directory", n)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "loader path: link ") {
		t.Errorf("log: %v", logged)
	}
}

// A link that cannot be made is logged and not counted.
func TestLinkOffPathLogsALinkItCannotMake(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only directory")
	}
	zpkgDir, o := seedTree(t, nil)
	libc := filepath.Join(zpkgDir, "gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44")
	if err := os.Chmod(libc, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(libc, 0o755) })
	var logged []string
	o.Log = func(s string) { logged = append(logged, s) }
	if n := linkOffPath(o, zpkgDir); n != 0 {
		t.Errorf("made %d links into a read-only directory", n)
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "loader path: link ") {
		t.Errorf("log: %v", logged)
	}
}

// The seed pass 2b shape: a binary NEEDs libc++.so.1, libcxx.llvm.org is staged
// because zpkx's CompleteClosure completed the closure with it, and no package
// declares it. zpkx puts its lib on the binary's LD_LIBRARY_PATH, so the census
// must call it resolved.
func TestCensusLoaderCountsTheImplicitProviderZpkxCompletes(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFNeeded(t, filepath.Join(zpkgDir, "libcxx.llvm.org/v23.1.7-hcxx/lib/libc++.so.1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "libcxx.llvm.org/v23.1.7-hcxx/lib/libc++abi.so.1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "libcxx.llvm.org/v23.1.7-hcxx/lib/libunwind.so.1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/gettext/v1-hgt/bin/gt"), "libc++.so.1", "libc++abi.so.1", "libunwind.so.1", "libc.so.6")
	c := censusLoader(o, zpkgDir) // grep's pcre is the fixture's own, unrelated hole
	for _, n := range []string{"libc++.so.1", "libc++abi.so.1", "libunwind.so.1"} {
		if _, bad := c.unresolved[n]; bad || len(c.needed[n]) == 0 {
			t.Errorf("zpkx completes the closure with libcxx, %s must resolve (needed %v, unresolved %v)", n, c.needed[n], c.unresolved[n])
		}
	}
}

// The model is the project artifact.ImplicitSonameProject names, not any staged
// copy of the file: libc++ in an unrelated prefix is off the path, and so is a
// libcxx that does not hold the soname.
func TestCensusLoaderImplicitProviderMustBeTheNamedProject(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFNeeded(t, filepath.Join(zpkgDir, "other.org/x/v1-hx/lib/libc++.so.1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "libcxx.llvm.org/v23.1.7-hcxx/lib/libother.so.1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/gettext/v1-hgt/bin/gt"), "libc++.so.1", "libc.so.6")
	if c := censusLoader(o, zpkgDir); len(c.unresolved["libc++.so.1"]) != 1 {
		t.Fatalf("libc++.so.1 is not held by the staged libcxx: %+v", c.unresolved)
	}
}

// The provider is not staged: nothing completes the closure with it in this
// rootfs, so the refusal stands.
func TestCensusLoaderRefusesAnImplicitSonameWhoseProviderIsNotStaged(t *testing.T) {
	zpkgDir, o := seedTree(t, nil)
	writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/gettext/v1-hgt/bin/gt"), "libc++.so.1", "libc.so.6")
	c := censusLoader(o, zpkgDir)
	if len(c.unresolved["libc++.so.1"]) != 1 {
		t.Fatalf("libcxx is not staged, libc++.so.1 must stay unresolved: %+v", c.unresolved)
	}
	found := false
	for _, r := range c.refusals() {
		found = found || (r.Code == codeSonameUnresolved && r.Expected == "libc++.so.1")
	}
	if !found {
		t.Errorf("no %s refusal for libc++.so.1: %+v", codeSonameUnresolved, c.refusals())
	}
}
