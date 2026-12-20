package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// failedConfigLog is what configure leaves behind when the C compiler cannot
// link: the invocation and platform header, an earlier test that passed, the
// failing one with its command, the linker's words and the failed program, the
// script's own error — and then the exit dump, which names nothing.
const failedConfigLog = `This file contains any messages produced by compilers while
running configure, to aid debugging if configure makes a mistake.

## --------- ##
## Platform. ##
## --------- ##

configure:2000: checking for gcc
configure:2030: result: cc
configure:2200: checking whether the C compiler works
configure:2222: cc --sysroot=/s conftest.c  >&5
ld.lld: error: unable to find library -lc
cc: error: linker command failed with exit code 1
configure:2226: $? = 1
configure:2264: result: no
configure: failed program was:
| int main(void) { return 0; }
configure:2269: error: in /b:
configure:2271: error: C compiler cannot create executables
See config.log for more details

## ---------------- ##
## Cache variables. ##
## ---------------- ##

ac_cv_prog_CC=cc

## ----------------- ##
## Output variables. ##
## ----------------- ##

CC='cc'

configure: exit 77
`

func tlim() configLogLimits { return defaultConfigLogLimits }

func TestExtractNamesTheCauseAndNotTheDump(t *testing.T) {
	got, trailer := extractConfigLogFailure([]byte(failedConfigLog), tlim())
	if !trailer {
		t.Fatal("the exit dump was not found")
	}
	for _, want := range []string{
		"checking whether the C compiler works", "--sysroot=/s", "unable to find library -lc",
		"configure: failed program was:", "| int main(void)", "C compiler cannot create executables",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("section lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"ac_cv_prog_CC", "Output variables", "CC='cc'", "exit 77", "checking for gcc", "Platform"} {
		if strings.Contains(got, not) {
			t.Errorf("section holds %q, which does not explain the failure:\n%s", not, got)
		}
	}
}

func TestExtractWithoutTheDumpRunsToTheEnd(t *testing.T) {
	// configure was killed: no trap ran, so no dump was written.
	cut := failedConfigLog[:strings.Index(failedConfigLog, "## ---------------- ##")]
	got, trailer := extractConfigLogFailure([]byte(cut), tlim())
	if trailer {
		t.Fatal("a dump was reported where there is none")
	}
	if !strings.Contains(got, "C compiler cannot create executables") || !strings.Contains(got, "unable to find library -lc") {
		t.Fatalf("section = %s", got)
	}
	// the box title alone, without its rule above, still ends the section
	titleOnly := "configure:1: checking for x\nconfigure:2: error: nope\n## Cache variables. ##\nac_cv_x=1\n"
	got, trailer = extractConfigLogFailure([]byte(titleOnly), tlim())
	if !trailer || strings.Contains(got, "ac_cv_x") || !strings.Contains(got, "nope") {
		t.Fatalf("title-only: trailer=%v section=%q", trailer, got)
	}
}

func TestExtractNoErrorLineTakesTheLastTest(t *testing.T) {
	log := "configure:1: checking for a\nconfigure:2: result: yes\nconfigure:3: checking for b\nsome compiler words\n"
	got, _ := extractConfigLogFailure([]byte(log), tlim())
	if !strings.Contains(got, "checking for b") || !strings.Contains(got, "some compiler words") || strings.Contains(got, "checking for a") {
		t.Fatalf("section = %q", got)
	}
}

// With no test line there is nothing to anchor on, and the lines before the
// dump may be variables (a window that begins inside it): print nothing.
func TestExtractNoTestAtAllPrintsNothing(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 50; i++ {
		b.WriteString("ac_cv_secret_" + strings.Repeat("x", i) + "=hunter2\n")
	}
	l := tlim()
	l.MaxLines = 10
	got, _ := extractConfigLogFailure([]byte(b.String()), l)
	if got != "" {
		t.Fatalf("printed lines with no test to anchor on:\n%s", got)
	}
	if got2, _ := extractConfigLogFailure(nil, l); got2 != "" {
		t.Fatalf("empty input gave %q", got2)
	}
}

func TestExtractLineBound(t *testing.T) {
	mk := func(n int) string {
		return "configure:1: checking x\n" + strings.Repeat("a", n) + "\nconfigure:2: error: e\n"
	}
	l := tlim()
	l.MaxLineBytes = 30
	for _, tc := range []struct {
		n    int
		cut  bool
		name string
	}{{30, false, "at the bound"}, {31, true, "past the bound"}} {
		got, _ := extractConfigLogFailure([]byte(mk(tc.n)), l)
		if has := strings.Contains(got, "…"); has != tc.cut {
			t.Errorf("%s: cut=%v want %v\n%s", tc.name, has, tc.cut, got)
		}
	}
}

func TestExtractMiddleIsOmittedPastMaxLines(t *testing.T) {
	section := func(n int) []byte {
		var b strings.Builder
		b.WriteString("configure:1: checking x\n")
		for i := 1; i < n-1; i++ {
			b.WriteString("body " + strings.Repeat("x", i%3) + "\n")
		}
		b.WriteString("configure:9: error: final verdict\n")
		return []byte(b.String())
	}
	l := tlim()
	l.MaxLines = 12
	// exactly MaxLines lines: untouched
	got, _ := extractConfigLogFailure(section(12), l)
	if strings.Contains(got, "omitted") || strings.Count(got, "\n") != 12 {
		t.Fatalf("at the bound:\n%s", got)
	}
	// one more: the middle goes, the first line and the verdict stay
	got, _ = extractConfigLogFailure(section(13), l)
	if !strings.Contains(got, "[… 2 lines omitted …]") || strings.Count(got, "\n") != 12 {
		t.Fatalf("past the bound:\n%s", got)
	}
	if !strings.HasPrefix(got, "configure:1: checking x\n") || !strings.HasSuffix(got, "final verdict\n") {
		t.Fatalf("ends lost:\n%s", got)
	}
}

func TestSanitizeLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain text", "plain text"},
		{"tab\there", "tab\there"},
		{"esc\x1b[31mred", "esc?[31mred"},
		{"cr\rlf", "cr?lf"},
		{"nul\x00byte", "nul?byte"},
		{"bad\xffutf8", "bad\uFFFDutf8"},
		{"\u202etricky", "?tricky"},
		{"::set-output name=x::y", "> ::set-output name=x::y"},
		{"   ::error::boom", ">    ::error::boom"},
		{"\t::warning::w", "> \t::warning::w"},
		{"##[command]x", "# #[command]x"},
		{"see ##[error]boom", "see # #[error]boom"},
		{"########## lib.org 1.0 (linux/x86-64) — build failed: x", "> ########## lib.org 1.0 (linux/x86-64) — build failed: x"},
		{":single colon", ":single colon"},
		{"#one hash", "#one hash"},
		{"a :: b", "a :: b"},
	} {
		if got := sanitizeLine(tc.in, 512); got != tc.want {
			t.Errorf("sanitizeLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := sanitizeLine(strings.Repeat("é", 10), 5); !utf8.ValidString(got) || got != "éé…" {
		t.Errorf("cut inside a rune: %q", got)
	}
}

// ---- walking --------------------------------------------------------------

func writeLog(t *testing.T, root, rel, body string, mod time.Time) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

var epoch0 = time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)

