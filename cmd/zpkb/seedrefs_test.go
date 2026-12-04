package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// seedStore lays out a store with one seed prefix and one ordinary one.
func seedRefsStore(t *testing.T) (zpkgDir, seed, closure string) {
	t.Helper()
	zpkgDir = filepath.Join(t.TempDir(), "zpkg")
	seed = filepath.Join(zpkgDir, "gnu.org/glibc", "v2.44.0-hseedseedseedseeds")
	closure = filepath.Join(zpkgDir, "gnu.org/glibc", "v2.44.0-hclosureclosureclos")
	touchFile(t, filepath.Join(seed, "lib/glibc-2.44/ld-linux-x86-64.so.2"))
	touchFile(t, filepath.Join(closure, "lib/ld-linux-x86-64.so.2"))
	if err := os.WriteFile(filepath.Join(seed, artifact.SeedMarkerName), []byte("sha256:"+seedSum+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	return
}

func TestSeedPrefixesFindsOnlyMarkedOnes(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	got, err := seedPrefixes(zpkgDir)
	if err != nil || len(got) != 1 || got[0] != seed {
		t.Fatalf("seedPrefixes = %v, %v; want [%s]", got, err, seed)
	}
	if got, err := seedPrefixes(filepath.Join(t.TempDir(), "absent")); err != nil || len(got) != 0 {
		t.Errorf("a missing store = %v, %v; want none", got, err)
	}
}

func TestRefuseSeedReferences(t *testing.T) {
	zpkgDir, seed, closure := seedRefsStore(t)
	prefixes := []string{seed}
	guestSeed := guestPath(seed, zpkgDir)

	for name, tc := range map[string]struct {
		write func(t *testing.T, p string)
		want  string // "" = accepted
	}{
		"interp is the seed's loader": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestSeed+"/lib/glibc-2.44/ld-linux-x86-64.so.2")
		}, "PT_INTERP"},
		"interp is the seed's loader by host path": {func(t *testing.T, p string) {
			writeELFInterp(t, p, seed+"/lib/glibc-2.44/ld-linux-x86-64.so.2")
		}, "PT_INTERP"},
		"runpath under the seed": {func(t *testing.T, p string) {
			writeELFRunpath(t, p, "$ORIGIN/../lib:"+guestSeed+"/lib", "libc.so.6")
		}, "RUNPATH"},
		"interp is the closure's loader": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestPath(closure, zpkgDir)+"/lib/ld-linux-x86-64.so.2")
		}, ""},
		"a sibling whose name merely starts like the seed's": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestSeed+"x/lib/ld.so")
		}, ""},
		"a script that names the seed": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("#!/bin/sh\nexec "+guestSeed+"/bin/x\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "the text names"},
		"a text that names a sibling of the seed": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("libdir='"+guestSeed+"x/lib'\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ""},
		"an ELF whose headers are clean but whose data mentions the seed": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestPath(closure, zpkgDir)+"/lib/ld-linux-x86-64.so.2")
			fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer fh.Close()
			if _, err := fh.WriteString("\x00search dir " + guestSeed + "/lib\x00"); err != nil {
				t.Fatal(err)
			}
		}, ""},
		"a text that names the closure": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("libdir='"+guestPath(closure, zpkgDir)+"/lib'\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ""},
		"interp spelled with // and ..": {func(t *testing.T, p string) {
			writeELFInterp(t, p, strings.Replace(guestSeed, "/zpkg/", "//zpkg/x/../", 1)+"/lib/ld.so")
		}, "PT_INTERP"},
		"runpath through $ORIGIN climbing nowhere near the seed and a dotted seed": {func(t *testing.T, p string) {
			writeELFRunpath(t, p, "$ORIGIN/../lib:"+guestSeed+"/./lib/../lib", "libc.so.6")
		}, "RUNPATH"},
		"not an ELF and not naming anything": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			install := t.TempDir()
			if err := os.MkdirAll(filepath.Join(install, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.write(t, filepath.Join(install, "bin", "tool"))
			var err error
			noPanic(t, func() { err = refuseSeedReferences(install, zpkgDir, prefixes) })
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "bin/tool")):
				t.Errorf("err = %v, want a refusal naming bin/tool and %s", err, tc.want)
			}
		})
	}

	if err := refuseSeedReferences(t.TempDir(), zpkgDir, nil); err != nil {
		t.Errorf("no seed prefix, nothing to refuse: %v", err)
	}
}

func TestSeededPassIsNotGatedBySeedReferences(t *testing.T) {
	f := &factory{seeded: true}
	if err := f.refuseSeedRefs(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// noPanic runs fn and reports a panic as a failed assertion: a guard whose
// removal crashes the code after it is held by the crash, not by a test, and a
// crash takes every other test of the binary down with it.
func noPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("panicked: %v", r)
		}
	}()
	fn()
}

// denied makes p unreadable for the test and restores it so TempDir can go.
func denied(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	if _, err := os.ReadFile(p); err == nil {
		if _, err := os.ReadDir(p); err == nil {
			t.Skip("permissions are not enforced here (running as root?)")
		}
	}
}

