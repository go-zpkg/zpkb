package main

import (
	"bytes"
	"errors"
	"io"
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
			wantDetailIfDocumented(t, code, l)
			return
		}
	}
	t.Errorf("no %s line containing %q in:\n%s", code, parts, stderr)
}

// wantDetailIfDocumented fails when the docs example of code carries a
// detail= and the line the program printed does not: the documentation shape
// is the contract, so a code documented with a detail but printed without one
// cannot pass.
func wantDetailIfDocumented(t *testing.T, code, line string) {
	t.Helper()
	b, err := os.ReadFile("../../docs/stagecheck.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, code+" file=") {
			continue
		}
		doc, got := lineFields(l), lineFields(line)
		if _, ok := doc["detail"]; ok {
			if v, ok := got["detail"]; !ok || v == "" {
				t.Errorf("%s is documented with a detail= but printed without one: %s", code, line)
			}
		}
		// The documented SHAPE of each field is the contract: a file the docs show
		// as an absolute path is printed as one (review of #593: the docs said
		// file=zpkg and the program printed file=/zpkg).
		for _, k := range []string{"file", "expected"} {
			if dk, gk := valueKind(doc[k]), valueKind(got[k]); dk != gk {
				t.Errorf("%s: %s= is documented as %s (%q) but printed as %s (%q)", code, k, dk, doc[k], gk, got[k])
			}
		}
		return
	}
	t.Errorf("%s has no example line in docs/stagecheck.md", code)
}

// lineFields reads the key=value fields of a refusal line: a value is a quoted
// string or runs to the next space, and detail= takes the rest of the line.
func lineFields(line string) map[string]string {
	out := map[string]string{}
	rest := line
	if i := strings.IndexByte(rest, ' '); i >= 0 {
		rest = rest[i+1:]
	}
	for rest != "" {
		k, v, ok := strings.Cut(rest, "=")
		if !ok || strings.Contains(k, " ") {
			break
		}
		switch {
		case k == "detail":
			out[k], rest = v, ""
		case strings.HasPrefix(v, `"`):
			q, err := strconv.QuotedPrefix(v)
			if err != nil {
				return out
			}
			out[k], _ = strconv.Unquote(q)
			rest = strings.TrimPrefix(v[len(q):], " ")
		default:
			val, tail, _ := strings.Cut(v, " ")
			out[k], rest = val, tail
		}
	}
	return out
}

