package build

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/config"
	"github.com/go-zpkg/zpkb/target"
)

// go-zpkg/zpkb#575: {{prefix}} is the FINAL prefix, so every path configure
// compiles in is right; staging is DESTDIR's job (GNU Coding Standards §7.2.4).
func TestPrefixIsTheFinalOneAndDestdirIsTheStage(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	var script string
	realRun := r.Run
	r.Run = func(path string, e []string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		script = string(b)
		return realRun(path, e)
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

// While the build runs the final prefix is a symlink to the stage, so a step
// after `make install` that reads or writes {{prefix}} sees the staged files
// (ncurses' `sed -i *.pc`, pcre2's `sed pcre2-config`, seed pass 1l); once it
// is over the prefix is the renamed REAL directory, not the link.
func TestThePrefixIsTheStageWhileBuildingAndARealDirectoryAfter(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	var linkTarget string
	r.Run = func(string, []string) error {
		var err error
		if linkTarget, err = os.Readlink(r.Install); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(r.BuildInstall, "bin"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(r.BuildInstall, "bin", "tool"), []byte("s"), 0o755); err != nil {
			return err
		}
		// a write straight at the prefix lands in the same tree
		if err := os.MkdirAll(filepath.Join(r.Install, "share"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(r.Install, "share", "direct"), []byte("d"), 0o644)
	}
	res, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	if linkTarget != r.BuildInstall {
		t.Errorf("the prefix pointed at %q during the build, want the stage %q", linkTarget, r.BuildInstall)
	}
	if fi, err := os.Lstat(res.Install); err != nil || !fi.IsDir() {
		t.Fatalf("the prefix after the build is not a real directory: %v %v", fi, err)
	}
	for _, f := range []string{"bin/tool", "share/direct"} {
		if _, err := os.Stat(filepath.Join(res.Install, f)); err != nil {
			t.Errorf("%s missing after the swap: %v", f, err)
		}
	}
	if _, err := os.Stat(res.Install + "+builddir"); err == nil {
		t.Error("the staging directory was left behind")
	}
}

// A failed build must not leave the link where the next build, or the rootfs,
// will find a prefix that points nowhere.
func TestAFailedBuildLeavesNoPrefixLink(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error { return errors.New("boom") }
	if _, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, ""); err == nil {
		t.Fatal("the build did not fail")
	}
	if _, err := os.Lstat(r.Install); err == nil {
		t.Error("a link was left at the final prefix")
	}
}

// A prefix that is already a real directory (a same-hash rebuild) is never
// replaced by a link: a recipe that ignores DESTDIR writes it in place.
func TestADestdirBlindRecipeOverAnExistingPrefixInstallsInPlace(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	install := seedInstall(t, "acme.org/tool", tgt)
	r := okRunner("acme.org/tool", tgt)
	var wasLink bool
	r.Run = func(string, []string) error {
		fi, err := os.Lstat(r.Install)
		wasLink = err == nil && fi.Mode()&os.ModeSymlink != 0
		return os.WriteFile(filepath.Join(r.Install, "tool"), []byte("x"), 0o755)
	}
	res, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Install != install || wasLink {
		t.Errorf("install = %q (want %q), prefix was a link during the build: %v", res.Install, install, wasLink)
	}
	if _, err := os.Stat(filepath.Join(install, "tool")); err != nil {
		t.Errorf("the directly written file is gone: %v", err)
	}
	if _, err := os.Stat(install + "+builddir"); err == nil {
		t.Error("the staging directory was left behind")
	}
}

// A build step that succeeds but installs nothing is refused, whether the
// stage was made by the recipe or only by the prefix link, and leaves neither
// a prefix nor a staging directory behind.
func TestABuildThatInstallsNothingIsRefused(t *testing.T) {
	for name, run := range map[string]func(r *Runner) func(string, []string) error{
		"empty stage dir": func(r *Runner) func(string, []string) error {
			return func(string, []string) error { return os.MkdirAll(r.BuildInstall, 0o755) }
		},
		"nothing at all": func(*Runner) func(string, []string) error {
			return func(string, []string) error { return nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			tenv(t)
			tgt := target.Target{Platform: "linux", Arch: "x86-64"}
			r := okRunner("acme.org/tool", tgt)
			r.Run = run(r)
			_, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
			if err == nil || !strings.Contains(err.Error(), "installed nothing") {
				t.Fatalf("err = %v, want the empty stage refused", err)
			}
			if _, err := os.Lstat(r.Install); err == nil {
				t.Error("a prefix was left behind")
			}
			if _, err := os.Stat(r.Install + "+builddir"); err == nil {
				t.Error("the staging directory was left behind")
			}
		})
	}
}

// A stage with a file in it still installs, and an empty stage over a prefix
// that already exists is never renamed on top of it.
func TestANonEmptyStageStillInstallsAndAnEmptyOneSparesALivePrefix(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.Run = func(string, []string) error {
		if err := os.MkdirAll(filepath.Join(r.BuildInstall, "bin"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(r.BuildInstall, "bin", "tool"), []byte("x"), 0o755)
	}
	res, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(res.Install, "bin", "tool")); err != nil {
		t.Fatalf("the staged file did not land: %v", err)
	}
	// same-hash rebuild whose recipe made an empty stage: the live prefix stays
	r2 := okRunner("acme.org/tool", tgt)
	r2.Run = func(string, []string) error { return os.MkdirAll(r2.BuildInstall, 0o755) }
	if _, err := r2.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(res.Install, "bin", "tool")); err != nil {
		t.Errorf("the live prefix was replaced by an empty stage: %v", err)
	}
}

// If the prefix cannot be linked to the stage the build stops there and says
// so, rather than running a recipe whose {{prefix}} names nothing.
func TestABuildThatCannotLinkThePrefixStopsBeforeRunning(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	install := seedInstall(t, "acme.org/tool", tgt)
	defer func() { osStat = os.Stat }()
	// the prefix is reported absent while a directory really stands there
	osStat = func(p string) (os.FileInfo, error) {
		if p == install {
			return nil, os.ErrNotExist
		}
		return os.Stat(p)
	}
	r := okRunner("acme.org/tool", tgt)
	ran := false
	r.Run = func(string, []string) error { ran = true; return nil }
	_, err := r.Build(okRecipe(), "acme.org/tool", "*", tgt, tgt, "")
	if err == nil || !strings.Contains(err.Error(), "stage install") {
		t.Errorf("err = %v, want a stage install refusal", err)
	}
	if ran {
		t.Error("the recipe ran without a linked prefix")
	}
}

// Each step of linking the prefix to the stage reports its own failure rather
// than carrying on with a half-made link. A plain file stands where a
// directory is needed.
func TestLinkPrefixToStageRefusesEachStepThatFails(t *testing.T) {
	file := func(t *testing.T) string {
		p := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("stage cannot be made", func(t *testing.T) {
		root := t.TempDir()
		blocker := file(t)
		p := config.Paths{BuildInstall: filepath.Join(blocker, "stage"), Install: filepath.Join(root, "p", "x")}
		if _, err := linkPrefixToStage(p); err == nil {
			t.Error("no error")
		}
	})
	t.Run("prefix parent cannot be made", func(t *testing.T) {
		root := t.TempDir()
		blocker := file(t)
		p := config.Paths{BuildInstall: filepath.Join(root, "stage"), Install: filepath.Join(blocker, "x")}
		_, err := linkPrefixToStage(p)
		// the mkdir of the parent refuses, not the symlink after it
		var pe *fs.PathError
		if !errors.As(err, &pe) || pe.Op != "mkdir" {
			t.Errorf("err = %v, want the parent's mkdir to refuse", err)
		}
	})
	t.Run("prefix already exists", func(t *testing.T) {
		root := t.TempDir()
		p := config.Paths{BuildInstall: filepath.Join(root, "stage"), Install: filepath.Join(root, "x")}
		if err := os.Mkdir(p.Install, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := linkPrefixToStage(p); err == nil {
			t.Error("no error")
		}
		if fi, err := os.Lstat(p.Install); err != nil || !fi.IsDir() {
			t.Errorf("the existing directory was disturbed: %v %v", fi, err)
		}
	})
}

// The reported idiom, end to end under a real shell: install under DESTDIR,
// then edit through {{prefix}}.
func TestAStepAfterInstallEditsThePrefixThatWasInstalled(t *testing.T) {
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	// A zpkx that provisions nothing: the script only needs it to answer.
	r.ZpkxBin = filepath.Join(t.TempDir(), "pkgx")
	if err := os.WriteFile(r.ZpkxBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Run = func(path string, _ []string) error {
		out, err := exec.Command(sh, path).CombinedOutput()
		if err != nil {
			t.Logf("%s", out)
		}
		return err
	}
	rec := okRecipe()
	rec.Dependencies = nil
	rec.Build = map[string]any{"script": []any{
		`mkdir -p "$DESTDIR{{prefix}}/lib/pkgconfig"`,
		`echo 'libdir=OLD' > "$DESTDIR{{prefix}}/lib/pkgconfig/a.pc"`,
		`cd {{prefix}}/lib && sed -i.bak 's/OLD/NEW/' pkgconfig/*.pc`,
	}}
	res, err := r.Build(rec, "acme.org/tool", "*", tgt, tgt, "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(res.Install, "lib", "pkgconfig", "a.pc"))
	if err != nil || strings.TrimSpace(string(b)) != "libdir=NEW" {
		t.Errorf("a.pc = %q, %v", b, err)
	}
}
