package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Excerpts of what autoconf writes, kept as small text: the shapes that the
// review of the first version found it mishandled.

// A multi-line AC_MSG_ERROR (openssh's "PAM headers not found", zlib's
// "missing" and the like): as_fn_error writes `configure:N: error: ` followed by
// the message, whose later lines carry no prefix. The test before it left a long
// listing.
func multiLineErrorLog() string {
	var b strings.Builder
	b.WriteString("configure:9000: checking for security/pam_appl.h\n")
	b.WriteString("configure:9000: gcc -c -O2 conftest.c >&5\n")
	for i := 0; i < 150; i++ {
		b.WriteString("In file included from conftest.c:" + strings.Repeat("9", i%5+1) + ":\n")
	}
	b.WriteString("configure:9000: $? = 1\n")
	b.WriteString("configure:9100: error: *** PAM headers not found\n")
	b.WriteString("Install them first:\n")
	b.WriteString("  apt-get install libpam0g-dev\n")
	b.WriteString("then run configure again\n")
	b.WriteString("See `config.log' for more details\n")
	b.WriteString("\n## ---------------- ##\n## Cache variables. ##\n## ---------------- ##\n\nac_cv_x=1\n\nconfigure: exit 1\n")
	return b.String()
}

func TestExtractKeepsTheErrorLineOfAMultiLineMessage(t *testing.T) {
	got, trailer := extractConfigLogFailure([]byte(multiLineErrorLog()), tlim())
	if !trailer {
		t.Fatal("dump not found")
	}
	for _, want := range []string{
		"checking for security/pam_appl.h", "configure:9100: error: *** PAM headers not found",
		"apt-get install libpam0g-dev", "then run configure again", "[…",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n"); n > tlim().MaxLines {
		t.Errorf("%d lines, bound %d", n, tlim().MaxLines)
	}
}

// A message longer than the tail's share keeps its first lines and says it cut
// the rest; the error line is still there.
func TestExtractCutsALongMessageAfterItsErrorLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("configure:1: checking x\nbefore\nconfigure:2: error: first line of the message\n")
	for i := 0; i < 40; i++ {
		b.WriteString("message line\n")
	}
	l := tlim()
	l.MaxLines = 10
	got, _ := extractConfigLogFailure([]byte(b.String()), l)
	if n := strings.Count(got, "\n"); n > 10 {
		t.Fatalf("%d lines:\n%s", n, got)
	}
	if !strings.Contains(got, "configure:2: error: first line of the message\n") || !strings.HasSuffix(got, "lines omitted …]\n") {
		t.Fatalf("got:\n%s", got)
	}
	if !strings.HasPrefix(got, "configure:1: checking x\n") {
		t.Fatalf("the test's own line was lost:\n%s", got)
	}
}

// With a byte bound only: the listing is cut first, then the message's end, and
// the error line stays.
func TestExtractByteBoundKeepsTheErrorLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("configure:1: checking x\n")
	for i := 0; i < 100; i++ {
		b.WriteString(strings.Repeat("listing ", 10) + "\n")
	}
	b.WriteString("configure:2: error: the verdict\n")
	for i := 0; i < 100; i++ {
		b.WriteString(strings.Repeat("message ", 10) + "\n")
	}
	l := tlim()
	l.MaxLines = 0
	l.MaxSectionBytes = 1000
	got, _ := extractConfigLogFailure([]byte(b.String()), l)
	if !strings.Contains(got, "configure:2: error: the verdict\n") || !strings.Contains(got, "lines omitted") {
		t.Fatalf("got:\n%s", got)
	}
	if len(got) > 1000+3*40 {
		t.Fatalf("%d bytes for a 1000 byte bound", len(got))
	}
	// no error line, byte bound only: the last lines are the tail
	l.MaxSectionBytes = 600
	got, _ = extractConfigLogFailure([]byte("configure:1: checking x\n"+strings.Repeat(strings.Repeat("q", 50)+"\n", 100)), l)
	if !strings.Contains(got, "lines omitted") || len(got) > 600+2*40 {
		t.Fatalf("no error line:\n%s", got)
	}
}

// ld.lld and cc write `: error:` lines of their own; they are not configure's.
// The last test, which has none, is what is shown.
func TestExtractIgnoresACompilersOrLinkersErrorLines(t *testing.T) {
	log := `configure:100: checking whether the C compiler works
configure:110: cc --sysroot=/s conftest.c  >&5
ld.lld: error: unable to find library -lc
cc: error: linker command failed with exit code 1
configure:120: $? = 1
configure:130: result: no
configure:140: checking for bar.h
configure:150: cc -c conftest.c >&5
conftest.c:5:10: fatal error: bar.h: No such file or directory
configure:150: $? = 1
`
	got, _ := extractConfigLogFailure([]byte(log), tlim())
	if !strings.Contains(got, "checking for bar.h") || strings.Contains(got, "C compiler works") || strings.Contains(got, "ld.lld") {
		t.Fatalf("the wrong test was shown:\n%s", got)
	}
	// and when configure's own error follows, the compiler's lines inside the
	// section are kept but are not the anchor
	log2 := log + "configure:160: error: bar.h is required\nld.lld: error: later noise\n"
	got, _ = extractConfigLogFailure([]byte(log2), tlim())
	if !strings.Contains(got, "configure:160: error: bar.h is required") {
		t.Fatalf("configure's error line was lost:\n%s", got)
	}
}

