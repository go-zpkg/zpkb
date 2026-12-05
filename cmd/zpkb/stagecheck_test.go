package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// stageCheck runs `zpkb stagecheck args…` and returns its exit code and stderr.
func stageCheck(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	rc := runStageCheck(args, &out, &errb)
	return rc, errb.String()
}

// wantLine asserts that stderr holds a refusal line for code that names file and
// expected, and that the line also carries the rule.
func wantLine(t *testing.T, stderr, code string, parts ...string) {
	t.Helper()
	for _, l := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(l, code+" file=") {
			continue
		}
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(l, p)
		}
		if ok {
			if !strings.Contains(l, "rule=") {
				t.Errorf("%s line has no rule: %s", code, l)
			}
			return
		}
	}
	t.Errorf("no %s line containing %q in:\n%s", code, parts, stderr)
}

func TestStageCheckPassesACleanRootfs(t *testing.T) {
	fakeStage(t)
	if rc, e := stageCheck(t); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
}

func TestStageCheckUsageIsExit2(t *testing.T) {
	if rc, _ := stageCheck(t, "--no-such-flag"); rc != 2 {
		t.Fatalf("rc = %d, want 2", rc)
	}
	var out, errb bytes.Buffer
	if rc := runStageCheck([]string{"--help"}, &out, &errb); rc != 0 || !strings.Contains(out.String(), "STAGE-") {
		t.Fatalf("help rc = %d, out %q", rc, out.String())
	}
}

func TestStageCheckUsesTheCallersOutAndDoesNotRemoveIt(t *testing.T) {
	fakeStage(t)
	dir := t.TempDir()
	if rc, e := stageCheck(t, "--out", dir); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "zpkg")); err != nil {
		t.Errorf("--out was not used: %v", err)
	}
}

func TestStageCheckScratchIsRemoved(t *testing.T) {
	fakeStage(t)
	var seen string
	old := installFor
	installFor = func(r artifact.Resolved, zpkgDir, osn, arch string) (bool, error) {
		seen = filepath.Dir(zpkgDir)
		return old(r, zpkgDir, osn, arch)
	}
	t.Cleanup(func() { installFor = old })
	if rc, e := stageCheck(t); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Errorf("scratch rootfs %s was left behind (%v)", seen, err)
	}
}

func TestStageCheckClosureUnresolved(t *testing.T) {
	fakeStage(t)
	resolveClosureFor = func(map[string]string, string, string) ([]artifact.Resolved, error) {
		return nil, errors.New("GET versions.txt: Not Found")
	}
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeClosureUnresolved, "linux/aarch64")
}

func TestStageCheckInstallFailed(t *testing.T) {
	fakeStage(t)
	installFor = func(artifact.Resolved, string, string, string) (bool, error) {
		return false, errors.New("unpack: unexpected EOF")
	}
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeInstallFailed, "gnu.org/glibc", "unexpected EOF")
}

func TestStageCheckLoaderNameUnknown(t *testing.T) {
	fakeStage(t)
	findLoaderFor = func(string, string) string { return "" }
	rc, e := stageCheck(t, "--platform", "linux/ppc64le")
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeLoaderNameUnknown, "ppc64le")
}

// Seed pass 2z, 2026-12-04: "builder: no x86-64 loader (ld-linux-x86-64.so.2)
// in the staged glibc" — a run paid for the closure, then said it.
func TestStageCheckLoaderAbsent(t *testing.T) {
	fakeStage(t)
	findLoaderFor = func(string, string) string { return "" }
	rc, e := stageCheck(t, "--platform", "linux/x86-64")
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeLoaderAbsent, "gnu.org/glibc", "ld-linux-x86-64.so.2")
}

func TestStageCheckStubTargetAbsent(t *testing.T) {
	fakeStage(t)
	stubBinsStaged = func(clo []artifact.Resolved, s artifact.Stage) (int, error) {
		writeStub(t, strings.TrimSuffix(s.Prefix, "/usr"), "gzip", "/zpkg/gnu.org/gzip/v1.14-hx/bin/gzip")
		return 1, nil
	}
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeStubTargetAbsent, "file=/usr/bin/gzip", "expected=/zpkg/gnu.org/gzip/v1.14-hx/bin/gzip")
}

// Seed pass 2z2: "193 of 257 stub target(s) cannot start": every stub's target
// was staged, and the PT_INTERP it carries (the seed glibc's loader) was not.
// One line per stub.
func TestStageCheckInterpAbsentOneLinePerStub(t *testing.T) {
	fakeStage(t)
	const loader = "/zpkg/gnu.org/glibc/v2.44.0-huygmob6pipxqlppx/lib/glibc-2.44/ld-linux-x86-64.so.2"
	stubBinsStaged = func(clo []artifact.Resolved, s artifact.Stage) (int, error) {
		root := strings.TrimSuffix(s.Prefix, "/usr")
		for _, n := range []string{"cat", "cp", "ls"} {
			tgt := "/zpkg/gnu.org/coreutils/v9/bin/" + n
			writeELFInterp(t, filepath.Join(root, tgt), loader)
			writeStub(t, root, n, tgt)
		}
		return 3, nil
	}
	rc, e := stageCheck(t)
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	for _, n := range []string{"cat", "cp", "ls"} {
		wantLine(t, e, codeInterpAbsent, "file=/usr/bin/"+n, "expected="+loader)
	}
	if got := strings.Count(e, codeInterpAbsent+" "); got != 3 {
		t.Errorf("%d %s lines, want 3:\n%s", got, codeInterpAbsent, e)
	}
}

