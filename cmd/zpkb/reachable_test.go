package main

import (
	"archive/tar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

func TestReachableFiles(t *testing.T) {
	f := func(name string, mode uint32) reachEntry {
		return reachEntry{name: name, kind: reachFile, mode: os.FileMode(mode)}
	}
	s := func(name, link string) reachEntry { return reachEntry{name: name, kind: reachSymlink, link: link} }
	h := func(name, link string) reachEntry { return reachEntry{name: name, kind: reachHardlink, link: link} }
	chain := []reachEntry{s("lib/a.so", "b.so")}
	for i := 0; i < maxLinkHops; i++ { // one hop more than the bound allows
		chain = append(chain, s("lib/"+strings.Repeat("x", i+1)+".so", "lib/"+strings.Repeat("x", i+2)+".so"))
	}
	for _, c := range []struct {
		name string
		es   []reachEntry
		want []string
	}{
		{"executable anywhere", []reachEntry{f("src/t/x.so_", 0o755), f("src/t/y.so_", 0o644)}, []string{"src/t/x.so_"}},
		{"kept unreadable mode", []reachEntry{{name: "src/t/z", kind: reachFile, keep: true}}, []string{"src/t/z"}},
		{"under lib", []reachEntry{f("lib/l.so", 0o644)}, []string{"lib/l.so"}},
		{"one hop", []reachEntry{f("opt/r.so", 0o644), s("lib/l.so", "../opt/r.so")}, []string{"opt/r.so"}},
		{"two hops", []reachEntry{f("opt/x/real/l.so", 0o644), s("opt/x/hop.so", "real/l.so"), s("lib/l.so", "../opt/x/hop.so")}, []string{"opt/x/real/l.so"}},
		{"hard link", []reachEntry{f("opt/r.so", 0o644), h("lib/l.so", "opt/r.so")}, []string{"opt/r.so"}},
		{"link outside lib", []reachEntry{f("opt/r.so", 0o644), s("share/l.so", "../opt/r.so")}, nil},
		{"absolute", []reachEntry{f("opt/r.so", 0o644), s("lib/l.so", "/opt/r.so")}, nil},
		{"escapes the root", []reachEntry{s("lib/l.so", "../../r.so")}, nil},
		{"link to the root", []reachEntry{s("lib/l.so", "..")}, nil},
		{"dangling", []reachEntry{s("lib/l.so", "absent")}, nil},
		{"loop", []reachEntry{s("lib/a.so", "b.so"), s("lib/b.so", "a.so")}, nil},
		{"too long a chain", chain, nil},
		{"link to a link to nothing regular", []reachEntry{s("lib/a.so", "b.so"), {name: "lib/b.so", kind: reachSymlink}}, nil},
		{"one target, two links", []reachEntry{f("opt/r.so", 0o644), s("lib/a.so", "../opt/r.so"), s("lib/b.so", "../opt/r.so")}, []string{"opt/r.so"}},
	} {
		if got := reachableFiles(c.es); !slices.Equal(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// The two sides judge the same layout the same way: the audit over an install
// tree, the announcement over the tarball of it (reviews of #623).
func TestAuditAndPublishReachTheSameFiles(t *testing.T) {
	both := []string{"libnowhere.so.9", "libc.so.6"} // the audit refuses the first, publish announces the second
	elf := elfNeeding(t, both...)
	real := modeEntry{name: "opt/x/real/libx.so.1", mode: 0o644, data: elf}
	sym := func(name, link string) modeEntry {
		return modeEntry{name: name, typ: tar.TypeSymlink, link: link, mode: 0o777}
	}
	for _, c := range []struct {
		name string
		es   []modeEntry
		want bool
	}{
		{"fixture outside lib", []modeEntry{real}, false},
		{"one hop", []modeEntry{real, sym("lib/libx.so.1", "../opt/x/real/libx.so.1")}, true},
		{"two hops", []modeEntry{real, sym("opt/x/hop.so", "real/libx.so.1"), sym("lib/libx.so.1", "../opt/x/hop.so")}, true},
		{"hard link", []modeEntry{real, {name: "lib/libx.so.1", typ: tar.TypeLink, link: "opt/x/real/libx.so.1", mode: 0o644}}, true},
		{"absolute link", []modeEntry{real, sym("lib/libx.so.1", "/opt/x/real/libx.so.1")}, false},
		{"loop", []modeEntry{real, sym("lib/a.so", "b.so"), sym("lib/b.so", "a.so")}, false},
		{"escape", []modeEntry{real, sym("lib/libx.so.1", "../../../elsewhere")}, false},
		{"symlinked directory", []modeEntry{real, sym("opt/dirlink", "x/real"), sym("lib/libx.so.1", "../opt/dirlink/libx.so.1")}, false},
	} {
		store := t.TempDir()
		install := filepath.Join(store, "app.example", "v1-aa")
		for _, e := range c.es {
			p := filepath.Join(install, filepath.FromSlash(e.name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			var err error
			switch e.typ {
			case tar.TypeSymlink:
				err = os.Symlink(filepath.FromSlash(e.link), p)
			case tar.TypeLink:
				err = os.Link(filepath.Join(install, filepath.FromSlash(e.link)), p)
			default:
				if err = os.WriteFile(p, e.data, 0o644); err == nil {
					err = os.Chmod(p, os.FileMode(e.mode))
				}
			}
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		audited := hasCode(auditNeeded(install, store, nil, nil, nil), codeNeededUndeclared)
		deps, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(tarModeBytes(c.es)), artifact.ExtTarGz, fullToolchain)
		published := len(deps) > 0
		if err != nil || audited != c.want || published != c.want {
			t.Errorf("%s: audit reports %v, publish announces %v (%v); want %v on both", c.name, audited, deps, err, c.want)
		}
	}
}

// Only regular files are listed and counted: a directory with an execute bit is
// not a file to read and does not count against the cap on files.
func TestAuditIgnoresDirectoriesAndDevices(t *testing.T) {
	old := neededMaxFiles
	defer func() { neededMaxFiles = old }()
	neededMaxFiles = 1
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	if err := os.MkdirAll(filepath.Join(install, "bin", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeELFNeeded(t, filepath.Join(install, "lib", "libx.so.1"), "libc.so.6")
	got := auditNeeded(install, store, nil, nil, nil)
	if hasCode(got, codeNeededUnreadable) {
		t.Errorf("directories must neither count nor be read: %q", got)
	}
}

// A tree that cannot be listed at all hands the walk a nil entry.
func TestAuditOfAMissingTreeDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a missing install tree must not panic the audit: %v", r)
		}
	}()
	store := t.TempDir()
	_ = auditNeeded(filepath.Join(store, "app.example", "absent"), store, nil, nil, nil)
}

// A versioned library and its soname link name one file: it is read once, so
// the cap on ELF files counts files, not names (review of #623).
func TestALibraryAndItsLinkCountOnce(t *testing.T) {
	old := neededMaxELFs
	defer func() { neededMaxELFs = old }()
	neededMaxELFs = 1
	es := []modeEntry{
		{name: "lib/libx.so.1.0", mode: 0o644, data: elfNeeding(t, "libc.so.6")},
		{name: "lib/libx.so.1", typ: tar.TypeSymlink, link: "libx.so.1.0", mode: 0o777},
	}
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "lib", "libx.so.1.0"), "libc.so.6")
	if err := os.Symlink("libx.so.1.0", filepath.Join(install, "lib", "libx.so.1")); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, nil, nil, nil); hasCode(got, codeNeededUnreadable) {
		t.Errorf("audit: %q", got)
	}
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(tarModeBytes(es)), artifact.ExtTarGz, fullToolchain); err != nil {
		t.Errorf("publish: %v", err)
	}
}
