package main

import (
	"archive/tar"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-zpkg/artifact"
)

// The audit judges the files a loader can reach: go.dev 1.27.5 shipped
// src/debug/elf/testdata/libtiffxx.so_, a 0644 ELF fixture that NEEDs sonames
// nobody provides, and the seed run refused the toolchain over it.
func TestAuditNeededJudgesOnlyReachableFiles(t *testing.T) {
	const fixture = "src/x/testdata/libfixture.so_"
	cases := []struct {
		name string
		rel  string
		mode os.FileMode
		want bool // reported
	}{
		{"data fixture, not executable", fixture, 0o644, false},
		{"same file, executable", fixture, 0o755, true},
		{"same file, only the group x bit", fixture, 0o654, true},
		{"same file, only the other x bit", fixture, 0o645, true},
		{"same file under lib/", "lib/libfixture.so.1", 0o644, true},
		{"same file under lib64/", "lib64/libfixture.so.1", 0o644, true},
		{"same file under a nested lib/", "opt/x/lib/libfixture.so.1", 0o644, true},
		{"non-executable under libexec/", "libexec/plugin.so", 0o644, false},
	}
	for _, c := range cases {
		store := t.TempDir()
		install := filepath.Join(store, "app.example", "v1-aa")
		p := filepath.Join(install, filepath.FromSlash(c.rel))
		writeELFNeeded(t, p, "libnowhere.so.9")
		if err := os.Chmod(p, c.mode); err != nil {
			t.Fatal(err)
		}
		got := auditNeeded(install, store, nil, nil, nil)
		if reported := hasCode(got, codeNeededUndeclared); reported != c.want {
			t.Errorf("%s: reported = %v, want %v: %q", c.name, reported, c.want, got)
		}
	}
}

