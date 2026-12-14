package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
)

// runBuilder implements `bk builder`: stage a FROM-scratch build environment as
// a DIRECTORY — a pkgx closure, the loader and /bin/sh posed at their canonical
// paths, stubs in /usr/bin, and the bk/pkgx binaries that drive a build.
//
// The image the sovereign pilot used was assembled by a Containerfile: a
// `FROM scratch` stage whose RUN step let pkgm install the toolchain from
// inside the image. That works, but it needs a container builder to exist and
// to be running the target's architecture, and it produces only an image —
// while the thing that actually consumes a builder rootfs, a micro-VM, boots a
// DIRECTORY (weft shares it over virtio-fs; an OCI image is unpacked back into
// a directory before boot). So the directory is the primitive, and this
// subcommand produces it directly, in Go, on any host: artifact.InstallFor and
// artifact.StubBinsStaged already know how to materialise another platform's
// userland.
//
// Nothing here needs root, docker, or a linux machine.
func runBuilder(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("builder", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bf := defineBuilderFlags(fs)
	out, platform, toolchain, bkBin, zpkxBin := bf.out, bf.platform, bf.toolchain, bf.bkBin, bf.zpkxBin
	dist, overlay, microvm, container := bf.dist, bf.overlay, bf.microvm, bf.container
	requireSonames, dryRun, seedFrom, seedLedger, pass1Flag := bf.requireSonames, bf.dryRun, bf.seedFrom, bf.seedLedger, bf.pass1Flag
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseStrayArgs(fs, stderr) {
		return 2
	}
	pass1, err := normalizePass1Ledger(*pass1Flag)
	if err != nil {
		fmt.Fprintln(stderr, "builder:", err)
		return 2
	}
	if pass1 != "" && *seedFrom != "" {
		fmt.Fprintln(stderr, "builder: --pass1-ledger-sha256 (this rootfs consumes a seed pass) and --seed-from (this rootfs IS a seed) are different passes; give one")
		return 2
	}
	if *seedLedger != "" && *seedFrom == "" {
		fmt.Fprintln(stderr, "builder: --seed-ledger records a seed, and no --seed-from was given")
		return 2
	}
	// ⛔ A SEED IS WHERE AN UNSATISFIED soname IS FATAL. Seed pass 1g printed
	// "libpcre2-8.so.0 <- gnu.org/grep/.../bin/grep" at log line 1107 and went
	// on: every test environment runs the seed's grep, so about twenty tests
	// exited 127 an hour later. The census was advisory because the flag was
	// opt-in and the packages workflows never passed it. Seeding now implies it;
	// an explicit --require-sonames=false still wins, so reporting stays one flag
	// away for whoever wants only the census.
	// Pass 2 (--pass1-ledger-sha256) is a seed pass too: seed pass 2z3 reported
	// six unresolved sonames and went on, so the census is fatal there as well
	// (STAGE-SONAME-UNRESOLVED).
	*requireSonames = requireSonamesFor(fs, isSeedPass(*seedFrom, pass1), *requireSonames)
	if *seedFrom == "" {
		return runBuilderWith(*out, *platform, *toolchain, *bkBin, *zpkxBin, *dist, *overlay, pass1, *microvm, *container, *dryRun, *requireSonames, stdout, stderr)
	}
	if *dist != "" {
		// --dist would replace the seed as the registry the toolchain is read
		// from: the run would look seeded and install from somewhere else.
		fmt.Fprintln(stderr, "builder: --dist and --seed-from both name the registry the toolchain is installed from; give one")
		return 2
	}
	artifact.SetSeedLedgerFile(*seedLedger)
	seedLedgerPath, carrySeed = *seedLedger, true
	defer func() {
		artifact.SetSeedLedgerFile("")
		seedLedgerPath, carrySeed = "", false
	}()
	code := 0
	if err := artifact.WithSeedSource(*seedFrom, func() error {
		code = runBuilderWith(*out, *platform, *toolchain, *bkBin, *zpkxBin, *dist, *overlay, pass1, *microvm, *container, *dryRun, *requireSonames, stdout, stderr)
		return nil
	}); err != nil {
		fmt.Fprintln(stderr, "builder: seed:", err)
		return 1
	}
	return code
}

// builderFlags are the values `zpkb builder` and `zpkb stagecheck` read: ONE
// definition, so a command line means the same to the judge and to the builder
// (repeated flags: the last wins, as Go's flag package has it).
type builderFlags struct {
	out, platform, toolchain, bkBin, zpkxBin, dist, overlay *string
	microvm, container, requireSonames, dryRun              *bool
	seedFrom, seedLedger, pass1Flag                         *string
}

func defineBuilderFlags(fs *flag.FlagSet) *builderFlags {
	return &builderFlags{
		out:            fs.String("out", "", "directory to stage the rootfs in (required)"),
		platform:       fs.String("platform", envOr("PLATFORM", "linux/aarch64"), "target os/arch"),
		toolchain:      fs.String("toolchain", "", "file listing the toolchain packages, one `project[constraint]` per line (default: the built-in list)"),
		bkBin:          fs.String("zpkb", "", "path to a target-arch zpkb binary to install at /usr/local/bin/zpkb"),
		zpkxBin:        fs.String("zpkx", "", "path to a target-arch zpkx binary to install at /usr/local/bin/zpkx"),
		dist:           fs.String("dist", "", "artifact registry to install from (default $ZPKG_DIST)"),
		overlay:        fs.String("overlay", "", "pantry overlay consulted before the upstream pantry (default $ZPKG_RECIPES_OVERLAY)"),
		microvm:        fs.Bool("microvm", false, "also write .weft-microvm/config.json so `weft microvm run` can boot the directory as-is"),
		container:      fs.Bool("container", false, "also write /etc/ld.so.conf listing every staged library directory, so the tree runs as a CONTAINER root and not only under bk's build wrapper"),
		requireSonames: fs.Bool("require-sonames", false, "refuse (exit 1) when a staged ELF NEEDS a soname no staged artifact provides, instead of only reporting it: the seed's runtime closure must be complete BEFORE a build runs its tools. ON by default with --seed-from (pass --require-sonames=false to only report)"),
		dryRun:         fs.Bool("dry-run", false, "resolve the toolchain closure for --platform, print it, and stage nothing"),
		seedFrom:       fs.String("seed-from", "", "install the toolchain from this registry as a SEED: its signatures are verified, each artifact is recorded in --seed-ledger, and it is a build environment only — never a dependency source, never published. The rootfs of a bootstrap pass"),
		seedLedger:     fs.String("seed-ledger", "", "append each seed artifact installed to this ledger file (needs --seed-from)"),
		pass1Flag:      fs.String("pass1-ledger-sha256", "", "this rootfs is made of the outputs of a seed pass whose ledger has this digest (sha256:<hex>): ALSO stage the exact seed glibc that pass's provenance names, at its real hashed path, so the loader its binaries carry as PT_INTERP exists. Build environment only: marked as a seed prefix, never a dependency, never published, and the closure's glibc stays the one a build links against"),
	}
}

// refuseStrayArgs reports whether a stray word followed the flags, and says so.
// ⛔ Go's flag parser STOPS at the first word that is not a flag, and a flag
// after it is never read: `--dry-run false` is the boolean `--dry-run` and a
// stray word, and `stray --pass1-ledger-sha256 X` drops pass 2 silently. The
// builder takes no positional argument, so a stray word is refused rather than
// ignored (STAGE-ARGUMENT-UNEXPECTED).
func refuseStrayArgs(fs *flag.FlagSet, stderr io.Writer) bool {
	if fs.NArg() == 0 {
		return false
	}
	reportStageError(stderr, refuse("unexpected argument: flags take no separate value for a boolean (write --flag=false) and the builder takes no positional argument",
		stageRefusal{Code: codeArgUnexpected, File: fs.Arg(0), Expected: "no positional argument; boolean flags as --flag or --flag=false",
			Detail: fmt.Sprintf("%d argument(s) after the flags were ignored by the flag parser, first %q", fs.NArg(), fs.Arg(0))}))
	return true
}

// isSeedPass says the rootfs belongs to a seed pass: it IS the seed (--seed-from,
// pass 1) or it consumes a seed pass's outputs (--pass1-ledger-sha256, pass 2).
func isSeedPass(seedFrom, pass1Ledger string) bool {
	return seedFrom != "" || pass1Ledger != ""
}

// requireSonamesFor is the value --require-sonames takes once the command line
// is parsed: what was given when the flag was given, else on exactly when the
// rootfs belongs to a seed pass (seed-from, or pass1-ledger).
func requireSonamesFor(fs *flag.FlagSet, seeded, given bool) bool {
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "require-sonames" })
	return given || (seeded && !explicit)
}

