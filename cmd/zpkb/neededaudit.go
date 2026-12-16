package main

import (
	"bytes"
	"debug/elf"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/go-zpkg/artifact"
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
// an implicit root — the loader and the C library, libc++ and friends, which a
// consumer's CompleteClosure brings without a declaration — or (3) a project in
// the recipe's DECLARED runtime dependencies, or in THEIR runtime dependencies
// in turn (a consumer installs the whole closure, so a soname a declared
// project brings is there).
//
// "Provides" is a file a loader could open: a regular ELF shared object in a
// library directory, or a symlink that resolves to one INSIDE the same prefix.
// A name alone is not enough (a dangling symlink, a file under share/doc).
//
// Report by default, fatal with --require-declared-needed — the same two-step
// as `zpkb builder --require-sonames`: a fleet that has never been audited
// cannot be turned red in one commit.

// pseudoSoname is what no project provides and artifact's implicit table does
// not list: the kernel's vdso names and the musl loader/libc.
var pseudoSoname = regexp.MustCompile(`^(linux-vdso\.so\.1|linux-gate\.so\.1|ld-musl-.*\.so.*|libc\.musl-.*\.so.*)$`)

// isImplicitSoname is true for a soname nobody has to declare. The set of
// implicit roots is artifact's (ImplicitSonameProject), the same one a consumer
// completes its closure with, so audit and consumer cannot disagree.
func isImplicitSoname(s string) bool {
	return artifact.ImplicitSonameProject(s) != "" || pseudoSoname.MatchString(s)
}

// isCoveredImplicit is true when an implicit soname needs no further
// declaration. A toolchain-runtime soname (one artifact.ImplicitSonameProject
// maps to a project) is covered ONLY when its project is declared by the recipe
// (declared is already the runtime closure) or ANNOUNCED: runtimeDepsOf, the
// function the publish-side writer also calls, names it for this build's
// toolchain environment, so the artifact will carry it in its runtime-dependencies
// annotation (go-zpkg/zpkb#619). The kernel's and musl's pseudo names have no
// project and stay free.
func isCoveredImplicit(s string, declared map[string]bool, project string, toolchain []string) bool {
	if p := artifact.ImplicitSonameProject(s); p != "" {
		return declared[p] || slices.Contains(runtimeDepsOf([]string{s}, project, toolchain), p)
	}
	return pseudoSoname.MatchString(s)
}

// isSharedObject reports whether path (already resolved) is a regular file
// whose ELF header says ET_DYN.
func isSharedObject(path string) bool {
	// Stat before open: a FIFO or a device must never be opened (an open of a
	// FIFO blocks), and a missing path is not a shared object.
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// A regular file that cannot be opened (permissions) leaves f nil: every
	// method of a nil *os.File fails with ErrInvalid, so the read below leaves
	// the header zeroed and refuses it, and no separate guard is needed.
	f, _ := os.Open(path)
	defer f.Close()
	var h [18]byte
	io.ReadFull(f, h[:]) // a short read leaves zero bytes, which are not "\x7fELF"
	if string(h[:4]) != "\x7fELF" {
		return false
	}
	switch h[5] {
	case 1:
		return h[16] == byte(elf.ET_DYN) && h[17] == 0
	case 2:
		return h[17] == byte(elf.ET_DYN) && h[16] == 0
	}
	return false
}

// providedSonames is the set of sonames the shared objects under root provide
// (a `libfoo.so.1 -> libfoo.so.1.2.3` symlink counts when it stays inside
// root), read within neededMaxEntries.
func providedSonames(root string) (map[string]bool, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	n := 0
	err = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if n++; n > neededMaxEntries {
			return fmt.Errorf("more than %d entries under %s", neededMaxEntries, root)
		}
		if !strings.Contains(d.Name(), ".so") { // a directory is refused by isSharedObject
			return nil
		}
		// Where a consumer puts libraries on its search path (publish.go's inLibDir).
		if rel, _ := filepath.Rel(real, p); !inLibDir(filepath.ToSlash(rel)) {
			return nil
		}
		target := p
		if d.Type()&fs.ModeSymlink != 0 {
			// A dangling link gives r == "": isSharedObject("") is false.
			r, _ := filepath.EvalSymlinks(p)
			if rel, _ := filepath.Rel(real, r); rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return nil // resolves outside this prefix: another project's file
			}
			target = r
		}
		if isSharedObject(target) {
			set[d.Name()] = true
		}
		return nil
	})
	return set, err
}

