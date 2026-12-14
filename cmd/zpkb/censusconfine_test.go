package main

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// Review of #593 (N1, N2, N5): the census is fatal in pass 2, so it must answer
// from the staged rootfs ALONE and say so when it cannot read it.

// confinedTree is a rootfs ("rootfs") beside a directory the host owns
// ("outside"), so a lookup that escapes the root can be told from one that stays.
func confinedTree(t *testing.T) (root, outside string, o stageOptions) {
	t.Helper()
	prev := resolveClosureFor
	t.Cleanup(func() { resolveClosureFor = prev })
	resolveClosureFor = func(map[string]string, string, string) ([]artifact.Resolved, error) { return nil, nil }
	parent := t.TempDir()
	root = filepath.Join(parent, "rootfs")
	outside = filepath.Join(parent, "outside")
	writeELFNeeded(t, filepath.Join(root, "zpkg/gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44/libc.so.6"))
	writeELFNeeded(t, filepath.Join(outside, "libhost.so.1"))
	return root, outside, stageOptions{Root: root, OS: "linux", Arch: "x86-64", Log: func(string) {}}
}

func unresolvedOf(t *testing.T, o stageOptions, root string) map[string][]string {
	t.Helper()
	return censusLoader(o, filepath.Join(root, "zpkg")).unresolved
}

// $ORIGIN and ".." cannot climb out of the rootfs: a library the HOST has is
// not one the guest has.
func TestCensusRunpathCannotClimbOutOfTheRoot(t *testing.T) {
	root, outside, o := confinedTree(t)
	bin := filepath.Join(root, "zpkg/x.org/t/v1-hx/bin/t")
	for _, runpath := range []string{
		"$ORIGIN/../../../../../outside",          // from the binary up past the root
		"/zpkg/../../outside",                     // an absolute entry that climbs
		"$ORIGIN/../../../../../../../../outside", // far past it
		outside, // the host's absolute path, read inside the root
	} {
		writeELFRunpath(t, bin, runpath, "libhost.so.1")
		if u := unresolvedOf(t, o, root); len(u["libhost.so.1"]) != 1 {
			t.Errorf("RUNPATH %q reached the host: unresolved = %v", runpath, u)
		}
	}
	for _, d := range expandOrigin([]string{"$ORIGIN/../../../../../../../..:/a/../../..:${ORIGIN}/../.."}, bin, root) {
		if d != root && !strings.HasPrefix(d, root+string(filepath.Separator)) {
			t.Errorf("expandOrigin returned %q, outside %q", d, root)
		}
	}
}