func rels(t *testing.T, root string, fl []configLogFile) []string {
	t.Helper()
	var out []string
	for _, f := range fl {
		r, err := filepath.Rel(root, f.path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

func TestFindPrefersTheMostRecentlyWritten(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "config.log", "x", epoch0)
	writeLog(t, root, "sub/a/config.log", "x", epoch0.Add(2*time.Hour))
	writeLog(t, root, "sub/b/config.log", "x", epoch0.Add(time.Hour))
	l := tlim()
	l.MaxFiles = 2
	got, cut, err := findConfigLogs(root, l)
	if err != nil || cut {
		t.Fatalf("err=%v cut=%v", err, cut)
	}
	if g := strings.Join(rels(t, root, got), " "); g != "sub/a/config.log sub/b/config.log" {
		t.Fatalf("found %q", g)
	}
	l.MaxFiles = 3
	got, _, _ = findConfigLogs(root, l)
	if len(got) != 3 || rels(t, root, got)[2] != "config.log" {
		t.Fatalf("with room for three: %v", rels(t, root, got))
	}
}

func TestFindEqualTimesAreOrderedByPath(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "b/config.log", "x", epoch0)
	writeLog(t, root, "a/config.log", "x", epoch0)
	l := tlim()
	l.MaxFiles = 1
	got, _, _ := findConfigLogs(root, l)
	if g := rels(t, root, got); len(g) != 1 || g[0] != "a/config.log" {
		t.Fatalf("found %v", g)
	}
}

func TestFindCandidateBoundKeepsTheNewest(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "a/config.log", "x", epoch0.Add(3*time.Hour))
	writeLog(t, root, "b/config.log", "x", epoch0.Add(2*time.Hour))
	writeLog(t, root, "c/config.log", "x", epoch0.Add(time.Hour))
	l := tlim()
	l.MaxFiles = 5
	l.MaxCandidates = 1
	got, _, _ := findConfigLogs(root, l)
	if g := rels(t, root, got); len(g) != 1 || g[0] != "a/config.log" {
		t.Fatalf("one candidate: %v", g)
	}
	l.MaxCandidates = 2
	got, _, _ = findConfigLogs(root, l)
	if g := strings.Join(rels(t, root, got), " "); g != "a/config.log b/config.log" {
		t.Fatalf("two candidates: %q", g)
	}
	// the newest is kept however late in the walk it turns up
	root2 := t.TempDir()
	writeLog(t, root2, "a/config.log", "x", epoch0)
	writeLog(t, root2, "b/config.log", "x", epoch0.Add(time.Minute))
	writeLog(t, root2, "z/config.log", "x", epoch0.Add(time.Hour))
	l.MaxCandidates = 1
	got, _, _ = findConfigLogs(root2, l)
	if g := rels(t, root2, got); len(g) != 1 || g[0] != "z/config.log" {
		t.Fatalf("late newest: %v", g)
	}
}