// Variables are never printed: no test line, nothing before the dump to anchor.
func TestExtractWithoutATestPrintsNoVariables(t *testing.T) {
	log := "## ---------------- ##\n## Cache variables. ##\n## ---------------- ##\n\nac_cv_secret=hunter2\nconfigure: exit 1\n"
	if got, _ := extractConfigLogFailure([]byte(log), tlim()); got != "" {
		t.Fatalf("got %q", got)
	}
	// a window that ends inside the dump: the tail of the variables, no title
	tail := "ac_cv_a=1\nac_cv_secret=hunter2\n\nconfigure: exit 1\n"
	if got, _ := extractConfigLogFailure([]byte(tail), tlim()); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestDescribeSaysWhenTheWindowHoldsNoDumpAndNoTest(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("ac_cv_secret=hunter2\n", 200) + "configure: exit 1\n"
	p := writeLog(t, root, "config.log", body, epoch0)
	l := tlim()
	l.MaxRead = 500
	got := describeConfigLog(root, configLogFile{path: p, mod: epoch0}, l)
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "nothing printed") {
		t.Fatalf("got:\n%s", got)
	}
}

// configure succeeded; the failure is in make. A probe's harmless failure is not
// its explanation.
func TestDescribeSaysConfigureSucceeded(t *testing.T) {
	log := `configure:2200: checking for strlcpy
configure:2210: cc -o conftest conftest.c >&5
ld: error: undefined symbol: strlcpy
configure:2210: $? = 1
configure:2220: result: no

## ---------------- ##
## Cache variables. ##
## ---------------- ##

ac_cv_func_strlcpy=no

configure: exit 0
`
	root := t.TempDir()
	p := writeLog(t, root, "config.log", log, epoch0)
	got := describeConfigLog(root, configLogFile{path: p, mod: epoch0}, tlim())
	if !strings.Contains(got, "configure itself succeeded (exit 0)") || strings.Contains(got, "strlcpy") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestConfigExitStatus(t *testing.T) {
	for _, tc := range []struct {
		in     string
		status int
		ok     bool
	}{
		{"x\nconfigure: exit 0\n", 0, true},
		{"x\nconfigure: exit 77\n\n\n", 77, true},
		{"x\nconfigure: exit 1\ntrailing words\n", 0, false},
		{"configure: exit 99999999999999999999\n", 0, false},
		{"", 0, false},
		{"\n \n", 0, false},
	} {
		if s, ok := configExitStatus([]byte(tc.in)); s != tc.status || ok != tc.ok {
			t.Errorf("%q: got %d %v, want %d %v", tc.in, s, ok, tc.status, tc.ok)
		}
	}
}

// the runner reads `##[` anywhere in a line
func TestDetailDefusesAWorkflowCommandInTheMiddleOfALine(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "config.log", "configure:1: checking x\nwarning: ##[error]injected\nconfigure:2: error: e\n", epoch0)
	d := configLogDetail(root, tlim())
	if strings.Contains(d, "##[") {
		t.Fatalf("a command survives:\n%s", d)
	}
}

// Two files whose sections are each large: neither loses its error line to the
// byte cap, and the files that were not read are counted.
func TestDetailKeepsEachFilesErrorLineAndCountsTheOmittedFiles(t *testing.T) {
	root := t.TempDir()
	mk := func(name string) string {
		var b strings.Builder
		b.WriteString("configure:1: checking " + name + "\n")
		for i := 0; i < 100; i++ {
			b.WriteString(strings.Repeat("compiler words ", 20) + "\n")
		}
		b.WriteString("configure:2: error: VERDICT-" + name + "\nSee config.log\n")
		return b.String()
	}
	l := tlim()
	l.MaxLines = 1000
	writeLog(t, root, "a/config.log", mk("A"), epoch0.Add(3*time.Hour))
	writeLog(t, root, "b/config.log", mk("B"), epoch0.Add(2*time.Hour))
	writeLog(t, root, "c/config.log", mk("C"), epoch0.Add(time.Hour))
	writeLog(t, root, "d/config.log", mk("D"), epoch0)
	d := configLogDetail(root, l)
	for _, want := range []string{"VERDICT-A", "VERDICT-B", "2 older config.log file(s) were not read"} {
		if !strings.Contains(d, want) {
			t.Errorf("lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "VERDICT-C") || len(d) > l.MaxBytes+1 {
		t.Errorf("len %d, or a third file was read:\n%s", len(d), d)
	}
	if strings.Contains(d, "output cut at the byte limit") {
		t.Errorf("the global cap had to cut:\n%s", d)
	}
}

// A parent directory replaced by a symlink after the walk: the file behind it
// is outside the tree and must not be read.
func TestReadLogTailRefusesAParentSwappedForASymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeLog(t, outside, "config.log", "configure:1: checking x\nOUTSIDE-SECRET\n", epoch0)
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	data, _, err := readLogTailIn(root, filepath.Join(root, "sub", "config.log"), 1000)
	if err == nil || strings.Contains(string(data), "OUTSIDE-SECRET") {
		t.Fatalf("read through a symlinked parent: %q %v", data, err)
	}
	// the same path with a real directory is read
	writeLog(t, root, "real/config.log", "inside\n", epoch0)
	if data, _, err := readLogTailIn(root, filepath.Join(root, "real", "config.log"), 1000); err != nil || string(data) != "inside\n" {
		t.Fatalf("%q %v", data, err)
	}
}
