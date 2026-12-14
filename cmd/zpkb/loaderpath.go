package main

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
)

// A NEEDED soname is resolved by the loader FOR ONE BINARY, not by the tree.
//
// ld.so(8) looks a library up in this order: DT_RPATH (only when the binary has
// no DT_RUNPATH), LD_LIBRARY_PATH, DT_RUNPATH, the ld.so.cache, the default
// directories. Seed pass 1h printed "every NEEDED soname is provided (53
// distinct)" with libpcre2-8.so.0 sitting in a carried pcre.org/v2 prefix, and
// then every test that ran the seed grep died with "libpcre2-8.so.0: cannot
// open shared object file" (log lines 1102, 1109, 1581): grep has no RUNPATH,
// and the environment a test runs in is composed from the registry's DECLARED
// dependencies of what it asks for, which never named pcre. The census asked
// whether the file exists somewhere in the rootfs; the loader asks whether it is
// in a directory it searches.
//
// So the loader path of a binary is modelled as what it is at run time:
//
//   - its DT_RPATH and DT_RUNPATH, $ORIGIN expanded, absolute entries read
//     inside the rootfs;
//   - the library directories of its own package, which are on the path whenever
//     the package is (PATH puts its bin, the environment puts its lib);
//   - the library directories of the packages its package DECLARES as runtime
//     dependencies, which zpkx puts there;
//   - the library directories of the STAGED provider of every implicit system
//     group one of its ELFs NEEDs (libc, libstdc++, the gcc runtime, libc++,
//     libc++abi, libunwind). zpkx does not use the declared closure alone: it runs
//     artifact.CompleteClosure (internal/app/main.go:657, LibPath at :661), whose
//     completeELF adds those projects by themselves for a soname nothing
//     declares (seed pass 2b, run 49338637459: libcxx.llvm.org "completes the
//     closure", and the census refused libc++.so.1 for gettext, ncurses and
//     clang). The soname -> project answer is artifact.ImplicitSonameProject,
//     never a copy; a soname whose provider is not staged stays unresolved.
//     That model holds whatever ZPKG_IMPLICIT_ROOTS=none does: zpkx never sets
//     ImplicitRootsOff itself (only the environment variable does, and only the
//     bootstrap wrapper exports it), and the census describes a consumer's
//     install, which completes the closure;
//   - the directory that holds libc.so.6. The seed has no system libc, so every
//     process finds libc through that directory, in every environment, and that
//     makes it the one directory certain to be searched.
//
// The last one is where a carried library is made reachable (linkOffPath).

// depClosureOf is the declared runtime closure of one staged package, read
// through resolveClosureFor, the seam a test must use: it must not depend on a
// registry answering.
func depClosureOf(proj, ver, osn, arch string) ([]artifact.Resolved, error) {
	return resolveClosureFor(map[string]string{proj: "=" + ver}, osn, arch)
}

// stagedPackage is one <project>/v<version>-h<hash> directory of the rootfs.
type stagedPackage struct{ proj, ver, path string }

// stagedPackages lists every version directory under zpkgDir.
func stagedPackages(zpkgDir string) []stagedPackage {
	var out []stagedPackage
	_ = filepath.WalkDir(zpkgDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == zpkgDir || !legacyVersionDir(d.Name()) {
			return nil
		}
		rel, _ := filepath.Rel(zpkgDir, p)
		out = append(out, stagedPackage{
			proj: filepath.ToSlash(filepath.Dir(rel)),
			ver:  d.Name()[1:strings.LastIndex(d.Name(), "-h")],
			path: p,
		})
		return fs.SkipDir
	})
	return out
}

// prefixLibDirs are the directories of a prefix the loader path takes from it:
// the list artifact.LibDirs uses, `lib`, `lib64` and `lib/glibc-*`.
//
// Every path is resolved INSIDE root (resolveInRoot): a symlink of the staged
// tree is the guest's, never the host's, so the host's /lib cannot answer for it.
func prefixLibDirs(root, prefix string) []string {
	var out []string
	for _, d := range []string{"lib", "lib64"} {
		if _, ok := dirInRoot(root, filepath.Join(prefix, d)); ok {
			out = append(out, filepath.Join(prefix, d))
		}
	}
	if h, ok := dirInRoot(root, filepath.Join(prefix, "lib")); ok {
		ents, _ := os.ReadDir(h) // an unreadable lib directory is the walk's refusal
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "glibc-") {
				out = append(out, filepath.Join(prefix, "lib", e.Name()))
			}
		}
	}
	return out
}

