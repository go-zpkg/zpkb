package buildscript

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runTestScript renders a provisioned test script for user and runs it under
// bash, returning stderr and the exit status.
func runTestScript(t *testing.T, user string) (string, int) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	s := WrapTest(TestWrapOptions{
		UserScript: user, Provisioned: true, Env: "FOO='1'", BashPath: bash,
		Home: filepath.Join(dir, "home"), Sandbox: filepath.Join(dir, "box"),
		Host: linuxHost(),
	})
	p := filepath.Join(dir, "t.sh")
	if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, p)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return stderr.String(), code
}

// A failing assertion is named with its command and status, and the exit
// status of the test is still the command's.
func TestWrapTestNamesTheFailingCommand(t *testing.T) {
	out, code := runTestScript(t, "true\ntest 1 = 1\ngrep -q needle /dev/null\ntrue")
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(out, "zpkb test: line ") || !strings.Contains(out, "exited 1: grep -q needle /dev/null") {
		t.Errorf("the failing command is not named:\n%s", out)
	}
}

// A test that passes, or whose failures are all handled, prints nothing: the
// trace must not contaminate a stderr capture.
func TestWrapTestSaysNothingWhenNothingFailsAtTopLevel(t *testing.T) {
	out, code := runTestScript(t, "false || true\nif false; then :; fi\nx=$(false || echo ok 2>&1)\n! false\ntest \"$x\" = ok")
	if code != 0 || out != "" {
		t.Errorf("exit = %d, stderr = %q; want 0 and nothing", code, out)
	}
}
