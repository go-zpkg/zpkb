package buildscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A dependency built earlier in the SAME run is linked by `-L{{deps.X.prefix}}`
// but is not in the zpkx closure, so no loader path named it: curl's configure
// said "libs available at link-time are not available runtime" and perl's
// Configure died on `./try: error while loading shared libraries:
// libcrypt.so.1` (seed pass 1e). The script must put those prefixes on
// LD_LIBRARY_PATH.
func TestLoaderPathLineIsEmptyWithoutPrefixes(t *testing.T) {
	if got := loaderPathLine(nil); got != "" {
		t.Fatalf("no prefixes wrote %q", got)
	}
	if got := loaderPathLine([]string{""}); got != "" {
		t.Fatalf("an empty prefix wrote %q", got)
	}
}

func TestWrapExportsLinkPrefixesOnTheLoaderPathAfterTheEnvs(t *testing.T) {
	s := Wrap(WrapOptions{
		UserScript: "make", Target: linuxTgt(), Host: linuxTgt(),
		Provisioned: true, DepEnv: "LD_LIBRARY_PATH=/closure/lib",
		LinkPrefixes: []string{"/zpkg/x/v1-aaa", "/zpkg/y/v2-bbb"},
	})
	want := `export LD_LIBRARY_PATH="${LD_LIBRARY_PATH:+$LD_LIBRARY_PATH:}/zpkg/x/v1-aaa/lib:/zpkg/x/v1-aaa/lib64:/zpkg/y/v2-bbb/lib:/zpkg/y/v2-bbb/lib64"`
	at, env := strings.Index(s, want), strings.Index(s, "eval 'LD_LIBRARY_PATH=/closure/lib'")
	if at < 0 || env < 0 || at < env {
		t.Fatalf("link prefixes must follow the env eval (at=%d env=%d):\n%s", at, env, s)
	}
	// control: nothing asked, nothing exported by this mechanism.
	if s := Wrap(WrapOptions{UserScript: "make", Target: linuxTgt(), Host: linuxTgt()}); strings.Contains(s, "LD_LIBRARY_PATH") {
		t.Fatalf("a script with no link prefixes touches the loader path:\n%s", s)
	}
}

// TestWrapRunsAProgramLinkedAgainstALibraryOfTheSameRun is the failure itself:
// a shared library staged in a prefix that is on the link line only, a program
// linked against it WITHOUT an rpath, and the build script running that
// program. The control run with no LinkPrefixes must fail to load it, so the
// pass below is about the export and not about the host's loader.
func TestWrapRunsAProgramLinkedAgainstALibraryOfTheSameRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("LD_LIBRARY_PATH is the loader path on linux only")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no cc on PATH")
	}
	root := t.TempDir()
	prefix := filepath.Join(root, "dep", "v1-hash")
	if err := os.MkdirAll(filepath.Join(prefix, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	lib := write("dep.c", "int dep_answer(void){return 42;}\n")
	main := write("main.c", "#include <stdio.h>\nint dep_answer(void);\nint main(void){printf(\"%d\\n\",dep_answer());return 0;}\n")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
			t.Fatalf("cc %v: %v\n%s", args, err, out)
		}
	}
	run("-shared", "-fPIC", "-o", filepath.Join(prefix, "lib", "libdep.so"), lib)
	prog := filepath.Join(root, "prog")
	run("-o", prog, main, "-L"+filepath.Join(prefix, "lib"), "-ldep")

	exec1 := func(link []string) (string, error) {
		home := filepath.Join(root, "home")
		script := Wrap(WrapOptions{
			UserScript: prog, Target: linuxTgt(), Host: linuxTgt(),
			Home: home, SrcRoot: root, LinkPrefixes: link, Provisioned: true,
		})
		sh := write("build.sh", script)
		cmd := exec.Command("bash", sh)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := exec1(nil); err == nil {
		t.Fatalf("control: the program ran without the prefix on the loader path, so the pass below proves nothing:\n%s", out)
	}
	out, err := exec1([]string{prefix})
	if err != nil || !strings.Contains(out, "42") {
		t.Fatalf("the program linked against a same-run library did not run: %v\n%s", err, out)
	}
}

// A spec holding a space is ONE element of the closure handed to zpkx, never two:
// the second half became its own argv word (`zpkx: >=9: ... contains '>'`).
func TestSpecsKeepASpecWithASpaceWhole(t *testing.T) {
	o := WrapOptions{
		ToolDeps: []string{"cmake.org >=3.20", "python.org>=3", "gnu.org/make"},
		Deps:     []string{"tcl-lang.org/tk >=9"},
		Target:   darwinTgt(), Host: darwinTgt(),
	}
	if got := strings.Join(o.ToolSpecs(), "|"); got != "cmake.org >=3.20|python.org>=3|gnu.org/make" {
		t.Errorf("ToolSpecs = %q", got)
	}
	if got := o.DepSpecs(); len(got) == 0 || got[0] != "tcl-lang.org/tk >=9" {
		t.Errorf("DepSpecs = %q", got)
	}
	if got := specsOf(`"+a b" "+c"`); len(got) != 2 || got[0] != "a b" || got[1] != "c" {
		t.Errorf("specsOf = %q", got)
	}
}