// rootGuestPath is the path a host path under root has inside the rootfs, or
// false when it is not under root.
func rootGuestPath(root, host string) (string, bool) {
	rel, err := filepath.Rel(root, host)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return "/" + filepath.ToSlash(rel), true
}

// dirInRoot resolves the host path of a directory of the rootfs inside root and
// reports whether it exists and is a directory.
func dirInRoot(root, host string) (string, bool) {
	g, ok := rootGuestPath(root, host)
	if !ok {
		return "", false
	}
	h, found := resolveInRoot(root, g)
	st, err := os.Stat(h)
	if found && err == nil && st.IsDir() {
		return h, true
	}
	return "", false
}

// loaderBase are the directories that hold libc.so.6 (a file or a link).
func loaderBase(zpkgDir string) []string {
	seen := map[string]bool{}
	_ = filepath.WalkDir(zpkgDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "libc.so.6" {
			seen[filepath.Dir(p)] = true
		}
		return nil
	})
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// expandOrigin turns the DT_RPATH/DT_RUNPATH strings of the binary at path into
// directories of the rootfs.
//
// ⛔ CONFINED TO THE ROOTFS. $ORIGIN is the GUEST directory of the binary, the
// result is cleaned as a guest path ("/.." is "/") and only then placed under
// root, so `$ORIGIN/../../../..` or `/zpkg/../../..` cannot name a host directory.
func expandOrigin(entries []string, bin, root string) []string {
	origin, ok := rootGuestPath(root, filepath.Dir(bin))
	if !ok {
		origin = "/"
	}
	var out []string
	for _, e := range entries {
		for _, part := range strings.Split(e, ":") {
			if part == "" {
				continue
			}
			part = strings.NewReplacer("${ORIGIN}", origin, "$ORIGIN", origin,
				"${LIB}", "lib64", "$LIB", "lib64", "${PLATFORM}", "", "$PLATFORM", "").Replace(part)
			if !strings.HasPrefix(part, "/") {
				continue // a relative entry depends on the cwd: not a place to count on
			}
			out = append(out, filepath.Join(root, filepath.FromSlash(path.Clean(part))))
		}
	}
	return out
}

// hasLib reports whether dir holds a library called name, resolved INSIDE root
// the way the guest's kernel would: a link whose target is absent (a dangling
// link) is ABSENT, an absolute link is read from root, never from the host's /,
// and a directory is not a library.
func hasLib(root, dir, name string) bool {
	g, ok := rootGuestPath(root, dir)
	if !ok {
		return false
	}
	h, found := resolveInRoot(root, path.Join(g, name))
	st, err := os.Lstat(h)
	return found && err == nil && !st.IsDir()
}

// loaderCensus is what the loader would not find. needed and unresolved map a
// soname to the files that ask for it; unresolved is the subset a loader fails
// on.
type loaderCensus struct {
	needed, unresolved map[string][]string
	st                 *censusState // what the census could not read or would not read
}

// censusState is shared by every scan of one census.
type censusState struct {
	problems []stageRefusal
	files    int
	stopped  bool
}

// The census reads at most censusMaxFiles regular files, and no ELF larger than
// censusMaxBytes: a staged tree is signed artifacts, but a hostile or broken one
// must be refused with a code (STAGE-CENSUS-BOUND), not scanned for an hour or
// read until memory runs out. A glibc or LLVM library is far below both.
var (
	censusMaxFiles       = 4_000_000
	censusMaxBytes int64 = 4 << 30
)

// Seams, so a test can pose a directory or a file the census cannot read on any
// platform.
var (
	censusWalk = filepath.WalkDir
	censusOpen = func(p string) (censusFile, error) { return os.Open(p) }
)

// problem records a refusal the census owes: it never skips what it cannot read.
func (c loaderCensus) problem(code, file, expected, detail string) {
	c.st.problems = append(c.st.problems, stageRefusal{Code: code, File: file, Expected: expected, Detail: detail})
}