// statOpenFile is a seam: a test forces the failure of a stat on an open file,
// which no real file system makes easy to provoke.
var statOpenFile = func(f *os.File) (fs.FileInfo, error) { return f.Stat() }

// readDynNeeded is a seam: a test makes the parse panic, which no
// well-formed-enough file does on demand.
var readDynNeeded = dynNeeded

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
	return neededOfELF(f, fi.Size())
}

// neededOfELF is elfNeeded over any reader: the audit hands it a file of the
// install tree, the publish-side writer a tar entry. ONE reader of DT_NEEDED, so
// what is audited and what is announced cannot be read two ways.
func neededOfELF(r io.ReaderAt, size int64) (needed []string, isELF bool, err error) {
	var magic [4]byte
	if n, _ := r.ReadAt(magic[:], 0); n < len(magic) || string(magic[:]) != "\x7fELF" {
		return nil, false, nil // too short to be one, or another format
	}
	if size > neededMaxELFBytes {
		return nil, true, fmt.Errorf("%d bytes, past the %d cap", size, neededMaxELFBytes)
	}
	// The ELF of a hostile artifact: a parser panic is an unreadable file.
	defer func() {
		if r := recover(); r != nil {
			needed, isELF, err = nil, true, fmt.Errorf("malformed ELF (parser panic: %v)", r)
		}
	}()
	ef, err := elf.NewFile(r)
	if err != nil {
		return nil, true, err
	}
	needed, err = readDynNeeded(ef, r, size)
	return needed, true, err
}

const (
	maxDynBytes   = 1 << 22 // the dynamic segment
	maxNeededEnts = 4096    // DT_NEEDED entries of one object
	maxSonameLen  = 4096
)

