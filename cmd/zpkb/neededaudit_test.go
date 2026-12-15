package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/moustache"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

func putFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func setCaps(t *testing.T) {
	t.Helper()
	e, f, l, b, s := neededMaxEntries, neededMaxFiles, neededMaxELFs, neededMaxELFBytes, neededStoreEntries
	t.Cleanup(func() {
		neededMaxEntries, neededMaxFiles, neededMaxELFs, neededMaxELFBytes, neededStoreEntries = e, f, l, b, s
	})
}

func TestProvidedSonames(t *testing.T) {
	root := t.TempDir()
	writeELFNeeded(t, filepath.Join(root, "lib", "libz.so.1"))
	set, err := providedSonames(root)
	if err != nil || !set["libz.so.1"] {
		t.Fatalf("set=%v err=%v", set, err)
	}
	if _, err := providedSonames(filepath.Join(root, "absent")); err == nil {
		t.Error("an unreadable root must be an error")
	}
	setCaps(t)
	neededMaxEntries = 1
	if _, err := providedSonames(root); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("past the cap: %v", err)
	}
}

func TestElfNeeded(t *testing.T) {
	defer panicIsFailure(t)
	dir := t.TempDir()
	if _, _, err := elfNeeded(filepath.Join(dir, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("absent file must report the open error itself: %v", err)
	}
	putFile(t, filepath.Join(dir, "statfail"), "\x7fELF")
	old := statOpenFile
	t.Cleanup(func() { statOpenFile = old })
	statOpenFile = func(*os.File) (fs.FileInfo, error) { return nil, errors.New("stat boom") }
	if _, isELF, err := elfNeeded(filepath.Join(dir, "statfail")); err == nil || isELF || !strings.Contains(err.Error(), "stat boom") {
		t.Errorf("a failing stat must be reported: %v %v", isELF, err)
	}
	statOpenFile = old
	putFile(t, filepath.Join(dir, "text"), "hello world")
	if n, isELF, err := elfNeeded(filepath.Join(dir, "text")); err != nil || isELF || n != nil {
		t.Errorf("text: %v %v %v", n, isELF, err)
	}
	putFile(t, filepath.Join(dir, "tiny"), "ab")
	if _, isELF, err := elfNeeded(filepath.Join(dir, "tiny")); err != nil || isELF {
		t.Errorf("tiny: %v %v", isELF, err)
	}
	putFile(t, filepath.Join(dir, "broken"), "\x7fELF-not-really")
	if _, isELF, err := elfNeeded(filepath.Join(dir, "broken")); err == nil || !isELF {
		t.Errorf("a truncated ELF is unreadable, not skipped: %v %v", isELF, err)
	}
	writeELFNeeded(t, filepath.Join(dir, "good"), "libc++.so.1")
	n, isELF, err := elfNeeded(filepath.Join(dir, "good"))
	if err != nil || !isELF || len(n) != 1 || n[0] != "libc++.so.1" {
		t.Errorf("good: %v %v %v", n, isELF, err)
	}
	setCaps(t)
	neededMaxELFBytes = 4
	if _, isELF, err := elfNeeded(filepath.Join(dir, "good")); err == nil || !isELF || !strings.Contains(err.Error(), "cap") {
		t.Errorf("past the size cap: %v %v", isELF, err)
	}
	if os.Getuid() != 0 {
		putFile(t, filepath.Join(dir, "locked"), "\x7fELF")
		if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
			t.Fatal(err)
		}
		if _, _, err := elfNeeded(filepath.Join(dir, "locked")); err == nil {
			t.Error("an unreadable file must be an error")
		}
	}
}

func TestProviderProject(t *testing.T) {
	if got := providerProject("/s", "/s/gnu.org/glibc/v2.39-abc/lib/libc.so.6"); got != "gnu.org/glibc" {
		t.Errorf("got %q", got)
	}
	if got := providerProject("/s", "/s/libx.so"); got != "libx.so" {
		t.Errorf("got %q", got)
	}
	if got := providerProject("rel", "/abs/x"); got != "" {
		t.Errorf("unrelatable paths: %q", got)
	}
}