// A link under lib/ is how a loader reaches a non-executable target outside the
// lib dirs (review of #623): the target is judged, a link elsewhere or one that
// leaves the prefix is not followed.
func TestAuditNeededFollowsLibLinksToTheirTarget(t *testing.T) {
	for _, c := range []struct {
		name string
		link string
		want bool
	}{
		{"link under lib/", "lib/libfoo.so.1", true},
		{"link outside lib dirs", "share/libfoo.so.1", false},
	} {
		store := t.TempDir()
		install := filepath.Join(store, "app.example", "v1-aa")
		target := filepath.Join(install, "opt", "x", "real", "libfoo.so.1")
		writeELFNeeded(t, target, "libnowhere.so.9")
		if err := os.Chmod(target, 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(install, filepath.FromSlash(c.link))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(filepath.Dir(link), target)
		if err := os.Symlink(rel, link); err != nil {
			t.Fatal(err)
		}
		got := auditNeeded(install, store, nil, nil, nil)
		if reported := hasCode(got, codeNeededUndeclared); reported != c.want {
			t.Errorf("%s: reported = %v, want %v: %q", c.name, reported, c.want, got)
		}
	}
	// A link leaving the prefix, and a dangling one, are other projects' or nothing.
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	outside := filepath.Join(store, "other", "libout.so.1")
	writeELFNeeded(t, outside, "libnowhere.so.9")
	if err := os.Chmod(outside, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(install, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(install, "lib", "libout.so.1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", filepath.Join(install, "lib", "libgone.so.1")); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, nil, nil, nil); hasCode(got, codeNeededUndeclared) {
		t.Errorf("a link leaving the prefix or dangling is not followed: %q", got)
	}
}

// linkTargetInside answers "" for each kind of link it must not follow, and the
// in-prefix path for a regular target.
func TestLinkTargetInside(t *testing.T) {
	install := filepath.Join(t.TempDir(), "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "opt", "real.so"), "libnowhere.so.9")
	if err := os.MkdirAll(filepath.Join(install, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"ok.so":    "../opt/real.so",
		"gone.so":  "absent",
		"dir.so":   "../opt",
		"outer.so": "../..",
	} {
		if err := os.Symlink(target, filepath.Join(install, "lib", name)); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"ok.so":    filepath.Join(install, "opt", "real.so"),
		"gone.so":  "",
		"dir.so":   "",
		"outer.so": "",
	}
	for name, w := range want {
		if got := linkTargetInside(install, filepath.Join(install, "lib", name)); got != w {
			t.Errorf("%s: got %q, want %q", name, got, w)
		}
	}
}

// A bogus extension makes the link pass find nothing; it is the measuring pass
// that reports the error.
func TestLibLinkTargetsToleratesAnUnreadableArchive(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("an unreadable archive must not panic the link pass: %v", r)
		}
	}()
	got := libLinkTargets(tarModeBytes([]modeEntry{{name: "lib/x", typ: tar.TypeSymlink, link: "y"}}), ".bogus")
	if got == nil || len(got) != 0 {
		t.Errorf("got %v, want an empty map", got)
	}
	if _, err := runtimeDepsFromTarball("acme.org/tool", nil, ".bogus", fullToolchain); err == nil {
		t.Error("runtimeDepsFromTarball must report the decompressor error")
	}
}

// The publish-side announcement applies the audit's predicate from the tar
// header: a 0644 testdata ELF adds no runtime dep and, malformed, cannot fail
// publish; the same file executable, under lib/, or behind a lib/ link counts.
func TestRuntimeDepsFromTarballAppliesTheAuditPredicate(t *testing.T) {
	elf := elfNeeding(t, "libc.so.6")
	broken := append([]byte("\x7fELF"), make([]byte, 20)...)
	glibc := []string{"gnu.org/glibc"}
	run := func(es ...modeEntry) ([]string, error) {
		return runtimeDepsFromTarball("acme.org/tool", gzBytes(tarModeBytes(es)), artifact.ExtTarGz, fullToolchain)
	}
	fixture := "src/debug/elf/testdata/libx.so_"
	for _, c := range []struct {
		name string
		es   []modeEntry
		want []string
	}{
		{"0644 fixture outside lib", []modeEntry{{name: fixture, mode: 0o644, data: elf}}, nil},
		{"0755 same file", []modeEntry{{name: fixture, mode: 0o755, data: elf}}, glibc},
		{"under lib/", []modeEntry{{name: "./lib/libx.so.1", mode: 0o644, data: elf}}, glibc},
		{"0644 target of a lib/ symlink", []modeEntry{
			{name: "opt/x/real/libx.so.1", mode: 0o644, data: elf},
			{name: "lib/libx.so.1", typ: tar.TypeSymlink, link: "../opt/x/real/libx.so.1", mode: 0o777},
		}, glibc},
		{"symlink after its target and a link outside lib/", []modeEntry{
			{name: "opt/x/real/libx.so.1", mode: 0o644, data: elf},
			{name: "share/libx.so.1", typ: tar.TypeSymlink, link: "../opt/x/real/libx.so.1", mode: 0o777},
		}, nil},
		{"0644 target of a lib/ hard link", []modeEntry{
			{name: "opt/x/real/libx.so.1", mode: 0o644, data: elf},
			{name: "lib/libx.so.1", typ: tar.TypeLink, link: "opt/x/real/libx.so.1", mode: 0o644},
		}, glibc},
		{"absolute link target is not followed", []modeEntry{
			{name: "opt/x/real/libx.so.1", mode: 0o644, data: elf},
			{name: "lib/libx.so.1", typ: tar.TypeSymlink, link: "/opt/x/real/libx.so.1", mode: 0o777},
		}, nil},
	} {
		got, err := run(c.es...)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	if _, err := run(modeEntry{name: fixture, mode: 0o644, data: broken}); err != nil {
		t.Errorf("a malformed 0644 fixture must not fail publish: %v", err)
	}
	if _, err := run(modeEntry{name: "bin/x", mode: 0o755, data: broken}); err == nil {
		t.Error("a malformed executable ELF still fails publish")
	}
}

// A mode that cannot be read keeps the file in the audit (no panic on the nil
// FileInfo), so a non-executable data file is read and reported then.
func TestAuditNeededKeepsAFileWhoseModeIsUnreadable(t *testing.T) {
	old := neededEntryInfo
	neededEntryInfo = func(fs.DirEntry) (fs.FileInfo, error) { return nil, fs.ErrPermission }
	defer func() { neededEntryInfo = old }()
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	p := filepath.Join(install, "src", "x", "testdata", "libfixture.so_")
	writeELFNeeded(t, p, "libnowhere.so.9")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a file of unknown mode is audited: %q", got)
	}
}

func TestNeededAuditReaches(t *testing.T) {
	for _, c := range []struct {
		rel  string
		mode fs.FileMode
		want bool
	}{
		{"bin/tool", 0o755, true},
		{"pkg/tool/linux_amd64/compile", 0o111, true},
		{"src/debug/elf/testdata/x", 0o644, false},
		{"lib/libx.so.1", 0o644, true},
		{"lib", 0o644, false}, // a bare file named lib is not in a lib dir
		{"share/x.so", 0o600, false},
	} {
		if got := neededAuditReaches(c.rel, c.mode); got != c.want {
			t.Errorf("neededAuditReaches(%q, %v) = %v, want %v", c.rel, c.mode, got, c.want)
		}
	}
}