// runBuilderWith is runBuilder after its flags are read, so a seed pass can run
// it inside artifact.WithSeedSource.
func runBuilderWith(out, platform, toolchain, bkBin, zpkxBin, dist, overlay, pass1Ledger string, microvm, container, dryRun, requireSonames bool, stdout, stderr io.Writer) int {
	if out == "" && !dryRun {
		fmt.Fprintln(stderr, "usage: zpkb builder --out <dir> [--platform linux/aarch64] [--toolchain file]")
		return 2
	}
	osn, arch, _ := strings.Cut(platform, "/")
	if osn != "linux" {
		fmt.Fprintf(stderr, "builder: %s images are not a thing — a scratch rootfs is a linux notion\n", osn)
		return 2
	}
	if dist != "" {
		// --dist, like $ZPKG_DIST, is an ordered list of sources.
		if srcs := artifact.SplitDistList(dist); len(srcs) > 0 {
			artifact.DistBase, artifact.DistExtra = srcs[0], srcs[1:]
		}
	}
	if err := artifact.ValidateDist(); err != nil {
		fmt.Fprintln(stderr, "builder:", err)
		return 2
	}
	if overlay != "" {
		artifact.PantryOverlay = strings.TrimRight(overlay, "/")
	}

	roots, err := toolchainRoots(toolchain)
	if err != nil {
		fmt.Fprintln(stderr, "builder:", err)
		return 1
	}

	if dryRun {
		return dryRunClosure(roots, osn, arch, stdout, stderr)
	}

	if err := stageBuilder(stageOptions{
		Root:      out,
		OS:        osn,
		Arch:      arch,
		Roots:     roots,
		BkBin:     bkBin,
		ZpkxBin:   zpkxBin,
		MicroVM:   microvm,
		Container: container,

		RequireSonames: requireSonames,
		Pass1Ledger:    pass1Ledger,
		Carry:          carrySeed,
		Overlay:        artifact.PantryOverlay,
		Dist:           strings.Join(append([]string{artifact.DistBase}, artifact.DistExtra...), " "),
		Log:            func(s string) { fmt.Fprintln(stdout, s) },
	}); err != nil {
		reportStageError(stderr, err)
		return 1
	}
	return 0
}