// valueKind classifies a field value: an absolute path, a relative one, a
// sentence (it holds a space), or absent.
func valueKind(v string) string {
	switch {
	case v == "":
		return "absent"
	case strings.Contains(v, " "):
		return "a sentence"
	case strings.HasPrefix(v, "/") || filepath.IsAbs(v):
		return "an absolute path"
	}
	return "a bare word or relative path"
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

// No scratch directory to stage into is a usage failure, not a pass.
func TestStageCheckWithoutAScratchDirectoryIsExit2(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("TMPDIR", absent)
	t.Setenv("TMP", absent)
	t.Setenv("TEMP", absent)
	rc, e := stageCheck(t)
	if rc != 2 || !strings.Contains(e, "stagecheck:") {
		t.Fatalf("rc = %d stderr %q, want 2 naming stagecheck", rc, e)
	}
}

// Offenders are listed by code, then by file: the order a reader scans them in.
func TestRefuseSortsByCodeThenFile(t *testing.T) {
	err := refuse("h",
		stageRefusal{Code: "STAGE-B", File: "/a"},
		stageRefusal{Code: "STAGE-A", File: "/z"},
		stageRefusal{Code: "STAGE-A", File: "/b"},
	)
	var r *stageRefusals
	if !errors.As(err, &r) {
		t.Fatal("not a stageRefusals")
	}
	var got []string
	for _, it := range r.Items {
		got = append(got, it.Code+it.File)
	}
	if want := "STAGE-A/b STAGE-A/z STAGE-B/a"; strings.Join(got, " ") != want {
		t.Errorf("order %v, want %s", got, want)
	}
}

// A refusal, wrapped or not, prints as header plus one line per offender; any
// other error prints as itself.
func TestReportStageErrorPrintsRefusalsAndPlainErrors(t *testing.T) {
	var b bytes.Buffer
	reportStageError(&b, fmtWrap(refuse("closing", stageRefusal{Code: codeLoaderAbsent, File: "/lib/ld.so", Expected: "x"})))
	if got := b.String(); !strings.HasPrefix(got, "builder: closing\n"+codeLoaderAbsent+" file=") {
		t.Errorf("wrapped refusal printed as %q", got)
	}
	b.Reset()
	reportStageError(&b, errors.New("plain"))
	if got := b.String(); got != "builder: plain\n" {
		t.Errorf("plain error printed as %q", got)
	}
}

func fmtWrap(err error) error { return errors.Join(errors.New("context"), err) }

// A stub whose target is a script (not an ELF) has no loader to find: no finding.
func TestStubTargetFindingIgnoresANonELFTarget(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr", "bin", "tool"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, why := stubTargetFinding(root, "/usr/bin/tool"); code != "" || why != "" {
		t.Errorf("a script target: code %q why %q", code, why)
	}
	if got := stubRefusals(filepath.Join(t.TempDir(), "no-root")); len(got) != 0 {
		t.Errorf("a rootfs with no usr/bin: %v", got)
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
	wantDetailIfDocumented(t, codeSeedGlibcUnstaged, r.Items[0].Line())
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

// stubStageAndOrigin replaces the two seams; it returns what origin was asked.
func stubStageAndOrigin(t *testing.T, builderRC, originRC int, originErr string) *[]string {
	t.Helper()
	oldB, oldO := stageBuild, originSeeded
	t.Cleanup(func() { stageBuild, originSeeded = oldB, oldO })
	var asked []string
	stageBuild = func(args []string, _, _ io.Writer) int {
		for _, a := range args {
			if a == "--seed-ledger-sha256" {
				t.Errorf("the builder was handed stagecheck's own flag: %v", args)
			}
		}
		return builderRC
	}
	originSeeded = func(args []string, _, stderr io.Writer) int {
		asked = args
		io.WriteString(stderr, originErr)
		return originRC
	}
	return &asked
}

func TestStageCheckRunsOriginOnAPass2Rootfs(t *testing.T) {
	asked := stubStageAndOrigin(t, 0, 0, "")
	rc, e := stageCheck(t, "--out", "/o", "--platform", "linux/x86-64", "--dist", "oci://r/p",
		"--pass1-ledger-sha256", ledgerHex, "--seed-ledger-sha256", "abc")
	if rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	want := "--seeded --root /o/zpkg --platform linux/x86-64 --dist oci://r/p --seed-ledger-sha256 abc"
	if got := strings.Join(*asked, " "); got != want {
		t.Errorf("origin asked %q, want %q", got, want)
	}
}

func TestStageCheckSkipsOriginWithoutAPass1Ledger(t *testing.T) {
	asked := stubStageAndOrigin(t, 0, 1, "origin: never asked\n")
	if rc, e := stageCheck(t, "--out", "/o"); rc != 0 || len(*asked) != 0 {
		t.Fatalf("rc = %d asked %v: %s", rc, *asked, e)
	}
}

func TestStageCheckOriginRefusalIsCodedPerOffender(t *testing.T) {
	stubStageAndOrigin(t, 0, 1, "origin: 2 of 2 artifacts are not verifiably seed-built:\na.org v1 (linux/x86-64): no signed seed claim\nb.org v2 (linux/x86-64): differs\n")
	rc, e := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", ledgerHex)
	if rc != 1 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeOriginUnverified, "expected=", "a.org v1")
	wantLine(t, e, codeOriginUnverified, "b.org v2")
	// Silence from origin is still a refusal, and says so.
	stubStageAndOrigin(t, 0, 3, "")
	rc, e = stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", ledgerHex)
	if rc != 1 {
		t.Fatalf("silent origin: rc = %d", rc)
	}
	wantLine(t, e, codeOriginUnverified, "origin exited 3")
}

func TestStageCheckBuilderRefusalSkipsOrigin(t *testing.T) {
	asked := stubStageAndOrigin(t, 1, 0, "")
	if rc, _ := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", ledgerHex); rc != 1 || len(*asked) != 0 {
		t.Fatalf("rc = %d, origin asked %v", rc, *asked)
	}
}

// A dry run stages nothing: "ok" would be a pass for the wrong reason.
func TestStageCheckRefusesADryRun(t *testing.T) {
	stubStageAndOrigin(t, 0, 0, "")
	for _, a := range []string{"--dry-run", "--dry-run=true"} {
		if rc, e := stageCheck(t, a); rc != 2 || !strings.Contains(e, "--dry-run") {
			t.Errorf("%s: rc = %d stderr %q, want 2", a, rc, e)
		}
	}
	if rc, e := stageCheck(t, "--dry-run=false", "--out", "/o"); rc != 0 {
		t.Errorf("--dry-run=false: rc = %d: %s", rc, e)
	}
}