func TestWhoProvides(t *testing.T) {
	store := t.TempDir()
	undeclared := filepath.Join(store, "libcxx.llvm.org", "v19.1.0-aa")
	writeELFNeeded(t, filepath.Join(undeclared, "lib", "libc++.so.1"))
	declaredDep := filepath.Join(store, "zlib.net", "v1.3-bb")
	writeELFNeeded(t, filepath.Join(declaredDep, "lib", "libz.so.1"))
	env := []moustache.Dep{
		{Project: "zlib.net", Path: declaredDep},
		{Project: "libcxx.llvm.org", Path: undeclared},
	}
	declared := map[string]bool{"zlib.net": true}

	if got := whoProvides("libc++.so.1", store, env, declared); !strings.HasPrefix(got, "libcxx.llvm.org (") {
		t.Errorf("from the build env: %q", got)
	}
	// A build dependency outside the store is found only through the env.
	outside := t.TempDir()
	writeELFNeeded(t, filepath.Join(outside, "lib", "libonly.so.1"))
	if got := whoProvides("libonly.so.1", store, []moustache.Dep{{Project: "only.example", Path: outside}}, nil); !strings.HasPrefix(got, "only.example (") {
		t.Errorf("from the build env only: %q", got)
	}
	// Not in the env: found in the store, first match wins.
	putFile(t, filepath.Join(store, "ncurses.org", "v6-cc", "lib", "libncurses.so.6"), "x")
	putFile(t, filepath.Join(store, "ncurses.org", "v6-dd", "lib", "libncurses.so.6"), "x")
	if got := whoProvides("libncurses.so.6", store, nil, nil); !strings.HasPrefix(got, "ncurses.org (") {
		t.Errorf("from the store: %q", got)
	}
	if got := whoProvides("libnope.so.1", store, env, declared); !strings.HasPrefix(got, "no project found") {
		t.Errorf("nowhere: %q", got)
	}
	if got := whoProvides("libz.so.1", filepath.Join(store, "absent"), env, declared); !strings.HasPrefix(got, "no project found") {
		t.Errorf("absent store: %q", got)
	}
	// A file sitting in the store root names no project.
	putFile(t, filepath.Join(store, "libroot.so.1"), "x")
	if got := whoProvides("libroot.so.1", store, nil, nil); !strings.HasPrefix(got, "libroot.so.1 (") {
		t.Errorf("root file: %q", got)
	}
	setCaps(t)
	neededStoreEntries = 1
	if got := whoProvides("libncurses.so.6", store, nil, nil); !strings.HasPrefix(got, "no project found") {
		t.Errorf("store walk past its cap: %q", got)
	}
}

func TestAuditNeeded(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	dep := filepath.Join(store, "zlib.net", "v1.3-bb")
	cxx := filepath.Join(store, "foo.example", "v19-cc")
	writeELFNeeded(t, filepath.Join(dep, "lib", "libz.so.1"))
	writeELFNeeded(t, filepath.Join(cxx, "lib", "libfoo.so.1"))
	writeELFNeeded(t, filepath.Join(install, "lib", "libself.so.1"))
	writeELFNeeded(t, filepath.Join(install, "bin", "ok"), "libc.so.6", "libself.so.1", "libz.so.1")
	writeELFNeeded(t, filepath.Join(install, "bin", "bad"), "libfoo.so.1", "libfoo.so.1", "libz.so.1")
	putFile(t, filepath.Join(install, "share", "notes.txt"), "plain")
	env := []moustache.Dep{{Project: "zlib.net", Path: dep}, {Project: "foo.example", Path: cxx}}
	// bin/ok NEEDS libc.so.6: the recipe declares glibc, as a toolchain-runtime
	// soname must be (declared or announced).
	declared := map[string]bool{"zlib.net": true, "gnu.org/glibc": true}

	got := auditNeeded(install, store, env, declared, nil)
	if len(got) != 1 {
		t.Fatalf("want one finding (deduplicated), got %q", got)
	}
	for _, want := range []string{codeNeededUndeclared, "bin/bad", "libfoo.so.1", "foo.example", "declare it", "disable the auto-detection"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("finding lacks %q: %s", want, got[0])
		}
	}

	// A symlink to an ELF is the same file: one finding, not one per name.
	if err := os.Symlink(filepath.Join(install, "bin", "bad"), filepath.Join(install, "bin", "alias")); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, env, declared, nil); len(got) != 1 {
		t.Errorf("a symlink must not be audited twice: %q", got)
	}

	// Declaring the provider clears it.
	if got := auditNeeded(install, store, env, map[string]bool{"zlib.net": true, "foo.example": true, "gnu.org/glibc": true}, nil); len(got) != 0 {
		t.Errorf("declared: %q", got)
	}
}