// dryRunClosure answers one question, and it is the question asked before every
// sovereign job: does this ARCHITECTURE have the artifacts the toolchain names?
//
// Resolution is the phase that fails when it does not. On 2026-08 the s390x
// lane died ninety seconds in with
//
//	builder: resolve closure: GET https://dist.pkgx.dev/gnu.org/glibc/linux/s390x/versions.txt: Not Found
//
// — a complete and correct answer, paid for with a runner, a checkout and a
// Go toolchain build. The same answer costs one HTTP round trip per project
// here, because PickVersionForAll reads a version list that is already
// per-platform: a version picked for linux/s390x is a version the registry
// lists for linux/s390x.
//
// What it does NOT prove is that each artifact can be unpacked and run — only
// staging and then building do that. It is a NECESSARY condition reported
// cheaply, not a sufficient one, and saying so is the difference between a
// pre-flight check and a false green.
func dryRunClosure(roots map[string]string, osn, arch string, stdout, stderr io.Writer) int {
	fmt.Fprintf(stdout, "builder: resolving the toolchain closure for %s/%s (staging nothing)\n", osn, arch)
	closure, err := resolveClosureFor(roots, osn, arch)
	if err == nil {
		for _, r := range closure {
			fmt.Fprintf(stdout, "%s %s\n", r.Project, r.Version.Raw)
		}
		fmt.Fprintf(stdout, "builder: %d packages resolve for %s/%s; none was downloaded\n", len(closure), osn, arch)
		return 0
	}
	fmt.Fprintln(stderr, "builder: resolve closure:", err)
	reportRootGaps(roots, osn, arch, stdout)
	return 1
}

// reportRootGaps names EVERY root that cannot resolve, not the first.
//
// The joint resolution above is the authoritative answer and it stops at the
// first refusal, which is right for a build and useless for planning: on an
// architecture being brought up, each run then names one missing package and
// the next gap is only visible once that one is built. Learning a 25-entry
// toolchain's gaps that way costs 25 builds, serially, with a human between
// each.
//
// So on failure each root is resolved ON ITS OWN. A root's walk still covers
// its transitive dependencies, so a shared dependency that is missing shows up
// against every root that needs it — which reads as more gaps than there are
// packages to build, and is the truth: that is how many roots are blocked.
//
// This is diagnosis, not the verdict. A run where every root resolves alone
// can still fail jointly, because two roots may demand versions that do not
// intersect — that is what the error above says and this does not replace it.
func reportRootGaps(roots map[string]string, osn, arch string, stdout io.Writer) {
	names := make([]string, 0, len(roots))
	for p := range roots {
		names = append(names, p)
	}
	sort.Strings(names)
	var missing []string
	for _, p := range names {
		if _, err := resolveClosureFor(map[string]string{p: roots[p]}, osn, arch); err != nil {
			missing = append(missing, p)
			fmt.Fprintf(stdout, "  BLOCKED %s: %v\n", p, err)
		}
	}
	if len(missing) == 0 {
		fmt.Fprintf(stdout, "builder: every root resolves on its own — the refusal above is a CONFLICT between them, not a missing artifact\n")
		return
	}
	fmt.Fprintf(stdout, "builder: %d of %d roots cannot resolve for %s/%s: %s\n",
		len(missing), len(names), osn, arch, strings.Join(missing, " "))
}

// glibcLayout lists what the staged glibc actually contains, for the error
// that says the loader is not there.
//
// "Not found" is a fact about the LOOKUP as much as about the tree, and the
// two readings send a person to different places. FindLoaderFor (artifact
// v0.104.0) looks in each `<dir>/gnu.org/glibc/v*` for `lib/glibc-*/<name>`
// (the old seed glibc), then `lib/<name>` (our recipe's glibc) and
// `lib64/<name>`; an artifact that puts its loader anywhere else satisfies none
// of it and looks exactly like an artifact that has no loader at all.
//
// Measured need: the s390x lane refused with this message AFTER the loader
// NAME had been fixed (go-zpkg/artifact#105), so the name was right and the
// path was the question — and the log said nothing about the path. One round
// trip to a runner to learn a directory listing is one too many.
//
// Names only, and capped: this goes in an error, not a report.
func glibcLayout(zpkgDir string) string {
	roots, _ := filepath.Glob(filepath.Join(zpkgDir, artifact.GlibcProject, "v*"))
	if len(roots) == 0 {
		return "\n  (no gnu.org/glibc directory under " + zpkgDir + ")"
	}
	var b strings.Builder
	for _, r := range roots {
		for _, sub := range []string{"lib", "lib64"} {
			dir := filepath.Join(r, sub)
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
				if len(names) == 12 {
					names = append(names, "…")
					break
				}
			}
			fmt.Fprintf(&b, "\n  %s: %s", dir, strings.Join(names, " "))
			// And one level into a versioned subdir, which is where the
			// loader belongs and where the glob looks.
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), "glibc-") {
					continue
				}
				inner, err := os.ReadDir(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				var ld, some []string
				for _, f := range inner {
					if strings.HasPrefix(f.Name(), "ld") {
						ld = append(ld, f.Name())
					}
					if len(some) < 8 {
						some = append(some, f.Name())
					}
				}
				// The COUNT alone was not enough, measured the hard way: the
				// s390x tree reported "2 entr(y/ies), ld*:" and a real glibc
				// has two hundred. That says the artifact is nearly empty, and
				// says nothing about WHICH two — which is the next question
				// every time. Name a few.
				fmt.Fprintf(&b, "\n  %s: %d entr(y/ies) [%s%s], ld*: %s",
					filepath.Join(dir, e.Name()), len(inner), strings.Join(some, " "),
					map[bool]string{true: " …"}[len(inner) > len(some)],
					strings.Join(ld, " "))
			}
		}
	}
	return b.String()
}

