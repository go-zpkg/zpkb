package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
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
