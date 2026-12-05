package main

import (
	"debug/elf"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/config"
	"github.com/go-zpkg/zpkb/moustache"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

// Stable codes of the NEEDED audit, documented in docs/refusal-codes.md.
const (
	codeNeededUndeclared = "BUILD-NEEDED-UNDECLARED"
	codeNeededUnreadable = "BUILD-NEEDED-UNREADABLE"
)

// Bounds. A tree past any of them is REFUSED (BUILD-NEEDED-UNREADABLE), never
// half-read: an audit that stopped at a cap and said "clean" is the failure it
// exists to end.
//
// Variables, not constants, so the tests can hit each bound with a tiny tree.
var (
	neededMaxEntries   = 200000         // directory entries walked in one prefix
	neededMaxFiles     = 1_000_000      // regular files listed in the artifact
	neededMaxELFs      = 20000          // ELF files inspected in the artifact
	neededMaxELFBytes  = int64(1 << 30) // size of one ELF
	neededStoreEntries = 1_000_000      // entries walked in the store to NAME a provider
)

// ⛔ EVERY NEEDED SONAME OF EVERY ELF IN AN ARTIFACT MUST COME FROM SOMEWHERE
// THE ARTIFACT DECLARES. Seed pass 1z linked clang, ncurses++ and libasprintf
// against libc++.so.1 / libc++abi.so.1 / libunwind.so.1 — taken from the
// bootstrap dist by the wrapper — and none of them declared libcxx.llvm.org, so
// a consumer's install could not bring it (go-zpkg/zpkb#164: undeclared
// dependencies). A consumer's closure is read from the RECIPE's `dependencies`,
// so the contract is checked against that.
//
// A NEEDED soname resolves when it is provided by (1) the artifact itself, (2)
// the C library, or (3) a project in the recipe's DECLARED runtime dependencies.
// Limit, stated: (3) is the declared projects' OWN files; a soname a declared
// project merely depends on in turn is not seen, so such a direct link is
// reported and is fixed by declaring it (a direct NEEDED is a direct dependency).
//
// Report by default, fatal with --require-declared-needed — the same two-step
// as `zpkb builder --require-sonames`: a fleet that has never been audited
// cannot be turned red in one commit.

// libcSonamePattern is the glibc/musl ABI set: the libraries the C library
// project provides. The loader, vdso and the libc.so family.
var libcSonamePattern = regexp.MustCompile(`^(ld-linux.*\.so.*|ld-musl-.*\.so.*|linux-vdso\.so\.1|linux-gate\.so\.1|libc\.so\.[0-9]+|libc\.musl-.*\.so.*|lib(m|dl|pthread|rt|util|resolv|nsl|crypt|anl|BrokenLocale|thread_db|mvec|nss_[a-z]+)\.so\.[0-9]+)$`)

func isLibcSoname(s string) bool { return libcSonamePattern.MatchString(s) }

// providedSonames is the set of file names under root (symlinks included, so a
// `libfoo.so.1 -> libfoo.so.1.2.3` counts), read within neededMaxEntries.
func providedSonames(root string) (map[string]bool, error) {
	set := map[string]bool{}
	n := 0
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if n++; n > neededMaxEntries {
			return fmt.Errorf("more than %d entries under %s", neededMaxEntries, root)
		}
		if !d.IsDir() {
			set[d.Name()] = true
		}
		return nil
	})
	return set, err
}

// statOpenFile is a seam: a test forces the failure of a stat on an open file,
// which no real file system makes easy to provoke.
var statOpenFile = func(f *os.File) (fs.FileInfo, error) { return f.Stat() }

// elfNeeded reads the DT_NEEDED of path. isELF is false for a file that is not
// one (not an error); an unreadable or malformed ELF is an error.
func elfNeeded(path string) (needed []string, isELF bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := statOpenFile(f)
	if err != nil {
		return nil, false, err
	}
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != "\x7fELF" {
		return nil, false, nil // too short to be one, or another format
	}
	if fi.Size() > neededMaxELFBytes {
		return nil, true, fmt.Errorf("%d bytes, past the %d cap", fi.Size(), neededMaxELFBytes)
	}
	ef, err := elf.NewFile(f)
	if err != nil {
		return nil, true, err
	}
	needed, err = ef.DynString(elf.DT_NEEDED) // no dynamic section: nil, nil
	return needed, true, err
}

// providerProject names the project of a store path `<store>/<project>/v<ver>…/…`.
func providerProject(store, path string) string {
	rel, _ := filepath.Rel(store, path) // unrelatable: rel is "", which names no project
	var proj []string
	for _, e := range strings.Split(rel, string(filepath.Separator)) {
		if versionDir.MatchString(e) {
			break
		}
		proj = append(proj, e)
	}
	return strings.Join(proj, "/")
}

var versionDir = regexp.MustCompile(`^v[0-9]`)

