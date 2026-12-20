package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What a failed build's failures-detail.txt says about config.log.
//
// Seed pass 2f failed on every platform with
//
//	configure: error: C compiler cannot create executables
//
// and the cause — lld not finding absolute paths inside --sysroot — was written
// only to config.log, which went away with the runner. It took a manual
// reproduction to learn what the file had said all along. A failed build's tree
// is kept (see dropBuildTree), so the file is there when the failure is
// recorded; this reads the part of it that explains the failure.
//
// What configure writes there, in order (GNU Autoconf manual, "Introduction" and
// lib/autoconf/general.m4): a header with the invocation and the platform; then,
// per test, `configure:LINE: checking …`, the command (`configure:LINE: $ cc …`),
// the compiler's own output, `configure:LINE: $? = N`, and for a failed compile
// `configure: failed program was:` followed by the program, each line prefixed
// `| `; and `configure:LINE: error: …` when it gives up. Only AT EXIT does the
// exit trap append the three dumps — `## Cache variables. ##`, `## Output
// variables. ##`, `## confdefs.h. ##` — and the last line, `configure: exit N`
// (ac_dump_debugging_info in general.m4). The trailer is hundreds of lines of
// variables and says nothing about WHY, so the failing section is what comes
// BEFORE it: from the last test that began, to the dump.
//
// A multi-line AC_MSG_ERROR reaches the log as one `configure:LINE: error: …`
// line followed by the message's own lines (as_fn_error in general.m4 writes
// "$as_me:$LINENO: error: $2" to the log descriptor), so the error LINE is the
// anchor and the lines after it belong to it. `configure: exit N` closes the
// dump: N = 0 is a configure that succeeded, whose last probe explains nothing.
//
// ⛔ config.log IS UNTRUSTED OUTPUT. A build's own sources decide what it holds.
// So: nothing is followed out of the build tree (the file is opened THROUGH an
// os.Root on the tree, so no component of its path, parent directories
// included, can lead outside; regular files only), everything read and
// everything printed has a bound, a control character is never printed, and a
// line the CI log or the detail file would read as a command of its own is
// defused. Variables are never printed: when the end of the section cannot be
// told, less is printed, never more. And reading it can only ADD to the
// detail: the build's own error is never replaced or hidden by a failure here.

// configLogLimits are the bounds. Separate from the constants so a test can
// sit on each side of every one of them.
type configLogLimits struct {
	MaxRead       int64 // bytes read from the END of one file
	MaxFiles      int   // config.log files reported (the most recently written)
	MaxCandidates int   // config.log files remembered while walking
	MaxDirs       int   // directories visited
	MaxLines      int   // lines of the failing section printed per file
	MaxLineBytes  int   // bytes of one printed line
	MaxBytes      int   // bytes printed over all files
	// MaxSectionBytes bounds the failing section of ONE file, so that the cap
	// over all files (MaxBytes) never has to drop the end of a file — where its
	// error line is. 0 = no bound.
	MaxSectionBytes int
}

var defaultConfigLogLimits = configLogLimits{
	MaxRead:       1 << 20,
	MaxFiles:      2,
	MaxCandidates: 64,
	MaxDirs:       20000,
	MaxLines:      120,
	MaxLineBytes:  512,
	MaxBytes:      16 << 10,
	// two files, each with a header and notes of about 1.5 KiB
	MaxSectionBytes: 6 << 10,
}

const configLogName = "config.log"

// configLogDetail returns the text to APPEND to a failed build's detail: the
// failing section of its most recent config.log files, or "" when the tree is
// gone or holds none (the output is then exactly what it was).
func configLogDetail(root string, lim configLogLimits) (out string) {
	// A defect in this path must not take the factory down while it is recording
	// a failure: the build's own error is what the reader needs.
	defer func() {
		if r := recover(); r != nil {
			out = "\n--- config.log: NOT READABLE (internal error while reading it); the build error above is unchanged ---\n"
		}
	}()
	all, walkCut, err := scanConfigLogs(root, lim)
	found, omitted := trimConfigLogs(all, lim.MaxFiles)
	var b strings.Builder
	for _, c := range found {
		b.WriteString(describeConfigLog(root, c, lim))
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "--- config.log: %d older config.log file(s) were not read (only the %d newest are) ---\n", omitted, lim.MaxFiles)
	}
	if walkCut {
		fmt.Fprintf(&b, "--- config.log: the search stopped after %d directories; later ones were not looked at ---\n", lim.MaxDirs)
	}
	if err != nil {
		fmt.Fprintf(&b, "--- config.log: the build tree could not be searched in full (%s) ---\n", sanitizeLine(err.Error(), lim.MaxLineBytes))
	}
	text := b.String()
	if text == "" {
		return ""
	}
	return "\n" + capBytes(text, lim.MaxBytes)
}