func TestFindDirectoryBound(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeLog(t, root, "c/config.log", "x", epoch0)
	l := tlim()
	l.MaxDirs = 4 // root + a + b + c
	got, cut, _ := findConfigLogs(root, l)
	if cut || len(got) != 1 {
		t.Fatalf("at the bound: cut=%v found=%d", cut, len(got))
	}
	l.MaxDirs = 3
	got, cut, _ = findConfigLogs(root, l)
	if !cut || len(got) != 0 {
		t.Fatalf("past the bound: cut=%v found=%d", cut, len(got))
	}
	if d := configLogDetail(root, l); !strings.Contains(d, "search stopped after 3 directories") {
		t.Fatalf("the cut is not said: %q", d)
	}
}

func TestFindNeverLeavesTheTree(t *testing.T) {
	outside := t.TempDir()
	writeLog(t, outside, "config.log", "SECRET outside the tree", epoch0)
	writeLog(t, outside, "deep/config.log", "SECRET deep outside", epoch0)
	root := t.TempDir()
	writeLog(t, root, "real/config.log", "inside", epoch0)
	if err := os.Symlink(filepath.Join(outside, "config.log"), filepath.Join(root, "config.log")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	got, _, err := findConfigLogs(root, tlim())
	if err != nil {
		t.Fatal(err)
	}
	if g := rels(t, root, got); len(g) != 1 || g[0] != "real/config.log" {
		t.Fatalf("found %v, want only the file inside", g)
	}
	if d := configLogDetail(root, tlim()); strings.Contains(d, "SECRET") {
		t.Fatalf("read outside the tree:\n%s", d)
	}
}

func TestFindIgnoresWhatIsNotARegularFile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "x", configLogName), 0o755); err != nil {
		t.Fatal(err)
	}
	writeLog(t, root, "x/other/config.log.orig", "x", epoch0)
	got, _, err := findConfigLogs(root, tlim())
	if err != nil || len(got) != 0 {
		t.Fatalf("a directory and a lookalike name were taken: %v %v", got, err)
	}
}