// The census flag and --out lead the arguments.
func TestStageCheckAddsItsFlagsFirst(t *testing.T) {
	var got []string
	old := stageBuild
	t.Cleanup(func() { stageBuild = old })
	stageBuild = func(args []string, _, _ io.Writer) int { got = args; return 0 }
	if rc, e := stageCheck(t, "--platform", "linux/x86-64"); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	if len(got) < 3 || got[0] != "--out" || got[2] != "--require-sonames" {
		t.Errorf("builder args %v: --out and --require-sonames must come first", got)
	}
}

// ⛔ review of #593 (D1): `--dry-run false` is the boolean --dry-run and a stray
// word to Go's flag parser, so stagecheck used to print "ok" having staged
// nothing. A stray word is refused with a code, by the REAL builder, and the
// spaced boolean is a dry run.
func TestStageCheckRefusesAStrayWordAndTheSpacedBoolean(t *testing.T) {
	staged := false
	oldInstall := installFor
	t.Cleanup(func() { installFor = oldInstall })
	installFor = func(r artifact.Resolved, zpkgDir, osn, arch string) (bool, error) { staged = true; return true, nil }
	for _, args := range [][]string{
		{"--dry-run", "false"},
		{"stray"},
		{"stray", "--pass1-ledger-sha256", ledgerHex},
		{"--require-sonames", "false"},
	} {
		rc, e := stageCheck(t, args...)
		if rc != 2 || staged {
			t.Errorf("%v: rc = %d staged = %v, want 2 and nothing staged: %s", args, rc, staged, e)
		}
	}
	// The stray-word refusal is the builder's, and it carries its code.
	rc, e := stageCheck(t, "--require-sonames", "false")
	if rc != 2 {
		t.Fatalf("rc = %d", rc)
	}
	wantLine(t, e, codeArgUnexpected, "file=false")
}

// ⛔ review of #593 (D2, D3): a repeated flag was read by stagecheck's own parser
// as the FIRST copy and by the builder (Go's flag package) as the LAST. One
// parser now: the judge and the builder read the same value.
func TestStageCheckRepeatedFlagsLastWinsLikeTheBuilder(t *testing.T) {
	// D2: the last --dry-run is true, so nothing would be staged: refused.
	staged := false
	oldB := stageBuild
	t.Cleanup(func() { stageBuild = oldB })
	stageBuild = func([]string, io.Writer, io.Writer) int { staged = true; return 0 }
	for _, a := range [][]string{{"--dry-run=false", "--dry-run"}, {"--dry-run=false", "--dry-run=true"}} {
		if rc, e := stageCheck(t, a...); rc != 2 || staged {
			t.Errorf("%v: rc = %d staged = %v: %s", a, rc, staged, e)
		}
	}
	// ... and the last --dry-run=false is a real run.
	if rc, e := stageCheck(t, "--dry-run", "--dry-run=false", "--out", "/o"); rc != 0 || !staged {
		t.Errorf("--dry-run --dry-run=false: rc = %d staged = %v: %s", rc, staged, e)
	}
	// D3: the last --pass1-ledger-sha256 names a ledger, so origin IS asked.
	asked := stubStageAndOrigin(t, 0, 1, "origin: refused\n")
	rc, e := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256=", "--pass1-ledger-sha256", ledgerHex)
	if rc != 1 || len(*asked) == 0 {
		t.Errorf("D3: rc = %d origin asked %v: %s", rc, *asked, e)
	}
	// The last --pass1-ledger-sha256 empty: pass 1, no origin, as the builder reads it.
	asked = stubStageAndOrigin(t, 0, 1, "origin: never asked\n")
	if rc, e := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", ledgerHex, "--pass1-ledger-sha256="); rc != 0 || len(*asked) != 0 {
		t.Errorf("empty last: rc = %d asked %v: %s", rc, *asked, e)
	}
}