// alreadyStaged counts the closure members whose prefix is already on disk,
// which is exactly what artifact.InstallFor will skip.
func alreadyStaged(zpkgDir string, closure []artifact.Resolved) int {
	n := 0
	for _, r := range closure {
		if st, err := os.Stat(filepath.Join(zpkgDir, r.Project, "v"+r.Version.Raw)); err == nil && st.IsDir() {
			n++
		}
	}
	return n
}

// guestZpkgDir is where the staged artifacts live once the rootfs is the root:
// the stubs, the loader symlinks and ZPKG_DIR must all agree on it.
//
// ⛔ IT WAS "/pkgx" UNTIL 2026-11-12, AND THAT WAS THE LAST PLACE UPSTREAM'S
// NAME DECIDED SOMETHING. Our prefix is zpkg: the user store is already
// ~/.zpkg (artifact.Dir), the environment variable is ZPKG_DIR, and only the
// guest root inside the build container still said otherwise. A build
// container that mounts somebody else's directory name has not been renamed,
// it has been relabelled — the same sentence artifact/zpkg.go:373 uses about
// what a command PRINTS.
//
// ⛔ This is a PRODUCT change, not a doc sweep: the stubs bake this path and
// an artifact built before it moves carries the old one. The decision to take
// it anyway is the user's, 2026-11-12 — published artifacts are to be rebuilt
// if needed. The relocation stage (fixup/) is what makes that survivable:
// an artifact's rpaths are rewritten at install time, so the guest root is a
// build-time location rather than a promise to the artifact.
const guestZpkgDir = "/zpkg"

// defaultToolchain is the build environment of the sovereign builder when the
// caller names no file. Each entry earns its place — a toolchain nobody can
// explain is one nobody dares trim.
//
// It is a DEFAULT, not a mirror. The comment here used to claim it mirrored
// go-zpkg/packages\' builder/toolchain.txt, and the two had drifted apart in
// both directions: that file carries texinfo, freedesktop.org/pkg-config and
// gcc/libstdcxx, which are not here; this list carries flex, perl.org and
// gnu.org/pkg-config, which are not there. Both factory lanes pass
// `--toolchain builder/toolchain.txt`, so the drift cost nothing there and
// would have cost an evening to anyone running `bk builder` without the flag
// and reading the comment.
var defaultToolchain = []string{
	"llvm.org",                 // clang, lld, compiler-rt — the compiler itself
	"gnu.org/glibc",            // libc, crt objects and the dynamic loader
	"kernel.org/linux-headers", // glibc's headers include <linux/limits.h>
	"gnu.org/binutils",         // ar/ranlib: the llvm artifact ships llvm-ar, not `ar`
	"gnu.org/make",             // the build driver most recipes use
	"gnu.org/bash",             // `make` runs every recipe line through /bin/sh
	"gnu.org/coreutils",        // mkdir, install, ln… the vocabulary of a Makefile
	"gnu.org/sed",
	"gnu.org/grep",
	"gnu.org/gawk",      // config-header generation
	"gnu.org/m4",        // autoconf's macro processor
	"gnu.org/findutils", // find + xargs, used by recipes at install time
	"gnu.org/diffutils", // `cmp`, called by recipes' own test steps
	"gnu.org/patch",     // recipes that patch their own sources
	"gnu.org/autoconf",
	"gnu.org/automake",
	"gnu.org/libtool",
	"gnu.org/bison",
	"github.com/westes/flex",
	"gnu.org/pkg-config",
	"perl.org",         // openssl and friends drive their build with it
	"gnu.org/help2man", // generated man pages during `make install`
	"curl.se/ca-certs", // a scratch image has no trust store
	// tar and gzip are not conveniences on a FROM-scratch tree, which has only
	// what this list names. Two independent things need them: recipes that
	// fetch in their own script (`curl -L … | tar -xz` — gcloud, groonga and
	// mesa3d all died on `"tar": executable file not found in $PATH`), and
	// automake's own configure probe, which stops at
	//   checking how to create a ustar tar archive... none
	// and exits 77 before a compiler runs. GNU tar delegates `-z` to an
	// EXTERNAL gzip, so tar without gzip trades one missing executable for
	// another.
	"gnu.org/tar",
	"gnu.org/gzip",
}