func TestAuditNeededRefusesWhatItCannotRead(t *testing.T) {
	store := t.TempDir()
	if got := auditNeeded(filepath.Join(store, "absent"), store, nil, nil, nil); len(got) != 1 || !strings.Contains(got[0], codeNeededUnreadable) {
		t.Errorf("absent install: %q", got)
	}
	install := filepath.Join(store, "app", "v1-aa")
	putFile(t, filepath.Join(install, "lib", "x"), "x")
	dep := filepath.Join(store, "dep", "v1-bb")
	putFile(t, filepath.Join(dep, "a"), "x")
	putFile(t, filepath.Join(dep, "b"), "x")
	putFile(t, filepath.Join(dep, "c"), "x")
	env := []moustache.Dep{{Project: "dep", Path: dep}}

	setCaps(t)
	neededMaxEntries = 3 // the install fits (3 entries), the dependency does not
	got := auditNeeded(install, store, env, map[string]bool{"dep": true}, nil)
	if len(got) != 1 || !strings.Contains(got[0], codeNeededUnreadable) || !strings.Contains(got[0], "declared dependency dep") {
		t.Errorf("dependency past the cap: %q", got)
	}
	neededMaxEntries = 200000

	putFile(t, filepath.Join(install, "bin", "broken"), "\x7fELF-truncated")
	if got := auditNeeded(install, store, nil, nil, nil); len(got) != 1 || !strings.Contains(got[0], "bin/broken") {
		t.Errorf("a malformed ELF must be refused, not skipped: %q", got)
	}
	if err := os.Remove(filepath.Join(install, "bin", "broken")); err != nil {
		t.Fatal(err)
	}

	neededMaxFiles = 0
	if got := auditNeeded(install, store, nil, nil, nil); len(got) != 1 || !strings.Contains(got[0], "more than 0 files") {
		t.Errorf("too many files: %q", got)
	}
	neededMaxFiles = 1_000_000

	writeELFNeeded(t, filepath.Join(install, "bin", "e1"), "libc.so.6")
	writeELFNeeded(t, filepath.Join(install, "bin", "e2"), "libc.so.6")
	neededMaxELFs = 1
	// libc is announced here: this case is about the cap, not about coverage.
	capEnv := []moustache.Dep{{Project: "gnu.org/glibc"}}
	if got := auditNeededFor(install, store, "", capEnv, nil, nil); len(got) != 1 || !strings.Contains(got[0], "more than 1 ELF") {
		t.Errorf("too many ELFs: %q", got)
	}
}

// The audit is wired into the build: with --require-declared-needed an
// undeclared NEEDED fails the project and publishes nothing.
func TestTheFactoryFailsAnUndeclaredNeeded(t *testing.T) {
	install := t.TempDir()
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libgone.so.9")
	prevBuild, prevPlan := factoryBuild, factoryPlan
	factoryPlan = func(*build.Runner, *pantry.Recipe, string, string, target.Target) (build.Plan, error) {
		return build.Plan{Version: "1.2.3"}, nil
	}
	factoryBuild = func(*build.Runner, build.Plan, *pantry.Recipe, string, target.Target, target.Target, string) (build.Result, error) {
		return build.Result{Version: "1.2.3", Install: install, ArtifactPath: filepath.Join(install, "v1.2.3.tar.gz")}, nil
	}
	t.Cleanup(func() { factoryBuild, factoryPlan = prevBuild, prevPlan })
	var out bytes.Buffer
	rec, dir := parseRecipe(t, "versions:\n  - 1.2.3\nbuild: make\n")
	f := testFactory(t, &out, dir)
	f.noPublish = true
	f.requireDeclaredNeeded = true
	noPanic(t, func() { f.buildOne(rec, "proj.org", "1.2.3") })
	if !strings.Contains(out.String(), codeNeededUndeclared) || f.failed != 1 || f.ok != 0 {
		t.Errorf("failed = %d, ok = %d\n%s", f.failed, f.ok, out.String())
	}
}