// capBytes cuts s to at most max bytes at a line boundary and says so.
func capBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	const note = "--- config.log: output cut at the byte limit; what follows was not shown ---\n"
	keep := max - len(note)
	if keep < 0 {
		keep = 0
	}
	cut := strings.LastIndexByte(s[:keep], '\n')
	if cut < 0 {
		cut = 0
	} else {
		cut++
	}
	return s[:cut] + note
}

type configLogFile struct {
	path string
	mod  time.Time
}

// The stat of an entry goes through dirEntryInfo (test.go), a seam, so a test
// can make it fail: the file vanishing between the directory read and the stat.

// findConfigLogs is scanConfigLogs cut to the newest lim.MaxFiles.
func findConfigLogs(root string, lim configLogLimits) (found []configLogFile, walkCut bool, err error) {
	all, walkCut, err := scanConfigLogs(root, lim)
	found, _ = trimConfigLogs(all, lim.MaxFiles)
	return found, walkCut, err
}

// trimConfigLogs keeps the first max of fl (already newest first) and says how
// many it dropped.
func trimConfigLogs(fl []configLogFile, max int) (kept []configLogFile, omitted int) {
	if len(fl) > max {
		return fl[:max], len(fl) - max
	}
	return fl, 0
}

// scanConfigLogs walks root for regular files named config.log and returns them
// newest first, at most lim.MaxCandidates. A tree that is not there is not an
// error: there is nothing to say. Symlinks are never followed (WalkDir does not,
// and a symlink named config.log is skipped, not opened).
func scanConfigLogs(root string, lim configLogLimits) (found []configLogFile, walkCut bool, err error) {
	li, lerr := os.Lstat(root)
	switch {
	case errors.Is(lerr, fs.ErrNotExist):
		return nil, false, nil
	case lerr != nil:
		return nil, false, lerr
	case !li.IsDir():
		return nil, false, fmt.Errorf("%s is not a directory", root)
	}
	dirs := 0
	var firstErr error
	// WalkDir's own result is nil here: the callback returns nothing but nil and
	// SkipAll (which WalkDir turns into nil), and every read error reaches the
	// callback as werr, where it is recorded in firstErr.
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if firstErr == nil {
				firstErr = werr
			}
			// WalkDir carries on after a nil return, with the rest of the tree.
			return nil
		}
		if d.IsDir() {
			dirs++
			if dirs > lim.MaxDirs {
				walkCut = true
				return fs.SkipAll
			}
			return nil
		}
		if d.Name() != configLogName || !d.Type().IsRegular() {
			return nil
		}
		info, ierr := dirEntryInfo(d)
		if ierr != nil {
			if firstErr == nil {
				firstErr = ierr
			}
			return nil
		}
		found = append(found, configLogFile{path: p, mod: info.ModTime()})
		if len(found) > lim.MaxCandidates {
			sortNewestFirst(found)
			found = found[:lim.MaxCandidates]
		}
		return nil
	})
	sortNewestFirst(found)
	return found, walkCut, firstErr
}

func sortNewestFirst(fl []configLogFile) {
	sort.Slice(fl, func(i, j int) bool {
		if !fl[i].mod.Equal(fl[j].mod) {
			return fl[i].mod.After(fl[j].mod)
		}
		return fl[i].path < fl[j].path
	})
}

