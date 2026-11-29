package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/target"
)

// go-zpkg/zpkb#575: {{prefix}} is the FINAL prefix, so every path configure
// compiles in is right; staging is DESTDIR's job (GNU Coding Standards §7.2.4).
func TestPrefixIsTheFinalOneAndDestdirIsTheStage(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	var script string
	r.Run = func(path string, _ []string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		script = string(b)
		return os.MkdirAll(r.BuildInstall, 0o755)
	}
	rec := okRecipe()
	rec.Build = map[string]any{"script": []any{"./configure --prefix={{prefix}}"}}
	if _, err := r.Build(rec, "acme.org/tool", "*", tgt, tgt, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(script, "+builddir --") || strings.Contains(script, "--prefix="+r.Install+"+builddir") {
		t.Errorf("the prefix handed to configure is the staging one:\n%s", script)
	}
	if !strings.Contains(script, "./configure --prefix="+r.Install+"\n") {
		t.Errorf("configure was not given the final prefix %s:\n%s", r.Install, script)
	}
	if want := `export DESTDIR="` + r.Install + `+builddir"`; !strings.Contains(script, want) {
		t.Errorf("DESTDIR not exported (%s):\n%s", want, script)
	}
	if r.BuildInstall != r.Install+"+builddir"+r.Install {
		t.Errorf("BuildInstall = %q", r.BuildInstall)
	}
}

// A directly written FILE where the staged tree has a directory cannot be
// merged, and the build says so instead of shipping half a tree.
func TestAnUnmergeableStageIsRefused(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error {
		if err := os.MkdirAll(r.Install, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(r.Install, "bin"), []byte("file"), 0o644); err != nil {
			return err
		}
		return os.MkdirAll(filepath.Join(r.BuildInstall, "bin"), 0o755)
	}
	if _, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, ""); err == nil || !strings.Contains(err.Error(), "stage install") {
		t.Errorf("err = %v, want a stage install failure", err)
	}
}

func TestMergeTreeOfAMissingSourceFails(t *testing.T) {
	if err := mergeTree(filepath.Join(t.TempDir(), "absent"), t.TempDir()); err == nil {
		t.Error("mergeTree of a missing source returned nil")
	}
}

// A recipe that ignores DESTDIR (go build -o {{prefix}}/bin, pip --prefix) wrote
// straight to the final prefix: that is a complete install, not a failure.
func TestADestdirBlindRecipeInstallsInPlace(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error {
		if err := os.MkdirAll(filepath.Join(r.Install, "bin"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(r.Install, "bin", "tool"), []byte("x"), 0o755)
	}
	res, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(res.Install, "bin", "tool")); err != nil {
		t.Errorf("the directly written file is gone: %v", err)
	}
	if _, err := os.Stat(res.Install + "+builddir"); err == nil {
		t.Error("the staging directory was left behind")
	}
}

// Nothing under the stage and nothing at the final prefix is a build that
// installed nothing, and says so.
func TestABuildThatInstalledNothingIsRefused(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error { return nil }
	if _, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, ""); err == nil || !strings.Contains(err.Error(), "installed nothing") {
		t.Errorf("err = %v, want 'installed nothing'", err)
	}
}

// `mkdir -p {{prefix}}/share` before `make install` leaves BOTH trees: the staged
// files are folded into the directly written ones.
func TestAStagedInstallIsMergedWithDirectWrites(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error {
		if err := os.MkdirAll(filepath.Join(r.Install, "share"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(r.Install, "share", "direct"), []byte("d"), 0o644); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(r.BuildInstall, "bin"), 0o755); err != nil {
			return err
		}
		if err := os.Symlink("tool", filepath.Join(r.BuildInstall, "bin", "alias")); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(r.BuildInstall, "bin", "tool"), []byte("s"), 0o755)
	}
	res, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"share/direct", "bin/tool", "bin/alias"} {
		if _, err := os.Lstat(filepath.Join(res.Install, f)); err != nil {
			t.Errorf("%s missing after the merge: %v", f, err)
		}
	}
	if l, _ := os.Readlink(filepath.Join(res.Install, "bin", "alias")); l != "tool" {
		t.Errorf("symlink target = %q", l)
	}
}