func TestDeclaredRuntimeAndAuditOf(t *testing.T) {
	defer panicIsFailure(t)
	rec := &pantry.Recipe{Dependencies: map[string]any{"zlib.net": "^1"}}
	tgt := target.Host()
	d := declaredRuntime(rec, tgt, "1.0.0")
	if !d["zlib.net"] {
		t.Fatalf("declared = %v", d)
	}

	store := t.TempDir()
	t.Setenv("ZPKG_DIR", store)
	install := filepath.Join(store, "app", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "x"), "libgone.so.9")
	res := build.Result{Version: "1.0.0", Install: install}

	var errb bytes.Buffer
	f := &factory{tgt: tgt, stderr: &errb}
	if err := f.auditNeededOf(rec, "app", res); err != nil {
		t.Errorf("report mode must not refuse: %v", err)
	}
	if !strings.Contains(errb.String(), codeNeededUndeclared) {
		t.Errorf("report mode must print the finding: %q", errb.String())
	}

	f.requireDeclaredNeeded = true
	if err := f.auditNeededOf(rec, "app", res); err == nil || !strings.Contains(err.Error(), codeNeededUndeclared) {
		t.Errorf("--require-declared-needed must refuse: %v", err)
	}

	// A seed run refuses without the flag: its outputs are pass 2's closure.
	f.requireDeclaredNeeded = false
	f.seeded = true
	if err := f.auditNeededOf(rec, "app", res); err == nil || !strings.Contains(err.Error(), codeNeededUndeclared) {
		t.Errorf("a seed run must refuse an undeclared NEEDED without the flag: %v", err)
	}
	f.seeded = false

	f.requireDeclaredNeeded = true
	errb.Reset()
	if err := f.auditNeededOf(rec, "app", build.Result{Version: "1.0.0"}); err != nil || errb.Len() != 0 {
		t.Errorf("no install prefix, nothing to audit: %v %q", err, errb.String())
	}

	// A declared project's own dependencies come with it: with no recipe
	// source, or an unreadable recipe, nothing is credited and nothing panics.
	trans := filepath.Join(store, "trans", "v1-aa")
	writeELFNeeded(t, filepath.Join(trans, "bin", "x"), "libB.so.1")
	writeELFNeeded(t, filepath.Join(store, "b.example", "v1-cc", "lib", "libB.so.1"))
	recA := &pantry.Recipe{Dependencies: map[string]any{"a.example": "^1"}}
	errb.Reset()
	if err := f.auditNeededOf(recA, "trans", build.Result{Version: "1.0.0", Install: trans}); err == nil {
		t.Errorf("recipeOf nil: b is not credited")
	}
	f.recipeOf = func(string) *pantry.Recipe { return nil }
	if err := f.auditNeededOf(recA, "trans", build.Result{Version: "1.0.0", Install: trans}); err == nil {
		t.Errorf("unreadable recipe: b is not credited")
	}
	f.recipeOf = func(p string) *pantry.Recipe {
		if p == "a.example" {
			return &pantry.Recipe{Dependencies: map[string]any{"b.example": "^1"}}
		}
		return nil
	}
	b := filepath.Join(store, "b.example", "v1-cc")
	if err := f.auditNeededOf(recA, "trans", build.Result{Version: "1.0.0", Install: trans, BuildEnv: []moustache.Dep{{Project: "b.example", Path: b}}}); err != nil {
		t.Errorf("a's own runtime dependency b brings libB: %v", err)
	}
	f.recipeOf = nil

	f.requireDeclaredNeeded = true // a clean tree must pass even when fatal
	clean := filepath.Join(store, "clean", "v1-aa")
	writeELFNeeded(t, filepath.Join(clean, "bin", "x"), "libc.so.6")
	errb.Reset()
	if err := f.auditNeededOf(rec, "clean", build.Result{Version: "1.0.0", Install: clean, BuildEnv: []moustache.Dep{{Project: "gnu.org/glibc"}}}); err != nil || errb.Len() != 0 {
		t.Errorf("clean: %v %q", err, errb.String())
	}
}