func TestFindReportsAnEntryWhoseStatFailsAndSkipsIt(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "a/config.log", "x", epoch0)
	writeLog(t, root, "b/config.log", "x", epoch0.Add(time.Hour))
	orig := dirEntryInfo
	t.Cleanup(func() { dirEntryInfo = orig })
	dirEntryInfo = func(d fs.DirEntry) (fs.FileInfo, error) {
		fi, err := d.Info()
		if err != nil {
			return nil, err
		}
		if fi.ModTime().Equal(epoch0) {
			return fi, errors.New("vanished")
		}
		return fi, nil
	}
	got, _, err := findConfigLogs(root, tlim())
	if err == nil || !strings.Contains(err.Error(), "vanished") {
		t.Fatalf("err = %v, want the stat error", err)
	}
	if g := strings.Join(rels(t, root, got), " "); g != "b/config.log" {
		t.Fatalf("found %q, want only the entry whose stat worked", g)
	}
	dirEntryInfo = orig
	got, _, err = findConfigLogs(root, tlim())
	if err != nil || len(got) != 2 {
		t.Fatalf("without the failure: %v %v", got, err)
	}
}

func TestFindRootThatIsMissingOrNotADirectory(t *testing.T) {
	dir := t.TempDir()
	if d := configLogDetail(filepath.Join(dir, "gone"), tlim()); d != "" {
		t.Fatalf("a tree that is not there said %q", d)
	}
	f := writeLog(t, dir, "afile", "x", epoch0)
	d := configLogDetail(f, tlim())
	if !strings.Contains(d, "could not be searched") || !strings.Contains(d, "not a directory") {
		t.Fatalf("a file as the root: %q", d)
	}
	// no config.log in a tree that exists: nothing at all, so the failure
	// detail is byte-for-byte what it was before this existed.
	if d := configLogDetail(dir, tlim()); d != "" {
		t.Fatalf("a tree without config.log said %q", d)
	}
}

// ---- reading --------------------------------------------------------------

func TestReadLogTailBound(t *testing.T) {
	dir := t.TempDir()
	body := "line one\nline two\nline three\n"
	p := writeLog(t, dir, "config.log", body, epoch0)
	size := int64(len(body))
	data, cut, err := readLogTail(p, size)
	if err != nil || cut || string(data) != body {
		t.Fatalf("size == max: %q cut=%v err=%v", data, cut, err)
	}
	data, cut, err = readLogTail(p, size-1)
	if err != nil || !cut {
		t.Fatalf("size == max+1: cut=%v err=%v", cut, err)
	}
	// 28 bytes read land mid "line one"; that fragment is dropped
	if string(data) != "line two\nline three\n" {
		t.Fatalf("data = %q", data)
	}
	data, cut, _ = readLogTail(p, 12)
	if !cut || int64(len(data)) > 12 || string(data) != "line three\n" {
		t.Fatalf("small window: %q", data)
	}
}

func TestReadLogTailRefusesALink(t *testing.T) {
	dir := t.TempDir()
	target := writeLog(t, dir, "target", "secret", epoch0)
	link := filepath.Join(dir, "config.log")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, _, err := readLogTail(link, 100); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := readLogTail(dir, 100); err == nil {
		t.Fatal("a directory was read")
	}
	if _, _, err := readLogTail(target, 100); err != nil {
		t.Fatalf("the regular file was refused: %v", err)
	}
}

func TestDetailReportsAnUnreadableFileWithoutHidingAnything(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	root := t.TempDir()
	p := writeLog(t, root, "config.log", failedConfigLog, epoch0)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
	d := configLogDetail(root, tlim())
	if !strings.Contains(d, "config.log config.log: NOT READABLE") || !strings.Contains(d, "build error above is unchanged") {
		t.Fatalf("detail = %q", d)
	}
}

