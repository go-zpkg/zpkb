package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/target"
)

// The test ERR trap, run by the interpreter the FACTORY uses (mvdan.cc/sh), over a
// multi-line script under `set -u`. Seed pass 1k printed `line 1 exited 1: ` with
// no command, and `BASH_COMMAND: unbound variable`, because the trap read two
// bash variables this interpreter does not provide (go-zpkg/zpkb#572).
func TestTestScriptNamesTheRealFailingLineUnderTheFactoryInterpreter(t *testing.T) {
	dir := t.TempDir()
	user := "set -u\nx=1\ntrue\ntest \"$x\" = 1\ngrep -q needle /dev/null\necho unreachable\n"
	s := buildscript.WrapTest(buildscript.TestWrapOptions{
		UserScript: user, Provisioned: true, Env: "FOO='1'", BashPath: "/bin/bash",
		Home: filepath.Join(dir, "home"), Sandbox: filepath.Join(dir, "box"),
		Host: target.Target{Platform: "linux", Arch: "x86-64"},
	})
	want := 0
	for i, l := range strings.Split(s, "\n") {
		if l == "grep -q needle /dev/null" {
			want = i + 1
		}
	}
	if want < 5 {
		t.Fatalf("failing line not found in the generated script:\n%s", s)
	}
	p := filepath.Join(dir, "t.sh")
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := runBashLimited(0, &out, &out)(p, []string{"PATH=/usr/bin:/bin", "HOME=" + dir})
	if err == nil {
		t.Fatal("the script must fail")
	}
	got := out.String()
	if w := fmt.Sprintf("zpkb test: line %d exited 1: grep -q needle /dev/null", want); !strings.Contains(got, w) {
		t.Errorf("want %q in:\n%s", w, got)
	}
	if strings.Contains(got, "unbound variable") {
		t.Errorf("set -u tripped inside the trap:\n%s", got)
	}
	if n := strings.Count(got, "zpkb test: line"); n != 1 {
		t.Errorf("the failure was reported %d times, want once:\n%s", n, got)
	}
}

// A negated pipeline whose command fails is a success, and bash runs no ERR
// trap for it (the pass 1l grep log printed a false TEST FAIL for
// `! grep -q x file`). The factory interpreter must not report it either.
func TestANegatedFailureIsNotReported(t *testing.T) {
	for name, user := range map[string]string{
		"negated command":    "set -u\n! grep -q needle /dev/null\necho ok\n",
		"negated pipeline":   "set -u\n! grep -q needle /dev/null | cat\necho ok\n",
		"negated false":      "set -u\n! false\necho ok\n",
		"negated success":    "set -u\n! true\necho ok\n",
		"negated matching":   "set -u\n! echo x | grep -q x\necho ok\n",
		"negated in group":   "set -u\n{\n  ! grep -q needle /dev/null\n}\necho ok\n",
		"negated in if body": "set -u\nif true; then\n  ! grep -q needle /dev/null\nfi\necho ok\n",
		"negated at end":     "set -u\necho ok\n! grep -q needle /dev/null\n",
		"negated in and":     "set -u\ntrue && ! grep -q needle /dev/null\necho ok\n",
		"negated in fn":      "set -u\nf() {\n  ! grep -q needle /dev/null\n}\nf\necho ok\n",
		"negated in if":      "set -u\nif ! grep -q needle /dev/null; then echo none; fi\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := buildscript.WrapTest(buildscript.TestWrapOptions{
				UserScript: user, Provisioned: true, Env: "FOO='1'", BashPath: "/bin/bash",
				Home: filepath.Join(dir, "home"), Sandbox: filepath.Join(dir, "box"),
				Host: target.Target{Platform: "linux", Arch: "x86-64"},
			})
			p := filepath.Join(dir, "t.sh")
			if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if err := runBashLimited(0, &out, &out)(p, []string{"PATH=/usr/bin:/bin", "HOME=" + dir}); err != nil {
				t.Fatalf("the script must succeed: %v\n%s", err, out.String())
			}
			if strings.Contains(out.String(), "zpkb test: line") {
				t.Errorf("a negated command was reported as a failure:\n%s", out.String())
			}
		})
	}
}

// Seed pass 1l printed the report twice, the second naming the trap's own echo
// (`line 1 exited 1: echo zpkb test: line 89 …`): a failure inside a compound
// command or a function ends the enclosing statements too.
func TestAFailureIsReportedOnceWhateverEnclosesIt(t *testing.T) {
	for name, user := range map[string]string{
		"exit in an if":   "set -u\nif true; then\n  exit 1\nfi\n",
		"exit in a group": "set -u\n{\n  echo hi\n  exit 1\n}\n",
		"function":        "set -u\nf() {\n  false\n}\nf\n",
		"subshell":        "set -u\n(\n  false\n)\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := buildscript.WrapTest(buildscript.TestWrapOptions{
				UserScript: user, Provisioned: true, Env: "FOO='1'", BashPath: "/bin/bash",
				Home: filepath.Join(dir, "home"), Sandbox: filepath.Join(dir, "box"),
				Host: target.Target{Platform: "linux", Arch: "x86-64"},
			})
			p := filepath.Join(dir, "t.sh")
			if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if err := runBashLimited(0, &out, &out)(p, []string{"PATH=/usr/bin:/bin", "HOME=" + dir}); err == nil {
				t.Fatal("the script must fail")
			}
			got := out.String()
			if n := strings.Count(got, "zpkb test: line"); n != 1 {
				t.Errorf("reported %d times, want once:\n%s", n, got)
			}
			if strings.Contains(got, "exited 1: echo") || strings.Contains(got, "line 1 exited") {
				t.Errorf("the report names the trap itself:\n%s", got)
			}
		})
	}
}