// toolchainRoots reads the package list, or returns the built-in one. Lines are
// `project[constraint]`, `#` starts a comment, blanks are ignored — the same
// shape pkgm's -f file uses, so one list feeds both.
func toolchainRoots(path string) (map[string]string, error) {
	lines := defaultToolchain
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		lines = strings.Split(string(b), "\n")
	}
	roots := map[string]string{}
	for _, ln := range lines {
		if i := strings.IndexByte(ln, '#'); i >= 0 {
			ln = ln[:i]
		}
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		proj, constraint := splitToolchainSpec(ln)
		roots[proj] = constraint
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("toolchain list is empty")
	}
	return roots, nil
}

// splitToolchainSpec splits `project[@^~<>=constraint]` into its two halves,
// defaulting to "*". The delimiters match pkgx's own spec syntax.
func splitToolchainSpec(s string) (project, constraint string) {
	if i := strings.IndexAny(s, "@^~<>="); i > 0 {
		c := strings.TrimPrefix(s[i:], "@")
		if c == "" {
			c = "*"
		}
		return s[:i], c
	}
	return s, "*"
}

// stageOptions is the whole input of a staging run.
type stageOptions struct {
	Root      string
	OS, Arch  string
	Roots     map[string]string
	BkBin     string
	ZpkxBin   string
	MicroVM   bool
	Container bool
	// RequireSonames makes an unresolved DT_NEEDED a refusal, not a report.
	RequireSonames bool
	// Carry closes the soname gap from the registry and aliases the legacy
	// /pkgx paths: a seed carries the closure of what it ships.
	Carry   bool
	Overlay string
	Dist    string
	Log     func(string)
	// Pass1Ledger is the digest (hex) of the seed ledger of the pass whose
	// outputs this rootfs is made of. When set, the seed's glibc that ledger
	// names is staged beside the closure's (seedglibc.go).
	Pass1Ledger string
}