// dynNeeded reads DT_NEEDED the way the LOADER does: from PT_DYNAMIC, which an
// ELF without section headers still has. Section headers are the fallback for
// an object with none (a relocatable, the fixtures); an object that has
// neither — a shared object with no program and no section headers — is
// an error, never "no NEEDED".
func dynNeeded(ef *elf.File, f io.ReaderAt, size int64) ([]string, error) {
	var dyn *elf.Prog
	for _, p := range ef.Progs {
		if p.Type == elf.PT_DYNAMIC {
			dyn = p
			break
		}
	}
	if dyn == nil {
		for _, s := range ef.Sections {
			if s.Type == elf.SHT_DYNAMIC {
				return ef.DynString(elf.DT_NEEDED)
			}
		}
		if len(ef.Sections) == 0 && ef.Type == elf.ET_DYN {
			return nil, fmt.Errorf("a shared object with neither a PT_DYNAMIC segment nor section headers: its NEEDED cannot be read")
		}
		return nil, nil // static, or not a dynamic object
	}
	if dyn.Filesz > maxDynBytes || dyn.Filesz > uint64(size) {
		return nil, fmt.Errorf("PT_DYNAMIC of %d bytes", dyn.Filesz)
	}
	data := make([]byte, dyn.Filesz)
	if _, err := io.ReadFull(dyn.Open(), data); err != nil {
		return nil, fmt.Errorf("PT_DYNAMIC: %w", err)
	}
	ent := 8
	if ef.Class == elf.ELFCLASS64 {
		ent = 16
	}
	var offs []uint64
	var strtab, strsz uint64
	haveStr := false
	for i := 0; i+ent <= len(data); i += ent {
		var tag, val uint64
		if ent == 16 {
			tag, val = ef.ByteOrder.Uint64(data[i:]), ef.ByteOrder.Uint64(data[i+8:])
		} else {
			tag, val = uint64(ef.ByteOrder.Uint32(data[i:])), uint64(ef.ByteOrder.Uint32(data[i+4:]))
		}
		if tag == uint64(elf.DT_NULL) {
			break
		}
		switch elf.DynTag(tag) {
		case elf.DT_NEEDED:
			if len(offs) >= maxNeededEnts {
				return nil, fmt.Errorf("more than %d DT_NEEDED entries", maxNeededEnts)
			}
			offs = append(offs, val)
		case elf.DT_STRTAB:
			strtab, haveStr = val, true
		case elf.DT_STRSZ:
			strsz = val
		}
	}
	if len(offs) == 0 {
		return nil, nil
	}
	if !haveStr {
		return nil, fmt.Errorf("DT_NEEDED without DT_STRTAB")
	}
	var base uint64
	mapped := false
	for _, p := range ef.Progs {
		if p.Type == elf.PT_LOAD && strtab >= p.Vaddr && strtab-p.Vaddr < p.Filesz {
			base, mapped = p.Off+(strtab-p.Vaddr), true
			break
		}
	}
	if !mapped || base > uint64(size) {
		return nil, fmt.Errorf("DT_STRTAB %#x lies outside every PT_LOAD segment", strtab)
	}
	var out []string
	for _, o := range offs {
		if o > uint64(size) || (strsz != 0 && o >= strsz) {
			return nil, fmt.Errorf("DT_NEEDED offset %d outside the string table", o)
		}
		buf := make([]byte, maxSonameLen)
		n, _ := f.ReadAt(buf, int64(base+o))
		end := bytes.IndexByte(buf[:n], 0)
		if end < 0 {
			return nil, fmt.Errorf("unterminated DT_NEEDED string at %d", o)
		}
		out = append(out, string(buf[:end]))
	}
	return out, nil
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
// looked up in. runtimeOf names a project's own runtime dependencies (nil: the
// declared ones only); what a declared project brings in turn is declared too.
// Every finding is one line starting with its code.
func auditNeeded(install, store string, env []moustache.Dep, declared map[string]bool, runtimeOf func(string) []string) []string {
	return auditNeededFor(install, store, "", env, nil, declared, runtimeOf)
}

// neededAuditReaches reports whether the NEEDED audit judges the file at rel
// (slash-separated, relative to the install tree) with the given mode: the
// files a loader can reach. That is any file with an execute bit, wherever it
// is (bin/, libexec/, pkg/tool/...), and any file under a lib dir (inLibDir,
// the same rule providedSonames applies on the provides side, PR #379).
// Everything else, such as the ELF fixtures of src/debug/elf/testdata/ that a
// language's source tree ships, is data nobody loads.
//
// The hole this leaves: a 0644 plugin that a program dlopens from outside a
// lib dir is not audited. A recipe installing one must make it executable or
// put it under lib/.
func neededAuditReaches(rel string, mode fs.FileMode) bool {
	return mode.Perm()&0o111 != 0 || inLibDir(rel)
}

// neededEntryInfo is a seam so a test can make the mode of an entry unreadable.
var neededEntryInfo = func(d fs.DirEntry) (fs.FileInfo, error) { return d.Info() }

// linkTargetInside resolves the symlink link and returns the target as a path
// under install, or "" when it dangles, leaves the prefix or is not a regular
// file.
func linkTargetInside(install, link string) string {
	// Stat follows the link: it fails for a dangling one and says what the
	// target is, so the two EvalSymlinks below cannot fail on a path it read.
	if fi, err := os.Stat(link); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	real, _ := filepath.EvalSymlinks(install)
	r, _ := filepath.EvalSymlinks(link)
	rel, err := filepath.Rel(real, r)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.Join(install, rel)
}

// auditNeededFor is auditNeeded for the artifact of project: what the
// publish-side writer will announce is decided by runtimeDepsOf over the same
// toolchain (what the wrapper really linked in, build.Result.Toolchain), so a
// toolchain-runtime soname is covered by a declaration or by that announcement
// and by nothing else. env stays the declared dependency prefixes, which is
// where providers are looked up.
func auditNeededFor(install, store, project string, env []moustache.Dep, toolchain []string, declared map[string]bool, runtimeOf func(string) []string) []string {
	var out []string
	self, err := providedSonames(install)
	if err != nil {
		return []string{fmt.Sprintf("%s: %s: %v", codeNeededUnreadable, install, err)}
	}
	declared = runtimeClosure(declared, runtimeOf)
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
	linked := map[string]bool{}
	n := 0
	tooMany := false
	_ = filepath.WalkDir(install, func(p string, d fs.DirEntry, _ error) error {
		// providedSonames read this tree a moment ago, so an entry that now
		// fails is reported by elfNeeded below, where the path is known.
		if d != nil && d.Type()&fs.ModeSymlink != 0 {
			// A link under a lib dir is how a loader reaches its target, even a
			// non-executable one outside the lib dirs (lib/libfoo.so.1 ->
			// ../opt/x/real/libfoo.so.1): judge the target as well.
			if rel, _ := filepath.Rel(install, p); inLibDir(filepath.ToSlash(rel)) {
				if t := linkTargetInside(install, p); t != "" && !linked[t] {
					linked[t] = true
					elfs = append(elfs, t)
				}
			}
			return nil
		}
		if d == nil || !d.Type().IsRegular() {
			return nil
		}
		n++
		if n > neededMaxFiles {
			tooMany = true
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(install, p)
		// A mode that cannot be read keeps the file, so elfNeeded reports it.
		if info, err := neededEntryInfo(d); err != nil || neededAuditReaches(filepath.ToSlash(rel), info.Mode()) {
			elfs = append(elfs, p)
		}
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
			// A DT_NEEDED may be a path ("/lib64/ld-linux-x86-64.so.2", "./libx.so"):
			// the loader opens a name containing a slash as given and never
			// searches for it, but providers (self, have, the implicit table) are
			// keyed by basename, so the audit judges the basename. A path-form
			// NEEDED therefore counts as provided by a same-named library even
			// though a loader would not look for it there; that leniency is
			// deliberate, since the artifact would have to be run to tell.
			s = filepath.Base(s)
			key := rel + "\x00" + s
			if self[s] || have[s] || isCoveredImplicit(s, declared, project, toolchain) || seen[key] {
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

// runtimeClosure is declared plus everything reachable from it through
// runtimeOf (a cycle ends; a nil runtimeOf adds nothing).
func runtimeClosure(declared map[string]bool, runtimeOf func(string) []string) map[string]bool {
	all := map[string]bool{}
	var queue []string
	for p := range declared {
		all[p] = true
		queue = append(queue, p)
	}
	for len(queue) > 0 && runtimeOf != nil {
		p := queue[0]
		queue = queue[1:]
		for _, q := range runtimeOf(p) {
			if !all[q] {
				all[q] = true
				queue = append(queue, q)
			}
		}
	}
	return all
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
	// An empty Install (a stubbed build) has no tree: auditNeeded reads nothing
	// and finds nothing, so no separate guard is kept
	// (TestAuditNeededOfNoInstallIsClean).
	// A declared project's own runtime dependencies come with it at install.
	runtimeOf := func(p string) []string {
		if f.recipeOf == nil {
			return nil
		}
		r := f.recipeOf(p)
		if r == nil {
			return nil // unreadable recipe: its dependencies are not credited
		}
		var out []string
		for d := range declaredRuntime(r, f.tgt, "") {
			out = append(out, d)
		}
		return out
	}
	// What publish will announce is runtimeDepsOf over this build's Toolchain, the
	// very function the audit calls per soname: the two agree by construction.
	findings := auditNeededFor(res.Install, config.ZpkgDir(), proj, res.BuildEnv, res.Toolchain, declaredRuntime(rec, f.tgt, res.Version), runtimeOf)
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