// A guest-absolute symlink is read from the root, and a host symlink is not
// followed out of it.
func TestCensusResolvesSymlinksInsideTheRoot(t *testing.T) {
	root, outside, o := confinedTree(t)
	zpkg := filepath.Join(root, "zpkg")
	writeELFNeeded(t, filepath.Join(zpkg, "real.org/l/v1-hr/lib/libguest.so.2"))
	// pkg y: its lib is a link, absolute in the GUEST, to a directory of the rootfs.
	if err := os.MkdirAll(filepath.Join(zpkg, "y.org/y/v1-hy/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/zpkg/real.org/l/v1-hr/lib", filepath.Join(zpkg, "y.org/y/v1-hy/lib")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	writeELFNeeded(t, filepath.Join(zpkg, "y.org/y/v1-hy/bin/y"), "libguest.so.2")
	if u := unresolvedOf(t, o, root); len(u) != 0 {
		t.Errorf("a guest-absolute link to a directory of the rootfs must resolve: %v", u)
	}
	// pkg w: its lib is a link to the HOST directory that holds libhost.so.1. The
	// host path read inside the root does not exist: absent.
	if err := os.MkdirAll(filepath.Join(zpkg, "w.org/w/v1-hw/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(zpkg, "w.org/w/v1-hw/lib")); err != nil {
		t.Fatal(err)
	}
	writeELFNeeded(t, filepath.Join(zpkg, "w.org/w/v1-hw/bin/w"), "libhost.so.1")
	if u := unresolvedOf(t, o, root); len(u["libhost.so.1"]) != 1 {
		t.Errorf("a link to a host directory was followed out of the root: %v", u)
	}
}

// A dangling soname link is absent, not present: the loader gets ENOENT.
func TestCensusDanglingSonameLinkIsAbsent(t *testing.T) {
	root, _, o := confinedTree(t)
	libc := filepath.Join(root, "zpkg/gnu.org/glibc/v2.44.0-hglibc/lib/glibc-2.44")
	if err := os.Symlink("nowhere.so.9", filepath.Join(libc, "libdangling.so.1")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	writeELFNeeded(t, filepath.Join(root, "zpkg/x.org/t/v1-hx/bin/t"), "libdangling.so.1")
	if u := unresolvedOf(t, o, root); len(u["libdangling.so.1"]) != 1 {
		t.Errorf("a dangling link counted as present: %v", u)
	}
	// And a directory named like the library is not a library either.
	if err := os.MkdirAll(filepath.Join(libc, "libdir.so.3"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeELFNeeded(t, filepath.Join(root, "zpkg/x.org/t/v1-hx/bin/t2"), "libdir.so.3")
	if u := unresolvedOf(t, o, root); len(u["libdir.so.3"]) != 1 {
		t.Errorf("a directory counted as a library: %v", u)
	}
}

// A path outside the root is nowhere: no directory, no library.
func TestRootHelpersRefuseAPathOutsideTheRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "rootfs")
	out := filepath.Join(filepath.Dir(root), "elsewhere")
	if _, ok := rootGuestPath(root, out); ok {
		t.Error("a path beside the root has a guest path")
	}
	if _, ok := rootGuestPath(root, filepath.Dir(root)); ok {
		t.Error("the parent of the root has a guest path")
	}
	if g, ok := rootGuestPath(root, filepath.Join(root, "a", "b")); !ok || g != "/a/b" {
		t.Errorf("guest path = %q, %v", g, ok)
	}
	// A binary outside the root has no guest directory: $ORIGIN is the root's own.
	if got := expandOrigin([]string{"$ORIGIN/lib"}, filepath.Join(out, "bin", "t"), root); len(got) != 1 || got[0] != filepath.Join(root, "lib") {
		t.Errorf("origin of a binary outside the root: %v", got)
	}
	if _, ok := dirInRoot(root, out); ok {
		t.Error("a directory outside the root was found")
	}
	if hasLib(root, out, "x") {
		t.Error("a library outside the root was found")
	}
	if got := prefixLibDirs(root, out); len(got) != 0 {
		t.Errorf("lib directories outside the root: %v", got)
	}
}

// problemsOf runs the census and returns what it refuses to skip.
func problemsOf(t *testing.T, o stageOptions, root string) []stageRefusal {
	t.Helper()
	return censusLoader(o, filepath.Join(root, "zpkg")).refusals()
}

func hasProblem(rs []stageRefusal, code, file string) bool {
	for _, r := range rs {
		if r.Code == code && (file == "" || strings.HasSuffix(r.File, file)) && r.Detail != "" {
			return true
		}
	}
	return false
}

// A truncated ELF, a non-ELF and a short file: only the first is a refusal.
func TestCensusRefusesATruncatedELFAndSkipsWhatIsNotOne(t *testing.T) {
	root, _, o := confinedTree(t)
	bin := filepath.Join(root, "zpkg/x.org/t/v1-hx/bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"script": "#!/bin/sh\nexit 0\n",
		"tiny":   "#!",
		"empty":  "",
		"trunc":  "\x7fELF\x02\x01\x01\x00 truncated",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rs := problemsOf(t, o, root)
	if !hasProblem(rs, codeCensusUnreadable, "bin/trunc") {
		t.Errorf("a truncated ELF passed the census: %v", rs)
	}
	if len(rs) != 1 {
		t.Errorf("only the truncated ELF is a problem, got %v", rs)
	}
}

// corruptDynamicLink points the .dynamic section of a crafted ELF at a string
// table that does not exist, so DynString fails (the section header table is
// the last thing writeELFRunpath lays down: index 2 is .dynamic).
func corruptDynamicLink(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	shoff := binary.LittleEndian.Uint64(b[40:])
	binary.LittleEndian.PutUint32(b[shoff+2*64+40:], 99)
	if err := os.WriteFile(path, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCensusRefusesAnUnreadableDynamicSection(t *testing.T) {
	root, _, o := confinedTree(t)
	bad := filepath.Join(root, "zpkg/x.org/t/v1-hx/bin/bad")
	writeELFNeeded(t, bad, "libc.so.6")
	corruptDynamicLink(t, bad)
	if rs := problemsOf(t, o, root); !hasProblem(rs, codeCensusUnreadable, "bin/bad") {
		t.Errorf("an unreadable dynamic section passed the census: %v", rs)
	}
}

// A directory that cannot be walked is a refusal; a root that is not there is not.
func TestCensusRefusesAWalkError(t *testing.T) {
	root, _, o := confinedTree(t)
	old := censusWalk
	t.Cleanup(func() { censusWalk = old })
	censusWalk = func(top string, fn fs.WalkDirFunc) error {
		_ = fn(top, nil, fs.ErrNotExist) // the top itself is absent: nothing staged
		return fn(filepath.Join(top, "locked"), nil, errors.New("permission denied"))
	}
	rs := problemsOf(t, o, root)
	if !hasProblem(rs, codeCensusUnreadable, "locked") {
		t.Errorf("an unreadable directory was skipped: %v", rs)
	}
	for _, r := range rs {
		if r.File == filepath.Join(root, "zpkg") && strings.Contains(r.Detail, "does not exist") {
			t.Errorf("an absent top is not a problem: %v", r)
		}
	}
}

// failFile is a file whose read or stat fails, or that claims a size.
type failFile struct {
	data    string
	readErr error
	statErr error
	size    int64
}

func (f failFile) ReadAt(p []byte, off int64) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	n := copy(p, f.data)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
func (failFile) Close() error { return nil }
func (f failFile) Stat() (fs.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return sizedInfo{n: f.size}, nil
}

type sizedInfo struct {
	fs.FileInfo
	n int64
}

func (s sizedInfo) Size() int64 { return s.n }

func TestCensusRefusesAFileItCannotOpenReadOrStat(t *testing.T) {
	root, _, o := confinedTree(t)
	bin := filepath.Join(root, "zpkg/x.org/t/v1-hx/bin/victim")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("anything"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := censusOpen
	t.Cleanup(func() { censusOpen = old })
	victim := func(f func() (censusFile, error)) {
		censusOpen = func(p string) (censusFile, error) {
			if strings.HasSuffix(p, "victim") {
				return f()
			}
			return old(p)
		}
	}
	for name, f := range map[string]func() (censusFile, error){
		"open": func() (censusFile, error) { return nil, errors.New("permission denied") },
		"read": func() (censusFile, error) { return failFile{readErr: errors.New("input/output error")}, nil },
		"stat": func() (censusFile, error) { return failFile{data: "\x7fELF", statErr: errors.New("stat failed")}, nil },
	} {
		victim(f)
		if rs := problemsOf(t, o, root); !hasProblem(rs, codeCensusUnreadable, "bin/victim") {
			t.Errorf("%s failure was skipped: %v", name, rs)
		}
	}
}

// The bounds are refusals with a code, not a scan that goes on.
func TestCensusBounds(t *testing.T) {
	root, _, o := confinedTree(t)
	zpkg := filepath.Join(root, "zpkg")
	writeELFNeeded(t, filepath.Join(zpkg, "x.org/t/v1-hx/bin/a"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(zpkg, "x.org/t/v1-hx/bin/b"), "libc.so.6")

	oldF, oldB := censusMaxFiles, censusMaxBytes
	t.Cleanup(func() { censusMaxFiles, censusMaxBytes = oldF, oldB })

	censusMaxFiles = 1
	rs := problemsOf(t, o, root)
	n := 0
	for _, r := range rs {
		if r.Code == codeCensusBound {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want exactly one file-count refusal, got %v", rs)
	}

	censusMaxFiles = oldF
	censusMaxBytes = 100 // every crafted ELF is larger
	if rs := problemsOf(t, o, root); !hasProblem(rs, codeCensusBound, "bin/a") {
		t.Errorf("an oversized ELF was read: %v", rs)
	}
}

// The builder turns the census's problems into a refusal, under
// --require-sonames, and only reports them without it.
func TestStageCheckRefusesWhatTheCensusCouldNotRead(t *testing.T) {
	fakeStage(t)
	old := installFor
	t.Cleanup(func() { installFor = old })
	installFor = func(r artifact.Resolved, zpkgDir, osn, arch string) (bool, error) {
		ok, err := old(r, zpkgDir, osn, arch)
		if err == nil && r.Project == "gnu.org/bash" {
			err = os.WriteFile(filepath.Join(zpkgDir, r.Project, "v"+r.Version.Raw, "bin", "trunc"), []byte("\x7fELF\x02 cut"), 0o755)
		}
		return ok, err
	}
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d, want 1: %s", rc, e)
	}
	wantLine(t, e, codeCensusUnreadable, "bin/trunc", `expected="a well-formed ELF"`)

	// Without --require-sonames the census only reports.
	if rc, e := stageCheck(t, "--require-sonames=false"); rc != 0 {
		t.Errorf("report-only: rc = %d: %s", rc, e)
	}
}

func TestStageCheckRefusesATreeOverTheCensusBound(t *testing.T) {
	fakeStage(t)
	oldF := censusMaxFiles
	censusMaxFiles = 0
	t.Cleanup(func() { censusMaxFiles = oldF })
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d, want 1: %s", rc, e)
	}
	wantLine(t, e, codeCensusBound, "expected=\"at most 0 files\"")
}

// Review of #593: each guard of the root-confined lookups is asserted on both
// sides (mutsweep survivors at dirInRoot and hasLib).
func TestRootConfinedLookupsAnswerBothSidesOfTheirGuards(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "rootfs")
	outside := filepath.Join(parent, "outside")
	for _, d := range []string{filepath.Join(root, "zpkg/lib"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	touch := func(p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	touch(filepath.Join(root, "zpkg/lib/libok.so.1"))
	touch(filepath.Join(outside, "libhost.so.1"))
	if err := os.Symlink("/zpkg/nowhere", filepath.Join(root, "zpkg/dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/zpkg/lib/libok.so.1", filepath.Join(root, "zpkg/lib/liblink.so.1")); err != nil {
		t.Fatal(err)
	}

	if h, ok := dirInRoot(root, filepath.Join(root, "zpkg/lib")); !ok || h != filepath.Join(root, "zpkg/lib") {
		t.Errorf("dirInRoot of a real directory = %q, %v", h, ok)
	}
	if _, ok := dirInRoot(root, outside); ok {
		t.Error("dirInRoot accepted a directory outside the root")
	}
	if _, ok := dirInRoot(root, filepath.Join(root, "zpkg/dangling")); ok {
		t.Error("dirInRoot accepted a dangling link")
	}
	if _, ok := dirInRoot(root, filepath.Join(root, "zpkg/lib/libok.so.1")); ok {
		t.Error("dirInRoot accepted a file")
	}

	if !hasLib(root, filepath.Join(root, "zpkg/lib"), "libok.so.1") {
		t.Error("hasLib missed a real library")
	}
	if !hasLib(root, filepath.Join(root, "zpkg/lib"), "liblink.so.1") {
		t.Error("hasLib missed an absolute link read from the root")
	}
	if hasLib(root, outside, "libhost.so.1") {
		t.Error("hasLib read a directory outside the root")
	}
	if hasLib(root, filepath.Join(root, "zpkg"), "dangling") {
		t.Error("hasLib counted a dangling link")
	}
	if hasLib(root, filepath.Join(root, "zpkg/lib"), "absent.so") {
		t.Error("hasLib counted an absent name")
	}
}

// Once the file bound is hit the census walks nothing more.
func TestCensusScannerWalksNothingAfterTheBound(t *testing.T) {
	prev := censusWalk
	t.Cleanup(func() { censusWalk = prev })
	walks := 0
	censusWalk = func(root string, fn fs.WalkDirFunc) error { walks++; return prev(root, fn) }

	c := loaderCensus{st: &censusState{}}
	scan := c.scanner(stageOptions{})
	scan(t.TempDir(), nil, nil, nil)
	if walks != 1 {
		t.Fatalf("an open census walked %d times, want 1", walks)
	}
	c.st.stopped = true
	scan(t.TempDir(), nil, nil, nil)
	if walks != 1 {
		t.Errorf("a stopped census walked again (%d walks)", walks)
	}
}

// A directory outside the root is not read as the root itself: the library of
// the same name that the root holds does not answer for the host's directory.
func TestHasLibOutsideTheRootIsAbsentEvenIfTheRootHoldsTheName(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "rootfs")
	outside := filepath.Join(parent, "outside")
	for _, d := range []string{root, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{root, outside} {
		if err := os.WriteFile(filepath.Join(d, "libx.so.1"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !hasLib(root, root, "libx.so.1") {
		t.Error("hasLib missed a library at the root")
	}
	if hasLib(root, outside, "libx.so.1") {
		t.Error("hasLib answered for a directory outside the root")
	}
}