func TestDetailBlock(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "sub/config.log", failedConfigLog, epoch0)
	d := configLogDetail(root, tlim())
	if !strings.HasPrefix(d, "\n--- config.log sub/config.log (written 2026-12-20T01:00:00Z)") {
		t.Fatalf("header: %q", d)
	}
	if !strings.Contains(d, "unable to find library -lc") || strings.Contains(d, "no `## Cache variables") {
		t.Fatalf("detail:\n%s", d)
	}
	// a file with no dump says so
	root2 := t.TempDir()
	writeLog(t, root2, "config.log", "configure:1: checking x\nconfigure:2: error: e\n", epoch0)
	if d := configLogDetail(root2, tlim()); !strings.Contains(d, "to the end of the file (no exit dump found)") {
		t.Fatalf("no-dump note missing:\n%s", d)
	}
	// a file larger than the read window says only its end was read
	root3 := t.TempDir()
	writeLog(t, root3, "config.log", strings.Repeat("filler line\n", 100)+failedConfigLog, epoch0)
	l := tlim()
	l.MaxRead = int64(len(failedConfigLog)) + 50
	if d := configLogDetail(root3, l); !strings.Contains(d, "only its last") {
		t.Fatalf("window note missing:\n%s", d)
	}
}

func TestDetailTwoFilesNewestFirst(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "old/config.log", "configure:1: checking OLDONE\nconfigure:2: error: e\n", epoch0)
	writeLog(t, root, "new/config.log", "configure:1: checking NEWONE\nconfigure:2: error: e\n", epoch0.Add(time.Hour))
	d := configLogDetail(root, tlim())
	if i, j := strings.Index(d, "NEWONE"), strings.Index(d, "OLDONE"); i < 0 || j < 0 || i > j {
		t.Fatalf("order: %d %d\n%s", i, j, d)
	}
}

func TestCapBytes(t *testing.T) {
	s := strings.Repeat("0123456789\n", 10) // 110 bytes
	if got := capBytes(s, 110); got != s {
		t.Fatal("at the bound the text was touched")
	}
	got := capBytes(s, 109)
	if len(got) > 109 || !strings.HasSuffix(got, "was not shown ---\n") {
		t.Fatalf("past the bound: %d %q", len(got), got)
	}
	if got := capBytes(s, 10); len(got) > len(s) || !strings.Contains(got, "cut") {
		t.Fatalf("tiny bound: %q", got)
	}
	// through the detail: the total is bounded
	root := t.TempDir()
	writeLog(t, root, "config.log", "configure:1: checking x\n"+strings.Repeat("compiler said something long\n", 100)+"configure:2: error: e\n", epoch0)
	l := tlim()
	l.MaxLines = 1000
	l.MaxBytes = 300
	if d := configLogDetail(root, l); len(d) > 301 || !strings.Contains(d, "output cut at the byte limit") {
		t.Fatalf("len=%d\n%s", len(d), d)
	}
}

func TestDetailDefusesWorkflowCommands(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "config.log",
		"configure:1: checking x\n::error::fake\n  ::add-mask::x\n##[group]y\n########## evil 1.0 (a/b) — build failed: z\nconfigure:2: error: e\n", epoch0)
	for _, line := range strings.Split(configLogDetail(root, tlim()), "\n") {
		tr := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(tr, "::") || strings.HasPrefix(tr, "##") {
			t.Errorf("line %q would be read as a command", line)
		}
	}
}

// FuzzExtractConfigLogFailure: whatever a build wrote, what comes out is
// bounded, valid text with nothing in it a log would act on.
func FuzzExtractConfigLogFailure(f *testing.F) {
	f.Add([]byte(failedConfigLog))
	f.Add([]byte("configure:1: checking x\n::error::e\n\x1b[2J\xff\nconfigure:2: error: e\n## Cache variables. ##\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		l := configLogLimits{MaxRead: 1 << 20, MaxFiles: 2, MaxCandidates: 4, MaxDirs: 8, MaxLines: 8, MaxLineBytes: 40, MaxBytes: 1 << 10}
		got, _ := extractConfigLogFailure(data, l)
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8: %q", got)
		}
		lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		if got != "" && len(lines) > l.MaxLines {
			t.Fatalf("%d lines, bound %d", len(lines), l.MaxLines)
		}
		for _, line := range lines {
			if len(line) > l.MaxLineBytes+3+2 {
				t.Fatalf("line of %d bytes: %q", len(line), line)
			}
			for _, r := range line {
				if r != '\t' && !unicode.IsPrint(r) {
					t.Fatalf("unprintable %U in %q", r, line)
				}
			}
			tr := strings.TrimLeft(line, " \t")
			if strings.HasPrefix(tr, "::") || strings.HasPrefix(tr, "##") {
				t.Fatalf("command-looking line %q", line)
			}
		}
	})
}