// whoProvides names what provides soname, for the message: first the resolved
// build dependencies that are not declared (the usual culprit), then the store.
func whoProvides(soname, store string, env []moustache.Dep, declared map[string]bool) string {
	for _, d := range env {
		if declared[d.Project] {
			continue
		}
		set, _ := providedSonames(d.Path) // unreadable: a partial or nil set, read as "not here"
		if set[soname] {
			return d.Project + " (" + d.Path + ")"
		}
	}
	found := ""
	n := 0
	_ = filepath.WalkDir(store, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > neededStoreEntries || found != "" {
			return filepath.SkipAll
		}
		if !d.IsDir() && d.Name() == soname {
			if proj := providerProject(store, p); proj != "" {
				found = proj + " (" + p + ")"
			}
		}
		return nil
	})
	if found == "" {
		return "no project found in " + store
	}
	return found
}

// auditNeeded checks the ELF files under install against the contract above.
// declared is the set of the recipe's runtime-dependency projects; env the
// resolved dependency prefixes of the build; store the root providers are
// looked up in. Every finding is one line starting with its code.
func auditNeeded(install, store string, env []moustache.Dep, declared map[string]bool) []string {
	var out []string
	self, err := providedSonames(install)
	if err != nil {
		return []string{fmt.Sprintf("%s: %s: %v", codeNeededUnreadable, install, err)}
	}
	have := map[string]bool{}
	for _, d := range env {
		if !declared[d.Project] {
			continue
		}
		set, err := providedSonames(d.Path)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: declared dependency %s: %v", codeNeededUnreadable, d.Project, err))
			continue
		}
		for s := range set {
			have[s] = true
		}
	}
	var elfs []string
	n := 0
	tooMany := false
	_ = filepath.WalkDir(install, func(p string, d fs.DirEntry, _ error) error {
		// providedSonames read this tree a moment ago, so an entry that now
		// fails is reported by elfNeeded below, where the path is known.
		if d == nil || !d.Type().IsRegular() {
			return nil
		}
		n++
		if n > neededMaxFiles {
			tooMany = true
			return filepath.SkipAll
		}
		elfs = append(elfs, p)
		return nil
	})
	if tooMany {
		out = append(out, fmt.Sprintf("%s: more than %d files in the artifact; the audit refuses to read part of it", codeNeededUnreadable, neededMaxFiles))
	}
	seen := map[string]bool{}
	inspected := 0
	for _, p := range elfs {
		needed, isELF, err := elfNeeded(p)
		rel, _ := filepath.Rel(install, p)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("%s: %s: %v", codeNeededUnreadable, rel, err))
			continue
		case !isELF:
			continue
		}
		if inspected++; inspected > neededMaxELFs {
			out = append(out, fmt.Sprintf("%s: more than %d ELF files in the artifact; the audit refuses to read part of it", codeNeededUnreadable, neededMaxELFs))
			break
		}
		for _, s := range needed {
			s = filepath.Base(s)
			key := rel + "\x00" + s
			if self[s] || have[s] || isLibcSoname(s) || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, fmt.Sprintf("%s: %s NEEDS %s, provided by %s, which the recipe does not declare as a runtime dependency — "+
				"declare it under `dependencies:`, or disable the auto-detection that linked it (see docs/refusal-codes.md)",
				codeNeededUndeclared, rel, s, whoProvides(s, store, env, declared)))
		}
	}
	slices.Sort(out)
	return out
}

// declaredRuntime is the set of projects the recipe declares as runtime
// dependencies for the target.
func declaredRuntime(rec *pantry.Recipe, tgt target.Target, version string) map[string]bool {
	m := map[string]bool{}
	for _, spec := range build.EvalLinkDepsAt(rec.Dependencies, tgt, version) {
		m[depName(spec)] = true
	}
	return m
}

// auditNeededOf runs the audit on a finished build. Findings are printed to
// stderr; with --require-declared-needed they are also returned as an error.
func (f *factory) auditNeededOf(rec *pantry.Recipe, proj string, res build.Result) error {
	if res.Install == "" {
		return nil // no install prefix at all: there is no tree to read (a stubbed build)
	}
	findings := auditNeeded(res.Install, config.ZpkgDir(), res.BuildEnv, declaredRuntime(rec, f.tgt, res.Version))
	if len(findings) == 0 {
		return nil
	}
	for _, l := range findings {
		fmt.Fprintf(f.stderr, "factory: %s %s: %s\n", proj, res.Version, l)
	}
	// A seed run (--seed-ledger) is always fatal: its outputs are the next
	// pass's toolchain closure, resolved from the recipes' declarations, and
	// `zpkb builder --require-sonames` refuses a closure with an unprovided
	// soname. Pass 1 of 2026-12-13 published gettext, ncurses and llvm.org NEEDing
	// libc++.so.1 with no declared provider; pass 2 stopped before compiling.
	if !f.requireDeclaredNeeded && !f.seeded {
		return nil
	}
	return fmt.Errorf("%d NEEDED finding(s), first: %s", len(findings), findings[0])
}
