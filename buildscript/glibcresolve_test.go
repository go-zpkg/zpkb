package buildscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// resolveGlibc runs the REAL sysrootResolve lines under sh against a store and
// returns what a build would see in ZPKB_GLIBC_PREFIX and ZPKB_GLIBC_LIB.
func resolveGlibc(t *testing.T, zpkgDir string) (prefix, lib, stderr string, ok bool) {
	t.Helper()
	// The wrapper runs in a Linux build guest, whose sort has -V; a BSD host's may not.
	if !sortHasV("sort") {
		t.Skip("this host's sort has no -V (the wrapper's bkresolve needs it)")
	}
	script := strings.Join(sysrootResolve, "\n") + "\nprintf 'P=%s\\nL=%s\\n' \"$ZPKB_GLIBC_PREFIX\" \"$ZPKB_GLIBC_LIB\"\n"
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "ZPKG_DIR=" + zpkgDir}
	var se strings.Builder
	cmd.Stderr = &se
	out, err := cmd.Output()
	if err != nil {
		return "", "", se.String(), false
	}
	parts := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(parts) != 2 {
		t.Fatalf("unexpected output %q", out)
	}
	return strings.TrimPrefix(parts[0], "P="), strings.TrimPrefix(parts[1], "L="), se.String(), true
}

func sortHasV(name string) bool {
	return exec.Command(name, "-V", os.DevNull).Run() == nil
}

func TestSortHasVSaysNoForACommandThatCannotRun(t *testing.T) {
	if sortHasV(filepath.Join(t.TempDir(), "no-such-sort")) {
		t.Error("a command that does not exist has -V")
	}
}

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func record(t *testing.T, zpkgDir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(zpkgDir, BuildGlibcRecord), []byte(content+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGlibcLibLayouts(t *testing.T) {
	const ld = "ld-linux-x86-64.so.2"
	for _, c := range []struct {
		name, loader, wantSub string
	}{
		{"versioned sub-libdir (the seed glibc)", "lib/glibc-2.44/" + ld, "lib/glibc-2.44/"},
		{"loader in lib/ (our glibc)", "lib/" + ld, "lib/"},
		{"loader in lib64/ (stock x86-64)", "lib64/" + ld, "lib64/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			z := t.TempDir()
			pfx := filepath.Join(z, "gnu.org/glibc/v2.44.0-hAAAAAAAAAAAAAAAAA")
			touch(t, filepath.Join(pfx, c.loader))
			prefix, lib, _, ok := resolveGlibc(t, z)
			if !ok {
				t.Fatal("resolution failed")
			}
			if prefix != pfx+"/" {
				t.Errorf("prefix = %q, want %q", prefix, pfx+"/")
			}
			if lib != pfx+"/"+c.wantSub {
				t.Errorf("lib = %q, want %q", lib, pfx+"/"+c.wantSub)
			}
			if !filepath.IsAbs(lib) {
				t.Errorf("ZPKB_GLIBC_LIB %q is relative", lib)
			}
			// The same answer with a record, and the record changes nothing here.
			record(t, z, pfx)
			p2, l2, _, ok := resolveGlibc(t, z)
			if !ok || p2 != prefix || l2 != lib {
				t.Errorf("with a record: (%q, %q, ok=%v), want (%q, %q)", p2, l2, ok, prefix, lib)
			}
		})
	}
}

// Two glibcs staged: the seed's (older-sorting hash) and the closure's. The
// record names the closure's; without it the lookup takes the newest by sort,
// which is the very coin the record exists to stop tossing.
func TestGlibcTwoStagedUsesTheRecordedOne(t *testing.T) {
	z := t.TempDir()
	const ld = "ld-linux-x86-64.so.2"
	seed := filepath.Join(z, "gnu.org/glibc/v2.44.0-haaaaaaaaaaaaaaaaa")
	ours := filepath.Join(z, "gnu.org/glibc/v2.44.0-hzzzzzzzzzzzzzzzzz")
	touch(t, filepath.Join(seed, "lib/glibc-2.44", ld))
	touch(t, filepath.Join(ours, "lib", ld))

	// No record: the legacy behaviour, unchanged — the newest by `sort -V`.
	prefix, _, _, ok := resolveGlibc(t, z)
	if !ok || prefix != ours+"/" {
		t.Fatalf("no record: prefix = %q ok=%v, want %q", prefix, ok, ours+"/")
	}

	// Recorded: the OTHER one, which sort would never pick.
	record(t, z, seed)
	prefix, lib, _, ok := resolveGlibc(t, z)
	if !ok || prefix != seed+"/" || lib != seed+"/lib/glibc-2.44/" {
		t.Fatalf("recorded seed-side: (%q, %q, ok=%v)", prefix, lib, ok)
	}
	record(t, z, ours)
	prefix, lib, _, ok = resolveGlibc(t, z)
	if !ok || prefix != ours+"/" || lib != ours+"/lib/" {
		t.Fatalf("recorded closure-side: (%q, %q, ok=%v)", prefix, lib, ok)
	}
}

func TestGlibcRecordThatCannotBeHonouredStopsTheBuild(t *testing.T) {
	const ld = "ld-linux-x86-64.so.2"
	z := t.TempDir()
	ours := filepath.Join(z, "gnu.org/glibc/v2.44.0-hzzzzzzzzzzzzzzzzz")
	touch(t, filepath.Join(ours, "lib", ld))

	for _, c := range []struct{ name, rec string }{
		{"names a directory that does not exist", filepath.Join(z, "gnu.org/glibc/v9.9.9-hnone")},
		{"names a relative path", "gnu.org/glibc/v2.44.0-hzzzzzzzzzzzzzzzzz"},
		{"is empty", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			record(t, z, c.rec)
			_, _, se, ok := resolveGlibc(t, z)
			if ok {
				t.Fatal("the build went on with a record it could not honour (it would have fallen back to the newest glibc)")
			}
			if !strings.Contains(se, BuildGlibcRecord) {
				t.Errorf("stderr does not name the record: %q", se)
			}
		})
	}

	t.Run("names a glibc with no loader", func(t *testing.T) {
		bare := filepath.Join(z, "gnu.org/glibc/v2.44.0-hbare")
		touch(t, filepath.Join(bare, "include/stdio.h"))
		record(t, z, bare)
		_, _, se, ok := resolveGlibc(t, z)
		if ok {
			t.Fatal("an empty ZPKB_GLIBC_LIB was accepted for a recorded glibc")
		}
		if !strings.Contains(se, "no loader directory") {
			t.Errorf("stderr = %q", se)
		}
	})
}

func TestGlibcAbsentIsEmptyAndFine(t *testing.T) {
	prefix, lib, _, ok := resolveGlibc(t, t.TempDir())
	if !ok || prefix != "" || lib != "" {
		t.Fatalf("(%q, %q, ok=%v), want empty and ok", prefix, lib, ok)
	}
}