// censusLoader resolves every DT_NEEDED of every ELF of the rootfs the way ld.so
// does for that binary (see above).
func censusLoader(o stageOptions, zpkgDir string) loaderCensus {
	c := loaderCensus{needed: map[string][]string{}, unresolved: map[string][]string{}, st: &censusState{}}
	base := loaderBase(zpkgDir)
	pkgs := stagedPackages(zpkgDir)
	scan := c.scanner(o)
	implicit := implicitProviderDirs(o, pkgs)
	for _, pkg := range pkgs {
		env := append([]string(nil), base...)
		env = append(env, prefixLibDirs(o.Root, pkg.path)...)
		if deps, err := depClosureOf(pkg.proj, pkg.ver, o.OS, o.Arch); err != nil {
			// Without the declared dependencies every cross-package reference would
			// read as unresolved; the package's own dependencies are unknown, so
			// say so and take every staged package's directories instead.
			o.Log(fmt.Sprintf("builder: loader path of %s %s: declared dependencies unreadable (%v); every staged library directory is counted", pkg.proj, pkg.ver, err))
			for _, other := range pkgs {
				env = append(env, prefixLibDirs(o.Root, other.path)...)
			}
		} else {
			for _, r := range deps {
				m, _ := filepath.Glob(filepath.Join(zpkgDir, filepath.FromSlash(r.Project), "v"+r.Version.Raw+"-h*"))
				for _, dp := range m {
					env = append(env, prefixLibDirs(o.Root, dp)...)
				}
			}
		}
		scan(pkg.path, env, nil, implicit)
	}
	// An ELF under no version directory has only what every process has: no
	// package, so no closure to complete.
	owned := map[string]bool{}
	for _, pkg := range pkgs {
		owned[pkg.path] = true
	}
	scan(zpkgDir, base, owned, nil)
	return c
}

// implicitProviderDirs maps each project artifact.ImplicitSonameProject can name
// (glibc, libstdc++, the gcc runtime, libcxx.llvm.org) to the library directories
// of its STAGED versions. zpkx composes a command's environment from
// artifact.CompleteClosure, which adds those projects on its own whenever a
// package's ELFs NEED one of their sonames, declared or not (completeELF, through
// implicitRoots). A package that is staged but declares none of them therefore
// finds them at run time, and the census must not call that unresolved.
//
// A project that is not staged has no entry: a soname whose implicit provider is
// absent from the rootfs stays unresolved, as before. The mapping soname -> project
// is always asked of artifact.ImplicitSonameProject, never copied here.
func implicitProviderDirs(o stageOptions, pkgs []stagedPackage) map[string][]string {
	out := map[string][]string{}
	for _, p := range pkgs {
		out[p.proj] = append(out[p.proj], prefixLibDirs(o.Root, p.path)...)
	}
	return out
}

// censusScanner returns the function that resolves every DT_NEEDED of the ELFs
// under a directory against env, and records the result in c.
//
// implicit maps a project to its staged library directories; a NEEDED soname the
// loader path does not hold is also looked for in the directories of the project
// artifact.ImplicitSonameProject names for it, which zpkx completes the closure
// with. nil means the files scanned belong to no package.
func (c loaderCensus) scanner(o stageOptions) func(top string, env []string, skip map[string]bool, implicit map[string][]string) {
	return func(top string, env []string, skip map[string]bool, implicit map[string][]string) {
		if c.st.stopped {
			return
		}
		_ = censusWalk(top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == top && errors.Is(err, fs.ErrNotExist) {
					return nil // nothing staged here: nothing to resolve
				}
				c.problem(codeCensusUnreadable, p, "a readable directory or file", err.Error())
				return nil
			}
			if d.IsDir() {
				if skip[p] {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if c.st.files++; c.st.files > censusMaxFiles {
				c.st.stopped = true
				c.problem(codeCensusBound, top, fmt.Sprintf("at most %d files", censusMaxFiles), "the staged tree holds more files than the census reads; it stopped there")
				return fs.SkipAll
			}
			f, fh, ok := c.openELF(p)
			if !ok {
				return nil
			}
			defer fh.Close()
			libs, err1 := f.DynString(elf.DT_NEEDED)
			rpath, err2 := f.DynString(elf.DT_RPATH)
			runpath, err3 := f.DynString(elf.DT_RUNPATH)
			if err := errors.Join(err1, err2, err3); err != nil {
				c.problem(codeCensusUnreadable, p, "a readable dynamic section", err.Error())
				return nil
			}
			var dirs []string
			if len(runpath) == 0 { // ld.so ignores DT_RPATH when DT_RUNPATH exists
				dirs = append(dirs, expandOrigin(rpath, p, o.Root)...)
			}
			dirs = append(dirs, env...)
			dirs = append(dirs, expandOrigin(runpath, p, o.Root)...)
			for _, l := range libs {
				c.needed[l] = append(c.needed[l], p)
				found := strings.Contains(l, "/") // a path is opened as it is, not searched
				for _, dir := range dirs {
					if found || hasLib(o.Root, dir, l) {
						found = true
						break
					}
				}
				if !found {
					if proj := artifact.ImplicitSonameProject(l); proj != "" {
						for _, dir := range implicit[proj] {
							if hasLib(o.Root, dir, l) {
								found = true
								break
							}
						}
					}
				}
				if !found {
					c.unresolved[l] = append(c.unresolved[l], p)
				}
			}
			return nil
		})
	}
}

