package main

import (
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// stubScriptHead is how every stub artifact.StubBinsStaged writes begins; a file
// under <root>/usr/bin that does not begin with it is not one of ours and is
// not judged here.
const stubScriptHead = "#!/bin/sh\nexport LD_LIBRARY_PATH=\""

// maxStubBytes bounds what is read of a candidate stub: a real one is a few
// hundred bytes plus the closure's library path.
const maxStubBytes = 1 << 20

// auditStubTargets refuses the stubs of a staged rootfs whose target cannot
// start, and returns a report plus how many.
//
// A stub is `exec "/zpkg/<project>/v<ver>-h<hash>/bin/<name>"`, and the shell
// that runs it says only
//
//	/usr/bin/gzip: line 3: /zpkg/gnu.org/gzip/v1.14-haohs2oixbimuiszf/bin/gzip:
//	cannot execute: required file not found
//
// — deep inside gettext's configure, attributed to whatever ran first, with the
// build's whole toolchain already paid for (seed pass 1g, job 141085775261, log
// line 20866: `make` exit 127). The tree can answer the question before any
// build starts, in two parts:
//
//   - the TARGET must exist at the GUEST path the stub names (the symlinks
//     inside the rootfs are followed as the guest would, never the host's);
//   - an ELF target's PT_INTERP must resolve in the same rootfs. "required file
//     not found" is what the shell prints for a file that EXISTS and whose
//     loader does not, which looks exactly like an absent file.
//
// Unlike the soname census this is not opt-in: a stub whose target cannot start
// has no legitimate use, and writing one is the stager's own mistake.
func auditStubTargets(root string) (report string, bad int) {
	binDir := filepath.Join(root, "usr", "bin")
	ents, err := os.ReadDir(binDir)
	if err != nil {
		return "builder: no /usr/bin to audit, so no stub target was checked", 0
	}
	var problems []string
	checked := 0
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		target, ok := stubTarget(filepath.Join(binDir, e.Name()))
		if !ok {
			continue
		}
		checked++
		if why := stubTargetProblem(root, target); why != "" {
			problems = append(problems, fmt.Sprintf("  /usr/bin/%s -> %s: %s", e.Name(), target, why))
		}
	}
	if len(problems) == 0 {
		return fmt.Sprintf("builder: all %d stub target(s) exist and have a loader", checked), 0
	}
	sort.Strings(problems)
	return fmt.Sprintf("builder: %d of %d stub target(s) cannot start — a build that calls one exits 127:\n%s",
		len(problems), checked, strings.Join(problems, "\n")), len(problems)
}

// stubTarget returns the path a stub execs, or false when the file is not a
// stub this program's dependency wrote.
func stubTarget(file string) (string, bool) {
	// A file that cannot be opened or read yields no bytes, and no bytes do not
	// carry the stub's first line: one test below holds both failures.
	b, _ := readHead(file)
	if !strings.HasPrefix(string(b), stubScriptHead) {
		return "", false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, `exec "`); ok {
			return unDQ(rest)
		}
	}
	return "", false
}

// readHead returns at most maxStubBytes of file, and nothing when it cannot be
// opened.
func readHead(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxStubBytes))
}

// unDQ reads a double-quoted sh string up to its closing quote, undoing the
// backslash escapes artifact's shDQ writes.
func unDQ(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '"':
			return b.String(), true
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

// stubRefusals is the structured form of the audit: one refusal per stub that
// cannot start, with its stable code (STAGE-STUB-TARGET-ABSENT or
// STAGE-INTERP-ABSENT), the stub, and what it needed.
func stubRefusals(root string) []stageRefusal {
	binDir := filepath.Join(root, "usr", "bin")
	// A missing usr/bin lists nothing: no stub, no refusal.
	ents, _ := os.ReadDir(binDir)
	var out []stageRefusal
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		target, ok := stubTarget(filepath.Join(binDir, e.Name()))
		if !ok {
			continue
		}
		code, expected, why := stubTargetFinding(root, target)
		if why == "" {
			continue
		}
		out = append(out, stageRefusal{Code: code, File: "/usr/bin/" + e.Name(), Expected: expected, Detail: "-> " + target + ": " + why})
	}
	return out
}

// stubTargetProblem says why target cannot start inside root, or "".
func stubTargetProblem(root, target string) string {
	_, _, why := stubTargetFinding(root, target)
	return why
}

// stubTargetFinding is stubTargetProblem with the code and the expected path.
func stubTargetFinding(root, target string) (code, expected, why string) {
	host, ok := resolveInRoot(root, target)
	if !ok {
		return codeStubTargetAbsent, target, "the target is absent from the rootfs"
	}
	f, err := elf.Open(host)
	if err != nil {
		return "", "", "" // a script or another format: its own interpreter is its own business
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		// A section reader over the file: it cannot fail where the header
		// parsed. A NUL-only name is an empty path, and resolves to the root.
		raw, _ := io.ReadAll(io.LimitReader(p.Open(), 4096))
		interp := strings.TrimRight(string(raw), "\x00")
		if _, ok := resolveInRoot(root, interp); !ok {
			return codeInterpAbsent, interp, fmt.Sprintf("its loader %s is absent from the rootfs (the shell reports this as \"required file not found\")", interp)
		}
	}
	return "", "", ""
}

// maxLinkHops is the kernel's own bound on following symlinks (ELOOP at 40).
const maxLinkHops = 40

// resolveInRoot resolves a GUEST path inside root the way the guest's kernel
// would: an absolute symlink target is taken from root, never from the host's
// /, and ".." stays inside root. It returns the host path and whether every
// component exists.
func resolveInRoot(root, guest string) (string, bool) {
	queue := strings.Split(guest, "/")
	cur := "/"
	hops := 0
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			cur = path.Dir(cur)
			continue
		}
		next := path.Join(cur, c)
		host := filepath.Join(root, filepath.FromSlash(next))
		// Readlink answers "is it a link" and "what does it say" in one call:
		// it fails with EINVAL on anything else that exists.
		t, err := os.Readlink(host)
		if err != nil {
			if _, serr := os.Lstat(host); serr != nil {
				return "", false
			}
			cur = next
			continue
		}
		hops++
		if hops > maxLinkHops {
			return "", false
		}
		if path.IsAbs(t) {
			cur = "/"
		}
		queue = append(strings.Split(t, "/"), queue...)
	}
	return filepath.Join(root, filepath.FromSlash(cur)), true
}