// stageBuilder materialises the rootfs. Order matters: the closure has to be
// on disk before the loader can be found in it, and the loader has to be posed
// before a stub is worth writing.
func stageBuilder(o stageOptions) error {
	// ⛔ STAGED WHERE THE GUEST WILL LOOK. This said "pkgx" after guestZpkgDir
	// became "/zpkg", so the closure sat in <root>/pkgx while the loader and
	// /bin/sh symlinks and ZPKG_DIR pointed at /zpkg: both dangled, and
	// `make` died with "/bin/sh: No such file or directory" (packages run
	// 44941569330, lz4.org).
	zpkgDir := filepath.Join(o.Root, guestZpkgDir)
	o.Log(fmt.Sprintf("builder: resolving the toolchain closure for %s/%s", o.OS, o.Arch))
	closure, err := resolveClosureFor(o.Roots, o.OS, o.Arch)
	if err != nil {
		return refuse("resolve closure: "+err.Error(), stageRefusal{Code: codeClosureUnresolved,
			File: fmt.Sprintf("toolchain roots for %s/%s", o.OS, o.Arch), Expected: "a published artifact per root and per dependency", Detail: err.Error()})
	}
	o.Log(fmt.Sprintf("builder: %d packages", len(closure)))
	if n := alreadyStaged(zpkgDir, closure); n > 0 {
		// artifact.InstallFor takes the EXISTENCE of <project>/v<ver> as "already
		// present" and returns without fetching:
		//
		//	if st, err := os.Stat(prefix); err == nil && st.IsDir() {
		//		return false, nil // already present
		//	}
		//
		// So a tree left half-written by a run that died mid-install is
		// indistinguishable from a complete one — and on a SELF-HOSTED runner,
		// which reuses $RUNNER_TEMP between jobs, that tree is inherited in
		// silence. Three successive s390x pilots reported "42 packages" and
		// installed nothing, staging a gnu.org/glibc whose lib/glibc-2.44 held
		// two files where a real one has two hundred.
		//
		// Said, not refused: re-staging into a complete tree is the ordinary
		// case and is why the skip exists. What was missing is that the log
		// claimed a number it had not fetched.
		o.Log(fmt.Sprintf("builder: %d of them are ALREADY in %s and will not be re-installed — "+
			"a tree left by an earlier run is reused as-is, however it ended", n, zpkgDir))
	}

	for _, r := range closure {
		fresh, err := installFor(r, zpkgDir, o.OS, o.Arch)
		if err != nil {
			return refuse(fmt.Sprintf("install %s %s: %v", r.Project, r.Version.Raw, err), stageRefusal{Code: codeInstallFailed,
				File: filepath.Join(zpkgDir, r.Project, "v"+r.Version.Raw), Expected: "a complete unpacked artifact",
				Detail: fmt.Sprintf("%s %s: %v", r.Project, r.Version.Raw, err)})
		}
		if fresh {
			o.Log(fmt.Sprintf("  + %s %s", r.Project, r.Version.Raw))
		}
	}

	// ⛔ COMPLETED THE WAY A CONSUMER'S INSTALL IS. The recipes' closure omits what
	// a binary links without declaring: seed pass 1z left clang, ncurses++ and
	// libasprintf NEEDing libc++.so.1 with libcxx.llvm.org in no closure, and the
	// next pass stopped at --require-sonames before compiling. artifact's
	// completion (implicit roots, soname providers) is the one consumers run; it
	// is called, not copied, so the two cannot drift. The roots are re-resolved
	// and the installs above are already present, so only the additions fetch.
	completed, err := completeClosureFor(o.Roots, zpkgDir, o.OS, o.Arch)
	if err != nil {
		return refuse("complete closure: "+err.Error(), stageRefusal{Code: codeClosureUnresolved,
			File: fmt.Sprintf("toolchain roots for %s/%s", o.OS, o.Arch), Expected: "every NEEDED soname of the closure provided by a closure member", Detail: err.Error()})
	}
	inRecipes := map[string]bool{}
	for _, r := range closure {
		inRecipes[r.Project+"@"+r.Version.Raw] = true
	}
	for _, r := range completed {
		if !inRecipes[r.Project+"@"+r.Version.Raw] {
			o.Log(fmt.Sprintf("  + %s %s (completes the closure)", r.Project, r.Version.Raw))
		}
	}
	closure = completed

	// The loader and /bin/sh have to answer at their canonical absolute paths:
	// every artifact ELF names PT_INTERP=/lib/ld-linux-*, and make runs each
	// recipe line through /bin/sh. Both symlinks must point at GUEST paths.
	loader := findLoaderFor(zpkgDir, o.Arch)
	if loader == "" {
		// TWO failures wear this one symptom, and they are nothing alike.
		//
		// On linux/s390x this said "is gnu.org/glibc in the toolchain?" with
		// gnu.org/glibc plainly in it and all 42 packages installed: the
		// loader table simply had no entry for the architecture, because
		// s390x's loader is ld64.so.1 and not ld-linux-s390x.so.1. The
		// message sent its reader to look at the toolchain file, which was
		// correct, and cost a detour.
		//
		// So name the architecture FIRST when it is the architecture, and
		// keep the toolchain question for the case it actually describes.
		if artifact.LoaderNameFor(o.Arch) == "" {
			return refuse(fmt.Sprintf("no loader name is known for %s — artifact.LoaderNameFor has no entry, "+
				"and the name cannot be derived from the other architectures' "+
				"(s390x's is ld64.so.1, not ld-linux-s390x.so.1): read it off a published "+
				"artifact for %s and add it there", o.Arch, o.Arch),
				stageRefusal{Code: codeLoaderNameUnknown, File: "artifact.LoaderNameFor(" + o.Arch + ")", Expected: "a loader file name",
					Detail: "artifact.LoaderNameFor has no entry for " + o.Arch + "; read the name off a published artifact and add it there"})
		}
		return refuse(fmt.Sprintf("no %s loader (%s) in the staged glibc — is gnu.org/glibc in the toolchain?%s",
			o.Arch, artifact.LoaderNameFor(o.Arch), glibcLayout(zpkgDir)),
			stageRefusal{Code: codeLoaderAbsent, File: filepath.Join(zpkgDir, artifact.GlibcProject), Expected: artifact.LoaderNameFor(o.Arch),
				Detail: fmt.Sprintf("no %s loader (%s) in the staged glibc%s", o.Arch, artifact.LoaderNameFor(o.Arch), glibcLayout(zpkgDir))})
	}
	shell := artifact.FindClosureBin(closure, zpkgDir, "gnu.org/bash", "bash")
	if err := artifact.SetupScratchRootfsAt(o.Root,
		artifact.LoaderNameFor(o.Arch),
		guestPath(loader, zpkgDir),
		guestPath(shell, zpkgDir),
	); err != nil {
		return fmt.Errorf("pose loader + /bin/sh: %w", err)
	}

	if o.Carry {
		carrySonames(o, zpkgDir)
		na, err := aliasLegacyPaths(o.Root, zpkgDir)
		if err != nil {
			return fmt.Errorf("alias legacy /pkgx paths: %w", err)
		}
		o.Log(fmt.Sprintf("builder: %d legacy /pkgx path alias(es)", na))
		// After the aliases, which are part of what a RUNPATH can name, and before
		// the census, which asks the loader's question.
		o.Log(fmt.Sprintf("builder: %d staged librar(ies) linked onto the loader path", linkOffPath(o, zpkgDir)))
	}

	// /usr, not /usr/local: bk builds under a sanitised PATH that lists
	// /usr/bin and /bin but not /usr/local/bin, so a stub outside it is a stub
	// the build cannot call.
	n, err := stubBinsStaged(closure, artifact.Stage{
		Dir:      zpkgDir,
		GuestDir: guestZpkgDir,
		Prefix:   filepath.Join(o.Root, "usr"),
		OS:       o.OS,
		Arch:     o.Arch,
	})
	if err != nil {
		return fmt.Errorf("stub binaries: %w", err)
	}
	o.Log(fmt.Sprintf("builder: %d stubs in /usr/bin", n))
	// Not opt-in: a stub whose target is absent, or whose loader is, is a tool
	// that exits 127 in the middle of a build (seed pass 1g, gzip, log line
	// 20866), and no caller wants to stage one.
	//
	// With a pass-1 ledger the audit runs AFTER the seed's glibc is staged (below):
	// the first pass's binaries name its loader, so before then every one of them
	// would be reported, correctly, as unable to start.
	auditStubs := func() error {
		stubReport, badStubs := auditStubTargets(o.Root)
		o.Log(stubReport)
		if badStubs > 0 {
			return refuse(fmt.Sprintf("stub targets: %d stub(s) in /usr/bin exec a file that cannot start (listed above); the closure installed a stub without the file, or without its loader", badStubs),
				stubRefusals(o.Root)...)
		}
		return nil
	}
	if o.Pass1Ledger == "" {
		if err := auditStubs(); err != nil {
			return err
		}
	}

	// A build writes: give it the directories every toolchain assumes exist.
	// 1777 on the temp dirs, as everywhere else — a build that drops privileges
	// still has to be able to write there.
	for _, d := range []string{"tmp", "var/tmp", "root", "usr/local/bin"} {
		if err := os.MkdirAll(filepath.Join(o.Root, d), 0o755); err != nil {
			return err
		}
	}
	for _, d := range []string{"tmp", "var/tmp"} {
		// 0o1777 is NOT the sticky bit in Go: os.FileMode keeps it in a HIGH bit
		// (os.ModeSticky), so the octal literal a chmod(1) user reaches for
		// silently sets 0777 and drops the sticky.
		if err := osChmod(filepath.Join(o.Root, d), 0o777|os.ModeSticky); err != nil {
			return err
		}
	}

	// ⛔ THE ROOTFS CARRIES THE NAMES THE PRODUCT HAS. These were staged as
	// `bk` and `pkgx` long after the binaries were renamed, so every build ran
	// inside an image whose tools introduced themselves by their retired
	// names — and a developer with upstream's `pkgx` on PATH could not tell
	// the two apart by looking at the tree.
	for _, b := range []struct{ src, name string }{{o.BkBin, "zpkb"}, {o.ZpkxBin, "zpkx"}} {
		if b.src == "" {
			continue
		}
		dst := filepath.Join(o.Root, "usr", "local", "bin", b.name)
		if err := copyExecutable(b.src, dst); err != nil {
			return fmt.Errorf("install %s: %w", b.name, err)
		}
		o.Log(fmt.Sprintf("builder: %s → /usr/local/bin/%s", b.src, b.name))
	}

	if o.MicroVM {
		if err := writeMicroVMConfig(o, closure, zpkgDir); err != nil {
			return fmt.Errorf("write .weft-microvm/config.json: %w", err)
		}
		o.Log("builder: .weft-microvm/config.json written — `weft microvm run` can boot this directory")
	}
	// Before the container file and after everything is on disk: the census
	// is about the tree as it will be ENTERED.
	// ⛔ THE LOADER'S QUESTION, NOT THE TREE'S. "Does the file exist somewhere in
	// the rootfs" passed pass 1h's seed grep, which then died on
	// libpcre2-8.so.0 in every test (loaderpath.go).
	census := censusLoader(o, zpkgDir)
	o.Log(census.report("builder", zpkgDir))
	if missing := len(census.unresolved); o.RequireSonames && missing > 0 {
		return refuse(fmt.Sprintf("--require-sonames: %d soname(s) are NEEDED and not on the loader path of the binary that needs them (listed above); a tool that wants one exits 127 when a build first runs it — close the closure, or stage the missing library", missing),
			census.refusals()...)
	}
	// What the census could not read, or would not read (a bound), is not a pass:
	// a truncated ELF or an unreadable directory may hide the very soname it looks for.
	if o.RequireSonames && len(census.st.problems) > 0 {
		return refuse(fmt.Sprintf("--require-sonames: the soname census could not cover the whole rootfs (%d problem(s)); a rootfs it did not read is not a rootfs it checked", len(census.st.problems)),
			census.refusals()...)
	}
	if o.Container {
		n, err := writeLdSoConf(o, zpkgDir)
		if err != nil {
			return fmt.Errorf("write /etc/ld.so.conf: %w", err)
		}
		o.Log(fmt.Sprintf("builder: /etc/ld.so.conf written — %d library director(ies)", n))
	}
	if o.Pass1Ledger != "" {
		// LAST, so the census, the library linking and ld.so.conf above never see
		// a second glibc (seedglibc.go).
		seedPrefix, err := stageSeedGlibc(o, zpkgDir, closure)
		if err != nil {
			return refuse("seed glibc: "+err.Error(), stageRefusal{Code: codeSeedGlibcUnstaged,
				File: filepath.Join(zpkgDir, artifact.GlibcProject), Expected: "the seed glibc named by pass-1 ledger sha256:" + o.Pass1Ledger, Detail: "seed glibc: " + err.Error()})
		}
		o.Log(fmt.Sprintf("builder: seed glibc staged at %s — a build environment only, never a dependency, never published", guestPath(seedPrefix, zpkgDir)))
		if err := auditStubs(); err != nil {
			return err
		}
	}
	return nil
}