func TestSeedPrefixesRefusesWhatItCannotRead(t *testing.T) {
	// The store is not a directory: not "absent", so not "no prefix is marked".
	file := filepath.Join(t.TempDir(), "zpkg")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := seedPrefixes(file); err == nil {
		t.Errorf("a store that is a file answered %v", got)
	}

	// A marker that cannot be read, in a version directory.
	zpkgDir, seed, _ := seedRefsStore(t)
	marker := filepath.Join(seed, artifact.SeedMarkerName)
	denied(t, marker)
	if got, err := seedPrefixes(zpkgDir); err == nil {
		t.Errorf("an unreadable marker answered %v", got)
	}

	// A project directory that cannot be listed.
	zpkgDir2 := filepath.Join(t.TempDir(), "zpkg")
	proj := filepath.Join(zpkgDir2, "gnu.org", "glibc")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	denied(t, proj)
	if got, err := seedPrefixes(zpkgDir2); err == nil {
		t.Errorf("an unlistable project directory answered %v", got)
	}
}

func TestRefuseSeedReferencesRefusesWhatItCannotRead(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	install := t.TempDir()
	locked := filepath.Join(install, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	denied(t, locked)
	err := refuseSeedReferences(install, zpkgDir, []string{seed})
	if err == nil || !strings.Contains(err.Error(), "scan") {
		t.Errorf("an unreadable directory of the output passed: %v", err)
	}
}

// A symlink is not a file of the output: whatever it points at is somebody
// else's. Reading through it would blame the output for the target.
func TestRefuseSeedReferencesDoesNotFollowSymlinks(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	outside := filepath.Join(t.TempDir(), "elf")
	writeELFInterp(t, outside, guestPath(seed, zpkgDir)+"/lib/ld.so")
	install := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(install, "link")); err != nil {
		t.Fatal(err)
	}
	if err := refuseSeedReferences(install, zpkgDir, []string{seed}); err != nil {
		t.Errorf("a symlink was followed: %v", err)
	}
}

// A symlink is not followed, but where it points is a reference of the output.
func TestRefuseSeedReferencesRefusesASymlinkIntoTheSeed(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	install := t.TempDir()
	for name, target := range map[string]string{
		"abs":      guestPath(seed, zpkgDir) + "/lib/ld.so",
		"abs-host": seed + "/lib/ld.so",
	} {
		if err := os.Symlink(target, filepath.Join(install, name)); err != nil {
			t.Fatal(err)
		}
	}
	err := refuseSeedReferences(install, zpkgDir, []string{seed})
	if err == nil || !strings.Contains(err.Error(), "abs: symlink") || !strings.Contains(err.Error(), "abs-host: symlink") {
		t.Errorf("err = %v, want both symlinks named", err)
	}
	// A dangling or relative link that stays inside the output is fine.
	install2 := t.TempDir()
	if err := os.Symlink("lib/missing", filepath.Join(install2, "rel")); err != nil {
		t.Fatal(err)
	}
	if err := refuseSeedReferences(install2, zpkgDir, []string{seed}); err != nil {
		t.Errorf("a relative link inside the output was refused: %v", err)
	}
}

// A regular file that cannot be read cannot be judged: refused, never "clean".
func TestRefuseSeedReferencesRefusesAFileItCannotRead(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	install := t.TempDir()
	f := filepath.Join(install, "share.la")
	if err := os.WriteFile(f, []byte("libdir=/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	denied(t, f)
	err := refuseSeedReferences(install, zpkgDir, []string{seed})
	if err == nil || !strings.Contains(err.Error(), "scan") {
		t.Errorf("an unreadable file passed: %v", err)
	}
}

// Opened but not readable (a directory reads as EISDIR): an error, not "names nothing".
func TestTextNamesSeedReportsAReadFailure(t *testing.T) {
	if f, err := textNamesSeed(t.TempDir(), []string{"/zpkg/x"}); err == nil {
		t.Errorf("a read failure answered %q", f)
	}
}

func TestRefuseSeedReferencesRefusesALinkItCannotRead(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	install := t.TempDir()
	if err := os.Symlink("x", filepath.Join(install, "l")); err != nil {
		t.Fatal(err)
	}
	old := readlink
	t.Cleanup(func() { readlink = old })
	readlink = func(string) (string, error) { return "", errors.New("gone") }
	err := refuseSeedReferences(install, zpkgDir, []string{seed})
	if err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("an unreadable link passed: %v", err)
	}
}

// The factory half: the store is ZPKG_DIR, a seeded pass is not gated, and an
// unseeded pass is refused for an output that names a seed prefix.
func TestFactoryGateRefusesAnOutputNamingTheSeed(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	t.Setenv("ZPKG_DIR", zpkgDir)
	install := t.TempDir()
	if err := os.MkdirAll(filepath.Join(install, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeELFInterp(t, filepath.Join(install, "bin", "tool"), guestPath(seed, zpkgDir)+"/lib/glibc-2.44/ld-linux-x86-64.so.2")

	if err := (&factory{seeded: false}).refuseSeedRefs(install); err == nil || !strings.Contains(err.Error(), "PT_INTERP") {
		t.Errorf("unseeded: err = %v, want a PT_INTERP refusal", err)
	}
	if err := (&factory{seeded: true}).refuseSeedRefs(install); err != nil {
		t.Errorf("a seeded pass was gated: %v", err)
	}
	// A store that cannot be read is a refusal, not "no seed prefix".
	file := filepath.Join(t.TempDir(), "zpkg")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZPKG_DIR", file)
	if err := (&factory{}).refuseSeedRefs(install); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("an unreadable store passed: %v", err)
	}
}