// describeConfigLog is one file's block: a header, then the failing section —
// or the reason it could not be read, which never replaces anything.
func describeConfigLog(root string, c configLogFile, lim configLogLimits) string {
	rel, err := filepath.Rel(root, c.path)
	if err != nil {
		rel = c.path
	}
	rel = sanitizeLine(filepath.ToSlash(rel), lim.MaxLineBytes)
	data, headCut, err := readLogTailIn(root, c.path, lim.MaxRead)
	if err != nil {
		return fmt.Sprintf("--- config.log %s: NOT READABLE (%s); the build error above is unchanged ---\n",
			rel, sanitizeLine(err.Error(), lim.MaxLineBytes))
	}
	if status, ok := configExitStatus(data); ok && status == 0 {
		return fmt.Sprintf("--- config.log %s (written %s): configure itself succeeded (exit 0); nothing in it explains the failure above ---\n",
			rel, c.mod.UTC().Format(time.RFC3339))
	}
	section, trailer := extractConfigLogFailure(data, lim)
	var b strings.Builder
	if trailer {
		fmt.Fprintf(&b, "--- config.log %s (written %s) — the part before the exit dump ---\n", rel, c.mod.UTC().Format(time.RFC3339))
	} else {
		fmt.Fprintf(&b, "--- config.log %s (written %s) — to the end of the file (no exit dump found) ---\n", rel, c.mod.UTC().Format(time.RFC3339))
	}
	if headCut {
		fmt.Fprintf(&b, "(the file is larger than %d bytes: only its last %d were read)\n", lim.MaxRead, lim.MaxRead)
	}
	switch {
	case section != "":
		// extractConfigLogFailure ends every non-empty section with a newline
		b.WriteString(section)
	case headCut && !trailer:
		// the window may lie inside the variable dump: print nothing rather than risk it
		b.WriteString("(nothing printed: the exit dump is not in the part read, so what is there could be variables)\n")
	default:
		b.WriteString("(nothing to show: no test is recorded in the part read)\n")
	}
	return b.String()
}

// openLogFile is replaceable so a test can make the open fail: run as root, a
// file's mode never refuses anything. It opens rel INSIDE root, read-only,
// without following a final symlink and without blocking on a FIFO.
var openLogFile = openInRoot