// writeLdSoConf lists every staged directory that holds a shared object, so a
// process started INSIDE the tree can find libc.
//
// The tree is not self-sufficient by its filesystem alone, and it took running
// it as a container to see why:
//
//   - Most artifacts are MIRRORED: linked against a distro glibc, they carry
//     RUNPATH=$ORIGIN/../lib and find libc through the loader's search path.
//   - That path is compiled into the loader, and the mirrored glibc's is
//     /opt/gnu.org/glibc/<ver>+brewing/lib — upstream's build staging dir. Its
//     ldconfig has the same baked in, so `ldconfig -r <root>` cannot even build
//     a cache inside the tree.
//
// What remains is LD_LIBRARY_PATH, which zpkb's build wrapper exports and PID 1
// does not have. This file is the data an init needs to export it. Measured:
// without it, /bin/sh in an Incus container built from this tree dies with
// "libc.so.6: cannot open shared object file"; with it, clang compiles, links
// and runs.
//
// The directories are FOUND, not globbed: libc.so.6 lives in
// lib/glibc-2.44/, a versioned subdirectory a `*/v*/lib` pattern misses.
func writeLdSoConf(o stageOptions, zpkgDir string) (int, error) {
	seen := map[string]bool{}
	err := filepath.WalkDir(zpkgDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// A directory we cannot read means the list is INCOMPLETE, and an
			// incomplete ld.so.conf breaks the container silently: one library
			// missing and every binary that needs it dies with "cannot open
			// shared object file", pointing at nothing.
			return err
		}
		if d.IsDir() || !strings.Contains(d.Name(), ".so") {
			return nil
		}
		seen[guestPath(filepath.Dir(p), zpkgDir)] = true
		return nil
	})
	if err != nil {
		return 0, err
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	etc := filepath.Join(o.Root, "etc")
	if err := os.MkdirAll(etc, 0o755); err != nil {
		return 0, err
	}
	body := strings.Join(dirs, "\n")
	if body != "" {
		body += "\n"
	}
	return len(dirs), os.WriteFile(filepath.Join(etc, "ld.so.conf"), []byte(body), 0o644)
}