// openELF opens the regular file at p and returns it as an ELF, or false when it
// is not one (a script, text, data: the first four bytes are not the ELF magic).
// A file that cannot be opened or read, an ELF the parser rejects (a truncated
// one), or one over censusMaxBytes is recorded as a refusal, never skipped.
func (c loaderCensus) openELF(p string) (*elf.File, censusFile, bool) {
	fh, err := censusOpen(p)
	if err != nil {
		c.problem(codeCensusUnreadable, p, "a readable file", err.Error())
		return nil, nil, false
	}
	var magic [4]byte
	if n, err := fh.ReadAt(magic[:], 0); n < len(magic) || string(magic[:]) != elf.ELFMAG {
		if n < len(magic) && err != nil && err != io.EOF {
			c.problem(codeCensusUnreadable, p, "a readable file", err.Error())
		}
		fh.Close()
		return nil, nil, false
	}
	st, err := fh.Stat()
	if err != nil {
		c.problem(codeCensusUnreadable, p, "a readable file", err.Error())
		fh.Close()
		return nil, nil, false
	}
	if st.Size() > censusMaxBytes {
		c.problem(codeCensusBound, p, fmt.Sprintf("an ELF of at most %d bytes", censusMaxBytes), fmt.Sprintf("an ELF of %d bytes", st.Size()))
		fh.Close()
		return nil, nil, false
	}
	f, err := elf.NewFile(fh)
	if err != nil {
		c.problem(codeCensusUnreadable, p, "a well-formed ELF", err.Error())
		fh.Close()
		return nil, nil, false
	}
	return f, fh, true
}

// censusFile is what the census needs of an open file; a test substitutes one
// that fails to read.
type censusFile interface {
	io.ReaderAt
	io.Closer
	Stat() (fs.FileInfo, error)
}

// refusals is one STAGE-SONAME-UNRESOLVED per (binary, soname) the loader
// cannot satisfy, then what the census could not read or would not read.
func (c loaderCensus) refusals() []stageRefusal {
	var out []stageRefusal
	if c.st != nil {
		out = append(out, c.st.problems...)
	}
	for n, askers := range c.unresolved {
		for _, a := range askers {
			out = append(out, stageRefusal{Code: codeSonameUnresolved, File: a, Expected: n})
		}
	}
	return out
}