// readLogTailIn reads at most max bytes from the END of path, which must lie
// under root and be a regular file that is still the one the walk saw. The file
// is opened through an os.Root, so a parent directory swapped for a symlink
// since the walk cannot lead outside root.
func readLogTailIn(root, path string, max int64) (data []byte, headCut bool, err error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil, false, err
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		return nil, false, err
	}
	defer rt.Close()
	li, err := rt.Lstat(rel)
	if err != nil {
		return nil, false, err
	}
	if !li.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	f, err := openLogFile(rt, rel)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return nil, false, errors.New("not a regular file")
	}
	size, off := fi.Size(), int64(0)
	if size > max {
		off, headCut = size-max, true
	}
	// a section reader reads at an offset (pread): nothing to seek, and never
	// more than max bytes
	data, err = io.ReadAll(io.NewSectionReader(f, off, max))
	if err != nil {
		return nil, false, err
	}
	if headCut {
		// the first line is a fragment
		if i := strings.IndexByte(string(data), '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	return data, headCut, nil
}

var (
	// `configure:1234: checking for …` — the start of a test; group 1 is the
	// script's name ($as_me).
	configCheckingRe = regexp.MustCompile(`^([A-Za-z0-9_.+-]+):[0-9]+: checking `)
	// `configure: exit 1` — the last line of the dump, written by
	// ac_dump_debugging_info.
	configExitRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+: exit ([0-9]+)$`)
)

// configErrorRe is the diagnostic of the configure script ITSELF: as_fn_error
// writes `$as_me:$LINENO: error: $2` to the log. A compiler's `cc: error:`, a
// linker's `ld.lld: error:` or `conftest.c:3: error:` carry another name and
// never match: only the name of the script that began the test does.
func configErrorRe(script string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(script) + `(?::[0-9]+)?: error: `)
}

// configExitStatus reads the exit status configure recorded on the last
// non-blank line of the log (`configure: exit N`), if it did.
func configExitStatus(data []byte) (status int, ok bool) {
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		m := configExitRe.FindStringSubmatch(l)
		if m == nil {
			return 0, false
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

const cacheBoxTitle = "## Cache variables. ##"

// extractConfigLogFailure returns the failing section of a config.log tail and
// whether the end-of-run dump was found. Pure: bytes in, text out.
//
// The section runs from the last test that began before the final
// `…: error:` line (or, with no error line, the last test that began) up to the
// exit dump. With no dump — configure was killed, or the read window ends
// inside it — it runs to the end of what was read.
func extractConfigLogFailure(data []byte, lim configLogLimits) (section string, trailerFound bool) {
	lines := strings.Split(string(data), "\n")
	end := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == cacheBoxTitle {
			end = i
			if i > 0 && strings.HasPrefix(lines[i-1], "## -") {
				end = i - 1
			}
			trailerFound = true
			break
		}
	}
	body := lines[:end]
	for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
		body = body[:len(body)-1]
	}
	// The section starts at the LAST test of the part before the dump. Without a
	// test line there is nothing to anchor on, and the lines before the dump may
	// be variables: print nothing (less, never more).
	start, script := -1, ""
	for i := len(body) - 1; i >= 0; i-- {
		if m := configCheckingRe.FindStringSubmatch(body[i]); m != nil {
			start, script = i, m[1]
			break
		}
	}
	if start < 0 {
		return "", trailerFound
	}
	raw := body[start:]
	sel := make([]string, len(raw))
	for i, l := range raw {
		sel[i] = sanitizeLine(l, lim.MaxLineBytes)
	}
	// configure's own error line, if this test ended in one; else the section's
	// last lines are the verdict
	errIdx := -1
	re := configErrorRe(script)
	for i := len(raw) - 1; i >= 0; i-- {
		if re.MatchString(raw[i]) {
			errIdx = i
			break
		}
	}
	sel = cutSection(sel, errIdx, lim.MaxLines, lim.MaxSectionBytes)
	var b strings.Builder
	for _, l := range sel {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String(), trailerFound
}

// cutSection bounds sel to maxLines lines and maxBytes bytes (a bound <= 0 is
// no bound), keeping the beginning — the command and the compiler's own words —
// and the end, which holds the verdict, and saying what was dropped. The line
// at errIdx (configure's `error:` line) and what follows it survive, however
// long the lines before it: a multi-line AC_MSG_ERROR puts its text AFTER that
// line. With no error line (errIdx < 0) the last three lines are the tail.
func cutSection(sel []string, errIdx, maxLines, maxBytes int) []string {
	size := func(ls []string) int {
		n := 0
		for _, l := range ls {
			n += len(l) + 1
		}
		return n
	}
	if (maxLines <= 0 || len(sel) <= maxLines) && (maxBytes <= 0 || size(sel) <= maxBytes) {
		return sel
	}
	ts := errIdx
	if ts < 0 {
		// the last three lines, fewer when the bound is that small; sel is not empty
		n := 3
		if maxLines > 0 && n > maxLines-1 {
			n = max(maxLines-1, 1)
		}
		ts = max(len(sel)-n, 0)
	}
	tail := sel[ts:]
	headAll := sel[:ts]
	// the tail never takes more than half the lines, nor more than half the bytes
	tailNote := 0
	if maxLines > 0 {
		if keep := max(maxLines/2, 1); len(tail) > keep {
			tailNote = len(tail) - keep
			tail = tail[:keep]
		}
	}
	for maxBytes > 0 && len(tail) > 1 && size(tail) > maxBytes/2 {
		tailNote++
		tail = tail[:len(tail)-1]
	}
	// room: the lines left for the head and its marker
	room := len(headAll) + 1
	headN := len(headAll)
	if maxLines > 0 {
		room = maxLines - len(tail)
		if tailNote > 0 {
			room--
		}
		if headN > room {
			headN = max(room-1, 0) // one line for the marker
		}
	}
	for maxBytes > 0 && headN > 0 && size(headAll[:headN])+size(tail) > maxBytes {
		headN--
	}
	out := append([]string{}, headAll[:headN]...)
	if o := len(headAll) - headN; o > 0 && headN+1 <= room {
		out = append(out, fmt.Sprintf("[… %d lines omitted …]", o))
	}
	out = append(out, tail...)
	if tailNote > 0 && (maxLines <= 0 || len(out) < maxLines) {
		out = append(out, fmt.Sprintf("[… %d lines omitted …]", tailNote))
	}
	return out
}

// sanitizeLine makes one line of untrusted text safe to print: valid UTF-8, no
// control or unprintable character (a tab survives), at most max bytes, and
// never a line the CI log or failures-detail.txt would read as a command or as
// the start of another failure:
//
//   - `::name::` is a GitHub Actions workflow command;
//   - `##[name]` is the older spelling of one;
//   - `##########` opens each failure in failures-detail.txt.
//
// All start with `::` or `##`, so any line that does (after leading blanks) is
// prefixed with `> `.
func sanitizeLine(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if max > 0 && len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	s = strings.Map(func(r rune) rune {
		if r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
	// the runner's command parser matches `##[` anywhere in a line
	s = strings.ReplaceAll(s, "##[", "# #[")
	t := strings.TrimLeft(s, " \t")
	if strings.HasPrefix(t, "::") || strings.HasPrefix(t, "##") {
		return "> " + s
	}
	return s
}