func TestReadLogTailErrorsAreReported(t *testing.T) {
	dir := t.TempDir()
	p := writeLog(t, dir, "config.log", "x\n", epoch0)
	if _, _, err := readLogTail(filepath.Join(dir, "gone"), 10); err == nil || !os.IsNotExist(err) {
		t.Fatalf("missing file: %v", err)
	}
	orig := openLogFile
	t.Cleanup(func() { openLogFile = orig })
	openLogFile = func(*os.Root, string) (*os.File, error) { return nil, os.ErrPermission }
	if _, _, err := readLogTail(p, 10); err != os.ErrPermission {
		t.Fatalf("open error: %v", err)
	}
	openLogFile = func(rt *os.Root, rel string) (*os.File, error) {
		f, err := rt.Open(rel)
		if err == nil {
			f.Close() // Stat on a closed file fails
		}
		return f, err
	}
	if _, _, err := readLogTail(p, 10); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("fstat error: %v", err)
	}
	// and the detail says so, keeping the original error line first
	if d := configLogDetail(dir, tlim()); !strings.Contains(d, "NOT READABLE") || !strings.Contains(d, "closed") {
		t.Fatalf("detail = %q", d)
	}
}

func TestFindReportsADirectoryItCouldNotEnter(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root enters anything")
	}
	root := t.TempDir()
	writeLog(t, root, "ok/config.log", "x", epoch0)
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	got, _, err := findConfigLogs(root, tlim())
	if err == nil || len(got) != 1 {
		t.Fatalf("err=%v found=%d: the readable sibling must still be found and the loss said", err, len(got))
	}
	if d := configLogDetail(root, tlim()); !strings.Contains(d, "could not be searched in full") {
		t.Fatalf("detail = %q", d)
	}
}

func TestReadLogTailRefusesAFileSwappedAfterTheWalk(t *testing.T) {
	dir := t.TempDir()
	p := writeLog(t, dir, "config.log", "walked\n", epoch0)
	other := writeLog(t, dir, "other", "swapped in\n", epoch0)
	orig := openLogFile
	t.Cleanup(func() { openLogFile = orig })
	// a different regular file than the one Lstat saw
	openLogFile = func(*os.Root, string) (*os.File, error) { return os.Open(other) }
	if _, _, err := readLogTail(p, 100); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("swapped file: %v", err)
	}
	// the same file stays readable
	openLogFile = orig
	if data, _, err := readLogTail(p, 100); err != nil || string(data) != "walked\n" {
		t.Fatalf("same file: %q %v", data, err)
	}
	// not a regular file at all (the same inode check alone would not say so)
	openLogFile = func(*os.Root, string) (*os.File, error) { return os.Open(dir) }
	if _, _, err := readLogTail(p, 100); err == nil {
		t.Fatal("a directory was read")
	}
}

func TestReadLogTailReadError(t *testing.T) {
	dir := t.TempDir()
	p := writeLog(t, dir, "config.log", "some text\n", epoch0)
	orig := openLogFile
	t.Cleanup(func() { openLogFile = orig })
	openLogFile = func(rt *os.Root, rel string) (*os.File, error) { return rt.OpenFile(rel, os.O_WRONLY, 0) }
	if _, _, err := readLogTail(p, 100); err == nil {
		t.Fatal("a read error was swallowed")
	}
}

func TestExtractOnlyTheDump(t *testing.T) {
	for _, in := range []string{"## Cache variables. ##\nac_cv_x=1\n", "\n\n## ---- ##\n## Cache variables. ##\n", ""} {
		got, _ := extractConfigLogFailure([]byte(in), tlim())
		if got != "" {
			t.Errorf("%q gave %q", in, got)
		}
	}
	if _, tr := extractConfigLogFailure([]byte("## Cache variables. ##\n"), tlim()); !tr {
		t.Error("the dump was not recognised")
	}
}
