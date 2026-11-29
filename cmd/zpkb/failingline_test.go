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
}
