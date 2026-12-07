// Package sourcelock is the record `zpkb lock --sources` writes beside a lock:
// for every pinned project, the sha256 of each source archive its build
// fetches. It is what lets a run that cannot reach the upstream (a sandbox
// whose network namespace sees only a LAN registry) read its sources from a
// store filled beforehand, by digest — Nix's fixed-output derivations, where a
// fetch is allowed to touch the network only because its output hash is
// declared (https://nixos.org/manual/nix/stable/language/advanced-attributes.html#adv-attr-outputHash).
//
// # WHY A FILE BESIDE THE LOCK, NOT A FIELD IN IT
//
// The lock format lives in go-zpkg/artifact and its reader ignores unknown
// per-pin keys, so a field would need a release there and a bump here before
// anything could use it. A sidecar named <lock>.sources needs neither, leaves
// every existing reader of the lock untouched, and can move into the lock
// later without changing what it says.
//
// # FORMAT
//
// Line oriented, UTF-8, bounded (MaxBytes, MaxLines, MaxURL, MaxProject):
//
//	zpkb-sources 1
//	source <project> <sha256-hex> <url>
//	git <project> <url>
//	none <project>
//
// `none` says the project fetches nothing, so its absence is not a hole.
// `git` says a source is a git checkout, which has no archive digest and so
// cannot be served offline. A `#` line is a comment.
package sourcelock

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/go-zpkg/zpkb/fetch"
)

// Bounds of a source lock. A closure of a few hundred projects holds a few
// thousand lines; these are an order of magnitude above that.
const (
	Header     = "zpkb-sources 1"
	MaxBytes   = 8 << 20
	MaxLines   = 100000
	MaxURL     = 2048
	MaxProject = 256
)

// Source is one archive or file a project's build fetches.
type Source struct {
	Project string
	SHA256  string
	URL     string
}

// Lock is the parsed record.
type Lock struct {
	Sources []Source
	// Git is project -> URLs of git sources.
	Git map[string][]string
	// None is the set of projects that fetch nothing.
	None map[string]bool
}

// Path is where the sidecar of the lock at lockPath lives.
func Path(lockPath string) string { return lockPath + ".sources" }

// Read reads and parses the sidecar at path, refusing a file over MaxBytes
// before reading it.
func Read(path string) (Lock, error) {
	f, err := os.Open(path)
	if err != nil {
		return Lock{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return Lock{}, err
	}
	return Parse(data)
}

func fieldOK(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// Parse reads a source lock. It never panics and never allocates more than
// the bounds allow.
func Parse(data []byte) (Lock, error) {
	if len(data) > MaxBytes {
		return Lock{}, fmt.Errorf("source lock: %d bytes, more than the %d a lock may hold", len(data), MaxBytes)
	}
	l := Lock{Git: map[string][]string{}, None: map[string]bool{}}
	byURL := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), MaxURL+MaxProject+128)
	n, sawHeader := 0, false
	for sc.Scan() {
		n++
		if n > MaxLines {
			return Lock{}, fmt.Errorf("source lock: more than %d lines", MaxLines)
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !sawHeader {
			if line != Header {
				return Lock{}, fmt.Errorf("source lock line %d: first line must be %q, got %q (a newer lock format?)", n, Header, trunc(line))
			}
			sawHeader = true
			continue
		}
		f := strings.Fields(line)
		switch {
		case f[0] == "source" && len(f) == 4:
			s := Source{Project: f[1], SHA256: f[2], URL: f[3]}
			if !fieldOK(s.Project, MaxProject) || !fieldOK(s.URL, MaxURL) || !fetch.ValidSHA256(s.SHA256) {
				return Lock{}, fmt.Errorf("source lock line %d: malformed source entry", n)
			}
			if prev, dup := byURL[s.URL]; dup && prev != s.SHA256 {
				return Lock{}, fmt.Errorf("source lock line %d: %s is recorded with two digests (%s, %s)", n, s.URL, prev, s.SHA256)
			}
			byURL[s.URL] = s.SHA256
			l.Sources = append(l.Sources, s)
		case f[0] == "git" && len(f) == 3:
			if !fieldOK(f[1], MaxProject) || !fieldOK(f[2], MaxURL) {
				return Lock{}, fmt.Errorf("source lock line %d: malformed git entry", n)
			}
			l.Git[f[1]] = append(l.Git[f[1]], f[2])
		case f[0] == "none" && len(f) == 2:
			if !fieldOK(f[1], MaxProject) {
				return Lock{}, fmt.Errorf("source lock line %d: malformed none entry", n)
			}
			l.None[f[1]] = true
		default:
			return Lock{}, fmt.Errorf("source lock line %d: not a source, git or none entry: %q", n, trunc(line))
		}
	}
	// A bytes.Reader cannot fail, so the one error the scanner can report is a
	// line longer than the buffer: longer than any entry may be.
	if sc.Err() != nil {
		return Lock{}, fmt.Errorf("source lock line %d: longer than a source entry may be", n+1)
	}
	if !sawHeader {
		return Lock{}, fmt.Errorf("source lock: empty, no %q header", Header)
	}
	return l, nil
}

func trunc(s string) string {
	if len(s) > 80 {
		return strings.ToValidUTF8(s[:80], "?") + "..."
	}
	return s
}

// Expect is URL -> sha256 for fetch.LocalSources.
func (l Lock) Expect() map[string]string {
	m := make(map[string]string, len(l.Sources))
	for _, s := range l.Sources {
		m[s.URL] = s.SHA256
	}
	return m
}

// Knows reports whether the lock says anything about project.
func (l Lock) Knows(project string) bool {
	if l.None[project] || len(l.Git[project]) > 0 {
		return true
	}
	for _, s := range l.Sources {
		if s.Project == project {
			return true
		}
	}
	return false
}

// Render writes the lock, sorted so a diff shows what moved.
func (l Lock) Render() []byte {
	var b bytes.Buffer
	b.WriteString(Header + "\n")
	srcs := append([]Source(nil), l.Sources...)
	sort.Slice(srcs, func(i, j int) bool {
		if srcs[i].Project != srcs[j].Project {
			return srcs[i].Project < srcs[j].Project
		}
		return srcs[i].URL < srcs[j].URL
	})
	for _, s := range srcs {
		fmt.Fprintf(&b, "source %s %s %s\n", s.Project, s.SHA256, s.URL)
	}
	for _, p := range sortedKeys(l.Git) {
		urls := append([]string(nil), l.Git[p]...)
		sort.Strings(urls)
		for _, u := range urls {
			fmt.Fprintf(&b, "git %s %s\n", p, u)
		}
	}
	none := make([]string, 0, len(l.None))
	for p := range l.None {
		none = append(none, p)
	}
	sort.Strings(none)
	for _, p := range none {
		fmt.Fprintf(&b, "none %s\n", p)
	}
	return b.Bytes()
}

func sortedKeys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