// guestPath rewrites a staged path to the one it will have once the rootfs is
// the root. Returns "" unchanged, so a missing optional (no bash in the
// closure) stays missing rather than becoming "/pkgx".
func guestPath(p, zpkgDir string) string {
	if p == "" {
		return ""
	}
	rel, err := filepath.Rel(zpkgDir, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return p
	}
	return filepath.Join(guestZpkgDir, rel)
}

// copyExecutable copies src to dst with the executable bit set.
func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := ioCopy(f, in); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := closeWritten(f); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// microVMConfig is the process spec weft-microvm-init reads from
// <rootfs>/.weft-microvm/config.json — the same shape `weft microvm pull`
// derives from an OCI image config. Writing it here is what lets a staged
// directory be booted with no registry and no image at all: weft's Pull treats
// the file as its "already materialised" sentinel and skips straight to boot.
type microVMConfig struct {
	Process microVMProcess `json:"process"`
}

type microVMProcess struct {
	Args []string    `json:"args"`
	Env  []string    `json:"env"`
	Cwd  string      `json:"cwd"`
	User microVMUser `json:"user"`
}

type microVMUser struct {
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
}

// writeMicroVMConfig records how to run bk inside the staged rootfs.
//
// LD_LIBRARY_PATH is spelled out rather than left to pkgx: in a container the
// image ENTRYPOINT ran bk THROUGH pkgx, which composed the environment at exec
// time, but a micro-VM's init execs the args verbatim. Without it the first
// thing that happens in the guest is /bin/sh failing to find libc.so.6 —
// measured, in exactly that way.
func writeMicroVMConfig(o stageOptions, closure []artifact.Resolved, zpkgDir string) error {
	libPath := strings.ReplaceAll(artifact.LibPath(closure, zpkgDir), zpkgDir, guestZpkgDir)
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LD_LIBRARY_PATH=" + libPath,
		"ZPKG_DIR=" + guestZpkgDir,
		"HOME=/root",
		"TMPDIR=/tmp",
	}
	if o.Dist != "" {
		env = append(env, "ZPKG_DIST="+o.Dist)
	}
	if o.Overlay != "" {
		env = append(env, "ZPKG_RECIPES_OVERLAY="+o.Overlay)
	}
	sort.Strings(env)

	cfg := microVMConfig{Process: microVMProcess{
		Args: []string{"/usr/local/bin/zpkb"},
		Env:  env,
		Cwd:  "/",
	}}
	b, err := jsonMarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(o.Root, ".weft-microvm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), append(b, '\n'), 0o644)
}

// Seams. Staging talks to a registry over the network; the tests drive these
// instead, so a builder test proves the ORCHESTRATION — closure before
// install, install before loader, loader before stubs — rather than re-proving
// artifact's transport.
var (
	resolveClosureFor = artifact.ResolveClosureFor
	// completeClosureFor is what a consumer's install runs: the recipes' closure
	// plus the providers of every soname the staged ELFs NEED (glibc, libstdc++,
	// libc++, ...). It installs what it adds.
	completeClosureFor = artifact.CompleteClosureFor
	installFor         = artifact.InstallFor
	findLoaderFor      = artifact.FindLoaderFor
	stubBinsStaged     = artifact.StubBinsStaged
)

// More seams, for the branches a filesystem will not produce on demand: a
// write that fails only on Close (a full disk, a network filesystem) and an
// encoder that cannot encode. Both messages are the only thing a user would
// ever see of these paths, so they are worth exercising.
var (
	ioCopy            = io.Copy
	closeWritten      = func(f *os.File) error { return f.Close() }
	jsonMarshalIndent = json.MarshalIndent
	osChmod           = os.Chmod
)