// A repeated --out: origin reads the directory the builder writes.
func TestStageCheckRepeatedOutIsOneDirectory(t *testing.T) {
	var built []string
	oldB, oldO := stageBuild, originSeeded
	t.Cleanup(func() { stageBuild, originSeeded = oldB, oldO })
	stageBuild = func(args []string, _, _ io.Writer) int { built = args; return 0 }
	var asked []string
	originSeeded = func(args []string, _, _ io.Writer) int { asked = args; return 0 }
	if rc, e := stageCheck(t, "--out", "/a", "--out=/b", "--pass1-ledger-sha256", ledgerHex); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	if got := strings.Join(built, " "); !strings.Contains(got, "--out=/b") || strings.Contains(got, "/a") {
		t.Errorf("builder args %v, want the last --out only", built)
	}
	if len(asked) < 3 || asked[2] != "/b/zpkg" {
		t.Errorf("origin asked %v, want --root /b/zpkg", asked)
	}
}

// A command line that does not parse is a usage error, before anything runs.
func TestStageCheckRefusesAnUnparsableLine(t *testing.T) {
	called := false
	oldB := stageBuild
	t.Cleanup(func() { stageBuild = oldB })
	stageBuild = func([]string, io.Writer, io.Writer) int { called = true; return 0 }
	for _, a := range []string{"--dry-run=maybe", "--nonesuch", "--out"} {
		if rc, _ := stageCheck(t, a); rc != 2 || called {
			t.Errorf("%s: rc = %d, builder called = %v", a, rc, called)
		}
	}
}

// The builder itself refuses a stray word, with its code (not only stagecheck).
func TestBuilderRefusesAStrayWord(t *testing.T) {
	var out, errb bytes.Buffer
	if rc := runBuilder([]string{"--out", t.TempDir(), "stray"}, &out, &errb); rc != 2 {
		t.Fatalf("rc = %d: %s", rc, errb.String())
	}
	wantLine(t, errb.String(), codeArgUnexpected, "file=stray")
}

// A malformed pass-1 digest is a usage error from stagecheck itself, before the
// builder is asked anything.
func TestStageCheckRefusesAMalformedPass1Digest(t *testing.T) {
	called := false
	oldB := stageBuild
	t.Cleanup(func() { stageBuild = oldB })
	stageBuild = func([]string, io.Writer, io.Writer) int { called = true; return 0 }
	rc, e := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", "not-a-digest")
	if rc != 2 || called || !strings.Contains(e, "stagecheck:") {
		t.Errorf("rc = %d builder called = %v: %s", rc, called, e)
	}
}

// A flag VALUE that spells a flag name is not that flag.
func TestStageCheckFlagValueIsNotAFlag(t *testing.T) {
	var got []string
	old := stageBuild
	t.Cleanup(func() { stageBuild = old })
	stageBuild = func(args []string, _, _ io.Writer) int { got = args; return 0 }
	stageCheck(t, "--toolchain", "require-sonames", "--out", "/o")
	if !strings.Contains(strings.Join(got, " "), "--require-sonames") {
		t.Errorf("the census was not turned on: %v", got)
	}
}

func TestStageCheckSeedLedgerNeedsAPass1Ledger(t *testing.T) {
	stubStageAndOrigin(t, 0, 0, "")
	if rc, e := stageCheck(t, "--out", "/o", "--seed-ledger-sha256", "abc"); rc != 2 || !strings.Contains(e, "--pass1-ledger-sha256") {
		t.Errorf("rc = %d stderr %q, want 2", rc, e)
	}
}

// A newline in a file name must not print a second, forged STAGE- line.
func TestRefusalLineIsOneLine(t *testing.T) {
	l := stageRefusal{Code: codeInterpAbsent, File: "/usr/bin/a\nSTAGE-FAKE file=x", Expected: "e\r"}.Line()
	if strings.ContainsAny(l, "\n\r") {
		t.Errorf("line spans lines: %q", l)
	}
}

// --seed-ledger-sha256 is stagecheck's own and the last copy wins.
func TestStageCheckSeedLedgerLastWins(t *testing.T) {
	asked := stubStageAndOrigin(t, 0, 0, "")
	if rc, e := stageCheck(t, "--out", "/o", "--pass1-ledger-sha256", ledgerHex, "--seed-ledger-sha256", "x", "--seed-ledger-sha256=z"); rc != 0 {
		t.Fatalf("rc = %d: %s", rc, e)
	}
	if got := strings.Join(*asked, " "); !strings.HasSuffix(got, "--seed-ledger-sha256 z") {
		t.Errorf("origin asked %q", got)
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