func TestStageCheckSonameUnresolved(t *testing.T) {
	stageWithUnresolvedSoname(t)
	rc, e := stageCheck(t) // --require-sonames is implied
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeSonameUnresolved, "gnu.org/grep/v3.12.0/bin/grep", "expected=libpcre2-8.so.0")
}

func TestStageCheckSonamesFalseStillWins(t *testing.T) {
	stageWithUnresolvedSoname(t)
	if rc, e := stageCheck(t, "--require-sonames=false"); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
}

func TestStageCheckSeedGlibcUnstaged(t *testing.T) {
	_, _, err := stageWithSeedStub(t, ledgerHex, "noprov")
	var r *stageRefusals
	if !errors.As(err, &r) || len(r.Items) != 1 || r.Items[0].Code != codeSeedGlibcUnstaged {
		t.Fatalf("err = %v, want one %s", err, codeSeedGlibcUnstaged)
	}
	if !strings.Contains(r.Items[0].Line(), `expected="the seed glibc named by pass-1 ledger sha256:`+ledgerHex+`"`) {
		t.Errorf("line = %s", r.Items[0].Line())
	}
}

// With a pass-1 ledger the stub audit runs after the seed glibc: a stub whose
// target the seed never laid down is still refused, with its code.
func TestStageCheckStubAfterSeedIsCoded(t *testing.T) {
	_, _, err := stageWithSeedStub(t, ledgerHex, "notool")
	var r *stageRefusals
	if !errors.As(err, &r) || len(r.Items) != 1 || r.Items[0].Code != codeStubTargetAbsent {
		t.Fatalf("err = %v, want one %s", err, codeStubTargetAbsent)
	}
}

func TestStageCheckSeedReference(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	install := t.TempDir()
	writeELFInterp(t, filepath.Join(install, "bin", "tool"), guestPath(seed, zpkgDir)+"/lib/glibc-2.44/ld-linux-x86-64.so.2")
	err := refuseSeedReferences(install, zpkgDir, []string{seed})
	var r *stageRefusals
	if !errors.As(err, &r) || len(r.Items) == 0 {
		t.Fatalf("err = %v", err)
	}
	for _, it := range r.Items {
		if it.Code != codeSeedReference {
			t.Errorf("code %s", it.Code)
		}
	}
	if l := r.Items[0].Line(); !strings.Contains(l, "file=bin/tool") || !strings.Contains(l, "PT_INTERP") {
		t.Errorf("line = %s", l)
	}
}

// One implementation: the normal builder prints the same line.
func TestBuilderEmitsTheSameCodes(t *testing.T) {
	fakeStage(t)
	findLoaderFor = func(string, string) string { return "" }
	var out, errb bytes.Buffer
	if rc := runBuilder([]string{"--out", t.TempDir()}, &out, &errb); rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, errb.String(), codeLoaderAbsent, "ld-linux-aarch64.so.1")
}

// ---- the documentation is the contract ----

// sourceCodes reads every STAGE-… literal that non-test Go source of this
// package contains, so a code printed without being declared in stageRules
// cannot hide.
func sourceCodes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`"(STAGE-[A-Z0-9-]+)"`)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			seen[m[1]] = true
		}
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func docCodes(t *testing.T, path, pattern string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(b), -1) {
		seen[m[1]] = true
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func sameSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestStageCodesAreDocumented(t *testing.T) {
	emitted := emittedStageCodes()
	if len(emitted) < 9 {
		t.Fatalf("only %d codes: %v", len(emitted), emitted)
	}
	// The source says no more and no less than the table.
	sameSet(t, "STAGE-* literals in the source vs stageRules", sourceCodes(t), emitted)
	// docs/stagecheck.md has one `## CODE` section per code, both directions.
	docs := docCodes(t, "../../docs/stagecheck.md", `(?m)^## (STAGE-[A-Z0-9-]+)\s*$`)
	sameSet(t, "docs/stagecheck.md sections vs emitted codes", docs, emitted)
	// And every section says what a reader needs.
	b, _ := os.ReadFile("../../docs/stagecheck.md")
	for _, c := range emitted {
		_, sec, _ := strings.Cut(string(b), "\n## "+c+"\n")
		sec, _, _ = strings.Cut(sec, "\n## ")
		for _, h := range []string{"**Refused:**", "**Why:**", "**Fix:**", "**Example:**"} {
			if !strings.Contains(sec, h) {
				t.Errorf("%s: docs section lacks %s", c, h)
			}
		}
		if !strings.Contains(sec, "\n"+c+" file=") {
			t.Errorf("%s: docs section has no example line starting %q", c, c+" file=")
		}
		if !strings.Contains(sec, "rule="+strconv.Quote(stageRules[c])) {
			t.Errorf("%s: the docs example does not carry the rule the program prints: %q", c, stageRules[c])
		}
	}
	// The README lists the same set.
	readme := docCodes(t, "../../README.md", "`(STAGE-[A-Z0-9-]+)`")
	sameSet(t, "README codes vs emitted codes", readme, emitted)
}
