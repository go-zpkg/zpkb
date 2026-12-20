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
// ⛔ config.log IS UNTRUSTED OUTPUT. A build's own sources decide what it holds.
// So: nothing is followed out of the build tree (no symlinks, regular files
// only), everything read and everything printed has a bound, a control
// character is never printed, and a line the CI log or the detail file would
// read as a command of its own is defused. And reading it can only ADD to the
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
}

var defaultConfigLogLimits = configLogLimits{
	MaxRead:       1 << 20,
	MaxFiles:      2,
	MaxCandidates: 64,
	MaxDirs:       20000,
	MaxLines:      120,
	MaxLineBytes:  512,
	MaxBytes:      16 << 10,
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
	found, walkCut, err := findConfigLogs(root, lim)
	var b strings.Builder
	for _, c := range found {
		b.WriteString(describeConfigLog(root, c, lim))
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
	const note = "--- config.log: output cut at the byte limit ---\n"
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

// findConfigLogs walks root for regular files named config.log and returns the
// newest lim.MaxFiles. A tree that is not there is not an error: there is
// nothing to say. Symlinks are never followed (WalkDir does not, and a symlink
// named config.log is skipped, not opened).
func findConfigLogs(root string, lim configLogLimits) (found []configLogFile, walkCut bool, err error) {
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
	if len(found) > lim.MaxFiles {
		found = found[:lim.MaxFiles]
	}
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
	data, headCut, err := readLogTail(c.path, lim.MaxRead)
	if err != nil {
		return fmt.Sprintf("--- config.log %s: NOT READABLE (%s); the build error above is unchanged ---\n",
			rel, sanitizeLine(err.Error(), lim.MaxLineBytes))
	}
	section, trailer := extractConfigLogFailure(data, lim)
	var b strings.Builder
	fmt.Fprintf(&b, "--- config.log %s (written %s) — the part before the exit dump ---\n", rel, c.mod.UTC().Format(time.RFC3339))
	if headCut {
		fmt.Fprintf(&b, "(the file is larger than %d bytes: only its last %d were read)\n", lim.MaxRead, lim.MaxRead)
	}
	if section == "" {
		b.WriteString("(nothing to show: the file is empty or holds no printable text)\n")
	} else {
		// extractConfigLogFailure ends every non-empty section with a newline
		b.WriteString(section)
	}
	if !trailer {
		fmt.Fprintf(&b, "--- no `## Cache variables. ##` dump found in the last %d bytes: this is the end of what was read ---\n", lim.MaxRead)
	}
	return b.String()
}

// openLogFile is replaceable so a test can make the open or the fstat fail:
// run as root, a file's mode never refuses anything.
var openLogFile = openNoFollow

// readLogTail reads at most max bytes from the END of path, which must be a
// regular file that is still the one the walk saw (not a symlink swapped in
// since).
func readLogTail(path string, max int64) (data []byte, headCut bool, err error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, false, err
	}
	if !li.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	f, err := openLogFile(path)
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
	// `configure:1234: error: …` / `configure: error: …` — the script's own
	// diagnostic. A compiler's `conftest.c:3:1: error:` has two numbers and does
	// not match.
	configErrorRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+(?::[0-9]+)?: error: `)
	// `configure:1234: checking for …` — the start of a test.
	configCheckingRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+:[0-9]+: checking `)
)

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
	errIdx := -1
	for i := len(body) - 1; i >= 0; i-- {
		if configErrorRe.MatchString(body[i]) {
			errIdx = i
			break
		}
	}
	from := len(body) - 1
	if errIdx >= 0 {
		from = errIdx
	}
	start := -1
	for i := from; i >= 0; i-- {
		if configCheckingRe.MatchString(body[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		// no test began: whatever came last, bounded
		start = from - lim.MaxLines + 1
		if errIdx < 0 {
			start = len(body) - lim.MaxLines
		}
		if start < 0 {
			start = 0
		}
	}
	sel := body[start:]
	if lim.MaxLines > 0 && len(sel) > lim.MaxLines {
		// Keep the beginning — the command and the compiler's own words — and the
		// last lines, which hold the verdict; drop the middle and say so.
		tail := 3
		if tail >= lim.MaxLines {
			tail = lim.MaxLines - 1
		}
		// tail <= MaxLines-1, so head is never negative
		head := lim.MaxLines - tail - 1
		omitted := len(sel) - head - tail
		kept := append([]string{}, sel[:head]...)
		kept = append(kept, fmt.Sprintf("[… %d lines omitted …]", omitted))
		kept = append(kept, sel[len(sel)-tail:]...)
		sel = kept
	}
	var b strings.Builder
	for _, l := range sel {
		b.WriteString(sanitizeLine(l, lim.MaxLineBytes))
		b.WriteByte('\n')
	}
	return b.String(), trailerFound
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
	t := strings.TrimLeft(s, " \t")
	if strings.HasPrefix(t, "::") || strings.HasPrefix(t, "##") {
		return "> " + s
	}
	return s
}