// report is the census line, in the shape reportSonames gives.
func (c loaderCensus) report(who, trim string) string {
	if len(c.unresolved) == 0 {
		return fmt.Sprintf("%s: every NEEDED soname resolves on the loader path of the binary that needs it (%d distinct)", who, len(c.needed))
	}
	names := make([]string, 0, len(c.unresolved))
	for n := range c.unresolved {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d soname(s) are NEEDED and the loader cannot find them for the binary that needs them — it exits 127 when that binary runs:", who, len(names))
	for _, n := range names {
		askers := append([]string(nil), c.unresolved[n]...)
		sort.Strings(askers)
		more := ""
		if len(askers) > 3 {
			askers, more = askers[:3], fmt.Sprintf(" (+%d more)", len(c.unresolved[n])-3)
		}
		for i, a := range askers {
			askers[i] = strings.TrimPrefix(a, trim+string(filepath.Separator))
		}
		fmt.Fprintf(&b, "\n  %s <- %s%s", n, strings.Join(askers, " "), more)
	}
	return b.String()
}

// linkOffPath makes every library that is staged but off its binary's loader
// path reachable, by linking it into the directory of libc.so.6.
//
// The choice, against the two others:
//
//   - A link in a directory on the binary's own RUNPATH needs a RUNPATH. grep,
//     the binary that failed, has none, and patching a seed binary changes what
//     the seed IS.
//   - Adding the prefix to LD_LIBRARY_PATH is not ours to do: the test and the
//     build environments are composed by zpkx from the registry, after this
//     step, and the builder has no hand in them.
//   - The libc directory is on the path of every process of the seed, because the
//     seed has no other libc. A link there is found by every binary, in the
//     build environment and in the test environment alike, without touching a
//     binary or an environment. The links are relative, so the rootfs stays
//     relocatable, and they are only ever made for a soname the census found
//     unresolved, so the directory does not become a copy of the store.
//
// A name that already exists there is never replaced. It returns the number of
// links made.
//
// ⛔ A LIBRARY CARRIED INTO THE DIRECTORY IS LOADED FROM THERE, AND ITS OWN
// DEPENDENCIES ARE SEARCHED FROM THERE TOO. The census resolves a library's
// NEEDED where the library really sits, next to its siblings, so it called
// libicuuc.so.71 resolved while libicudata.so.71 stayed in the icu prefix: seed
// pass 1n, a conftest died on libicudata.so.71 (curl job log :42262). So the
// whole NEEDED closure of a carried library follows it (carryNeeded).
func linkOffPath(o stageOptions, zpkgDir string) int {
	base := loaderBase(zpkgDir)
	made := 0
	for round := 0; round < carryRounds; round++ {
		c := censusLoader(o, zpkgDir)
		providers := map[string][]string{}
		_ = filepath.WalkDir(zpkgDir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if _, want := c.unresolved[d.Name()]; want {
					providers[d.Name()] = append(providers[d.Name()], p)
				}
			}
			return nil
		})
		progressed := false
		names := make([]string, 0, len(providers))
		for n := range providers {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, name := range names {
			ps := providers[name]
			sort.Strings(ps)
			src := ps[len(ps)-1]
			for _, dir := range base {
				link := filepath.Join(dir, name)
				// Two absolute paths always have a relative form. A name already there
				// is never replaced: Symlink refuses it, and it is logged below.
				rel, _ := filepath.Rel(dir, src)
				if err := os.Symlink(rel, link); err != nil {
					o.Log(fmt.Sprintf("builder: loader path: link %s: %v", link, err))
					continue
				}
				made++
				progressed = true
				made += carryNeeded(o, zpkgDir, dir, src, map[string]bool{name: true})
				extra := ""
				if len(ps) > 1 {
					extra = fmt.Sprintf(" (%d staged copies; the last by path)", len(ps))
				}
				o.Log(fmt.Sprintf("builder: loader path: %s is staged but off the loader path of %d binar(ies); linked into %s%s",
					name, len(c.unresolved[name]), strings.TrimPrefix(dir, o.Root), extra))
			}
		}
		if !progressed {
			break
		}
	}
	return made
}

// carryNeeded links into dir every library the one at src NEEDS that dir does not
// already hold, then theirs in turn, and returns the number of links made. A
// dependency nothing in the rootfs provides is left to the census to report.
func carryNeeded(o stageOptions, zpkgDir, dir, src string, done map[string]bool) int {
	f, err := elf.Open(src)
	if err != nil {
		return 0
	}
	libs, _ := f.DynString(elf.DT_NEEDED)
	f.Close()
	made := 0
	for _, l := range libs {
		if done[l] || strings.Contains(l, "/") || hasLib(o.Root, dir, l) {
			continue
		}
		done[l] = true
		dep := providerOf(zpkgDir, l)
		if dep == "" {
			continue
		}
		rel, _ := filepath.Rel(dir, dep)
		if err := os.Symlink(rel, filepath.Join(dir, l)); err != nil {
			o.Log(fmt.Sprintf("builder: loader path: link %s: %v", filepath.Join(dir, l), err))
			continue
		}
		made++
		o.Log(fmt.Sprintf("builder: loader path: %s is NEEDED by a library linked into %s; linked with it", l, strings.TrimPrefix(dir, o.Root)))
		made += carryNeeded(o, zpkgDir, dir, dep, done)
	}
	return made
}

// providerOf is the path of a staged file called name, the last by path as
// linkOffPath chooses, or "" when there is none.
func providerOf(zpkgDir, name string) string {
	var found string
	_ = filepath.WalkDir(zpkgDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name && p > found {
			found = p
		}
		return nil
	})
	return found
}
