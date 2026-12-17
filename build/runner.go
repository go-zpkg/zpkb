package build

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/config"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/fixup"
	"github.com/go-zpkg/zpkb/moustache"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/target"
)

// RefusalSourceVersionAbsent is the stable code (docs/refusal-codes.md) of a
// build whose every source URL answered "not found" for the version it built.
const RefusalSourceVersionAbsent = "SOURCE-VERSION-ABSENT"

// Runner drives a full build. Its side-effecting steps are fields so the whole
// orchestration is testable with stubs; NewRunner wires the real bk packages.
type Runner struct {
	// BuildInstall and Install are the staging and final prefixes the CURRENT
	// build is using, set before Run is called. They are published because the
	// prefix now carries the build's identity hash, which a stubbed Run cannot
	// predict — a real one reads it from the script moustache substituted it
	// into. Written by Build, never read by it.
	BuildInstall string
	Install      string

	// Built records, per BuiltKey(project, version), the hash of the build this
	// runner completed. A dependent built later in the same run finds that
	// dependency by it: under --stage-only the build is installed but not
	// published, and (project, version) alone is ambiguous once the seed holds
	// another build of the same version. Written by BuildPlan, read by Plan.
	Built map[string]string

	PickVersion func(project, constraint string) (string, error)
	// ResolveVersion resolves the MAIN project version from the recipe's own
	// `versions:` spec, so it matches the distributable URL's {{version.raw}}
	// rather than dist's already-built (possibly normalised) artifact list. It
	// also returns the raw upstream git tag the version was resolved from, for
	// the {{version.tag}} moustache used in GitHub release download URLs.
	ResolveVersion func(spec any, constraint string) (version, tag string, err error)
	// LockTags holds, per project, the version and upstream tag a lock recorded.
	// An exact pin ("=X") whose version is the lock's takes the lock's tag and
	// does not call ResolveVersion: the tag was resolved once, when the lock was
	// written, and listing the upstream again is what an offline run cannot do.
	LockTags map[string]LockedTag
	// RequireLockTag makes an exact pin that has no lock tag a refusal
	// (RefusalPinWithoutTag) instead of a fall-back to ResolveVersion, which
	// reaches the network. Set by a registry-only run.
	RequireLockTag bool
	// Fetch and FetchGit report WHAT they got, not merely that they got it: an
	// archive's SHA-256, a clone's commit. See SourceRef.
	Fetch    func(url, dest string, strip int) (sha256 string, err error)
	FetchGit func(repo, ref, dest string) (commit string, err error)
	// FetchFile COPIES a URL into dest unextracted, for a `sources:` entry with
	// `extract: false` or a distributable that is one plain file. It reports the
	// digest of what arrived, like Fetch.
	FetchFile func(url, dest string) (sha256 string, err error)
	// FetchSHA reads the checksum a recipe's `sha:` URL declares for an archive.
	// Nil disables verification — what a test that does not care about it wants;
	// the real runner always sets it.
	FetchSHA func(shaURL, archiveName string) (string, error)
	// DeclarePin tells the fetcher, before a fetch, that url is pinned to a
	// sha256 by the recipe. A GNU download that cannot reach ftp.gnu.org is read
	// from a mirror only for a pinned URL (the digest is what makes a mirror
	// safe). Nil is allowed: nothing is declared and no mirror is used.
	DeclarePin func(url, sha256hex string)
	// Offline is set for a run that must not touch the network: a `sha:`
	// checksum URL is then not fetched (see verifyChecksum).
	Offline       bool
	Touch         func(dir string) error
	Run           func(scriptPath string, env []string) error
	FixUp         func(fixup.Options) error
	WriteArtifact func(installDir, project, version, osn, arch, outDir string) (string, error)
	// ResolveDep, when set, resolves each dependency to a version so the build
	// gets {{deps.<project>.prefix}}/{{deps.<project>.version}} tokens.
	ResolveDep func(project, constraint string) (string, error)
	// ToolInstallable answers whether a BUILD dependency can actually be
	// installed here — its whole closure, not just a version of itself. Only
	// bootstrap asks, and only to decide what to leave to the host; nil falls
	// back to ResolveDep, which is the weaker question.
	//
	// The two differ. perl.org was in the s390x seed registry, so ResolveDep
	// said yes, and the build died installing it: our overlay declares
	// github.com/besser82/libxcrypt as a linux dependency of perl, and that is
	// the project being built.
	ToolInstallable func(project, constraint string) (string, error)
	// Provision, when set, installs a closure (specs are `name@constraint`) and
	// returns the shell environment it composes. Set under a seed pass, where the
	// generated script cannot ask zpkx itself: see BuildPlan.
	Provision   func(specs []string) (string, error)
	Concurrency int
	ZpkxBin     string
	BashPath    string
	// RecipeDir is the pantry project directory holding the recipe (package.yml)
	// and its sibling files. It is copied into the build tree as `props/` so
	// recipes can reference those files as `props/foo` or via the {{props}}
	// moustache (pkgx's convention). Empty disables the behaviour.
	RecipeDir string
	// LibcMode selects the C library the build links against. "zpkx" targets
	// the gnu.org/glibc artifact (sovereign FROM-scratch, linux only, C recipes);
	// anything else (default "") keeps the build container's system glibc.
	LibcMode string
	// Glibc pins the exact glibc artifact version to link against in LibcMode
	// "zpkx" (a chosen HPC floor, e.g. "2.27.0"); empty = newest.
	Glibc string
	// Bootstrap runs the build WITHOUT the base toolchain in its environment,
	// taking those tools from the host instead. It is for the first generation
	// on an architecture no registry has: see BootstrapToolDeps for why nothing
	// can otherwise be built first. It must not be set for an ordinary build --
	// an artifact made this way was driven by tools nobody pinned.
	Bootstrap bool

	// LookPath finds a host binary, for the one case bootstrap has to ask the
	// machine what it already has. nil means exec.LookPath. It is a field so a
	// test can answer without depending on what the machine running it happens
	// to have installed — /usr/bin/sed exists on every developer's laptop and
	// on none of the scratch images.
	LookPath func(string) (string, error)
}

// provision installs one closure through r.Provision and returns the
// environment it composes. An empty spec list is an empty environment and asks
// nothing of the provisioner.
func (r *Runner) provision(specs []string, what string) (string, error) {
	if len(specs) == 0 {
		return "", nil
	}
	env, err := r.Provision(specs)
	if err != nil {
		return "", fmt.Errorf("zpkb: the %s environment failed: %s: %w", what, strings.Join(specs, " "), err)
	}
	return env, nil
}

// toolInstallable is the stronger question when the caller can answer it, and
// the weaker one otherwise. A Runner wired with only ResolveDep keeps exactly
// the behaviour it had.
func (r *Runner) toolInstallable() func(project, constraint string) (string, error) {
	if r.ToolInstallable != nil {
		return r.ToolInstallable
	}
	return r.ResolveDep
}

func (r *Runner) lookPath() func(string) (string, error) {
	if r.LookPath != nil {
		return r.LookPath
	}
	return exec.LookPath
}

// SourceRef identifies the bytes a build was actually made from: which of the
// recipe's candidate URLs answered, and the digest of what came back.
//
// A recipe names a URL. A URL is not a source: the list form falls through to a
// mirror when the first host is down, a git tag can be re-cut, and more than
// half of this pantry fetches a tarball GitHub generates on request rather than
// one it stores. Recording the URL alone attests where we knocked, not what we
// were handed.
type SourceRef struct {
	URI    string // the candidate that actually answered
	SHA256 string // lowercase hex, for an archive
	Commit string // for a git source
	// Extra is what the recipe's `sources:` fetched, in the order it lists them:
	// every one of them, since none is a fallback for another. Only the
	// top-level SourceRef carries any.
	Extra []SourceRef
}

// Result reports what a build produced.
type Result struct {
	Version      string
	Install      string
	ScriptPath   string
	ArtifactPath string
	// Concrete is what this build IS: the platform, the resolved closure and
	// the digest of the canonical recipe. It is published verbatim as the
	// artifact's SpecAnnotation, which is what makes the identity below
	// RECOMPUTABLE by a reader rather than merely asserted.
	Concrete artifact.Concrete
	// SpecHash is Concrete.Hash(), the address: in `Install`, in the registry
	// tag, and checked against the annotation by artifact.VerifySpec.
	//
	// ⛔ IT IS A FUNCTION OF THE INPUTS, NEVER OF THE OUTPUT. It has to be,
	// because it is in `Install` — baked into every binary the build produces
	// — and hashing the result into the result is circular. Nix hashes the
	// derivation and Spack the concrete DAG for the same reason.
	SpecHash string
	// Source is empty for a recipe with no distributable (a few build entirely
	// from their dependencies).
	Source SourceRef
	// BuildEnv is every dependency this build resolved, at the version it
	// actually used — the compiler, its libc, and the tools the recipe
	// invoked. It is what makes a published artifact able to say what compiled
	// it, and the axis along which a rebuild for a toolchain vulnerability
	// differs from the build before it.
	//
	// Empty when the runner has no ResolveDep (a recipe with no
	// dependencies, and the test harness), which is a true statement rather
	// than a missing one.
	BuildEnv []moustache.Dep
	// Toolchain is the runtime projects the wrapper really linked in, read
	// after the build script ran (buildscript.ActualToolchainRuntime); BuildEnv
	// (declared dependencies only) does not hold them. Empty on a failed build.
	Toolchain []string
}

// Plan is everything a build is decided by, settled before anything is built:
// the version it resolved to, the closure it resolved, and the identity those
// two give it.
//
// ⛔⛔ IT EXISTS SO THE "ALREADY PUBLISHED?" QUESTION CAN BE ASKED ABOUT A
// BUILD. While an artifact was addressed by its version, the factory could ask
// that before resolving anything — and got the wrong answer whenever a recipe
// had changed, because the version had not. Now an artifact is addressed by its
// identity, the identity is a function of the resolved closure, and so the
// question cannot be asked until the closure exists. Nix and Spack both
// evaluate to a hash before consulting a binary cache, for this reason.
//
// Nothing in here touches the install prefix: that is what makes it separable
// at all, and it is also the invariant that keeps the hash a function of the
// INPUTS rather than of the output.
type Plan struct {
	// Version is what the recipe's own `versions:` spec resolved to, and Tag
	// the raw upstream git tag it came from.
	Version string
	Tag     string
	// Concrete is what this build IS, in the form the published artifact
	// carries in its SpecAnnotation and a reader can verify against the tag.
	Concrete artifact.Concrete
	// SpecHash is Concrete.Hash(): the 16 base32 characters a store path and
	// an OCI tag can both hold. ⛔ NOT A SECOND DEFINITION — it is read off
	// Concrete, so the prefix, the tag and the annotation cannot disagree.
	SpecHash string
	// BuildEnv is the closure as resolved from the recipe's DECLARED
	// dependencies, at the versions actually used. ⛔ It does NOT hold the
	// toolchain the wrapper adds on its own (glibc, libcxx), and the Plan does
	// not either: whether libcxx is in the store is only settled once the build
	// script's first zpkx eval has installed it, so Result.Toolchain is read
	// AFTER the script ran (go-zpkg/zpkb#619, #620 review).
	BuildEnv []moustache.Dep

	deps     []string
	toolDeps []string
	depToks  []moustache.Token
	// linkPrefixes are the resolved prefixes a recipe may link against by
	// {{deps.X.prefix}}; they reach the loader path (WrapOptions.LinkPrefixes).
	linkPrefixes []string
	fromHost     []string
	selfDropped  bool
}

// Plan resolves the version and the closure and computes the identity, doing
// none of the work that follows. It touches no directory.
func (r *Runner) Plan(recipe *pantry.Recipe, project, constraint string, tgt target.Target) (Plan, error) {
	var p Plan
	version, tag, err := r.versionAndTag(recipe, project, constraint)
	if err != nil {
		return p, err
	}
	p.Version = version
	// {{version.tag}} = the raw upstream git tag the version resolved from.
	// Some url-form specs have no meaningful tag; fall back to the version so
	// the token still expands rather than staying literal (→ a fetch 404).
	if tag == "" {
		tag = version
	}
	p.Tag = tag

	// ⭐ `version` is resolved above, before any dependency is reduced, so every
	// reduction in this function can be EXACT about a version scope rather than
	// unioning it. That ordering is why the feature is possible here and nowhere
	// else: a closure walk has no version at all (see ReduceDepsAt).
	p.deps = EvalLinkDepsAt(recipe.Dependencies, tgt, version)
	bd := buildDeps(recipe)
	if r.Bootstrap {
		_, p.selfDropped = bd[project]
		bd = WithoutSelfDep(project, bd)
		bd, p.fromHost = WithoutUnresolvable(bd, tgt, r.toolInstallable(), func(s string) { logf("%s", s) })
		if p.selfDropped {
			p.fromHost = append(p.fromHost, project)
		}
	}
	p.toolDeps = EvalToolDepsAt(project, recipe.Dependencies, bd, tgt, version)
	if r.Bootstrap {
		p.toolDeps = BootstrapToolDeps(bd, tgt)
	}
	if r.ResolveDep != nil {
		dt, resolved, err := DepTokensBuilt(recipe.Dependencies, bd, tgt, config.ZpkgDir(), r.ResolveDep, version, r.Built)
		if err != nil {
			return p, fmt.Errorf("resolve deps: %w", err)
		}
		p.depToks = dt
		p.BuildEnv = resolved
		p.linkPrefixes = LinkPrefixes(resolved)
	}

	// ⛔ DEPENDENCIES ARE IDENTIFIED BY THEIR RESOLVED PREFIX, AND THAT MAKES
	// THE HASH MERKLE FOR FREE. Once a dependency's own prefix carries its
	// own hash, hashing the prefix carries the dependency's whole identity
	// with it — transitively, all the way down. It is the same mechanism as a
	// Nix derivation referencing its inputs by store path.
	//
	// While a dependency is still installed at an unhashed `v<version>`, this
	// degrades to version-level precision for that edge and no further, and
	// it repairs itself as the registry is rebuilt. Said plainly rather than
	// hidden: a hash is only as sharp as what it is taken over.
	c, err := concreteOf(recipe, tgt, p.BuildEnv, libcChoice{Mode: r.LibcMode, Version: r.Glibc})
	if err != nil {
		return p, fmt.Errorf("build identity: %w", err)
	}
	p.Concrete = c
	// ⛔ NO GUARD HERE FOR AN EMPTY HASH, ON PURPOSE. Concrete.Hash() is ""
	// only for a spec that records NOTHING, and concreteOf always sets both
	// Platform and Recipe — so a check here is a branch no caller can reach
	// and no test can exercise, which a later reader mistakes for a real
	// case. The invariant is still enforced, one layer down and by something
	// that CAN fire: config.Compute panics on an empty hash, because a prefix
	// without one is the old `v<version>` shape and must never be produced.
	p.SpecHash = c.Hash()
	return p, nil
}

// Build runs the pipeline for project@constraint built for tgt (running on host)
// and, when distOut != "", packages an artifact there.
//
// It plans first. A caller that has already planned — the factory, which has
// to know the identity before it can ask whether this build is published —
// calls BuildPlan instead, so the closure is resolved once.
func (r *Runner) Build(recipe *pantry.Recipe, project, constraint string, tgt, host target.Target, distOut string) (Result, error) {
	p, err := r.Plan(recipe, project, constraint, tgt)
	if err != nil {
		return Result{Version: p.Version}, err
	}
	return r.BuildPlan(p, recipe, project, tgt, host, distOut)
}

// BuildPlan runs the pipeline for a plan already settled.
func (r *Runner) BuildPlan(p Plan, recipe *pantry.Recipe, project string, tgt, host target.Target, distOut string) (Result, error) {
	res := Result{Version: p.Version, BuildEnv: p.BuildEnv, SpecHash: p.SpecHash, Concrete: p.Concrete}
	version, tag := p.Version, p.Tag
	deps, toolDeps, depToks := p.deps, p.toolDeps, p.depToks
	fromHost, selfDropped := p.fromHost, p.selfDropped

	// ⛔ THE HASH GOES IN AS IT IS. It is already Concrete.Hash() — 16 base32
	// characters — and shortening it again here would make the prefix carry
	// a hash of a hash, which is a second definition wearing the first one's
	// name and would not match the tag.
	paths := config.Compute(project, version, p.SpecHash, tgt)
	// ⛔ PUBLISHED FOR THE SCRIPT RUNNER, which is a seam. A real `Run`
	// installs into the prefix the SCRIPT was given — moustache substituted
	// it — but a stubbed one has no script to read it from, and the prefix
	// now carries a hash no caller can predict. Without this a test harness
	// would have to recompute the identity, which is one more place for the
	// definition to drift. Set before Run is called and never read by the
	// pipeline itself.
	r.BuildInstall, r.Install = paths.BuildInstall, paths.Install
	res.Install = paths.Install
	// The two SCRATCH trees, and deliberately not paths.Install.
	//
	// Removing the installed prefix here destroyed the rootfs the build was
	// running in. In the sovereign generation /bin/sh is a symlink to
	// $ZPKG_DIR/gnu.org/bash/v<ver>/bin/bash and /lib/<loader> to glibc's,
	// because $ORIGIN in their RUNPATH has to resolve from the real location
	// — a copy would break it. So `bk factory` building gnu.org/bash at the
	// version /bin/sh points at deleted the shell BEFORE running a line, and
	// every later exec of a `#!/bin/sh` script died with
	//
	//	fork/exec …/configure: no such file or directory
	//
	// naming the script, which exists, rather than the interpreter, which no
	// longer did. Measured on the 78-package s390x generation: gnu.org/bash
	// is built 74th, and ALL FIVE packages after it fail — libtool, cpanmin.us,
	// help2man, gzip — while the 73 before it are untouched. Rebuilding
	// gnu.org/glibc is the same wound one level deeper: it removes the loader
	// every ELF names, after which nothing in the rootfs runs at all. That is
	// why the second generation could not rebuild its own toolchain.
	//
	// Nothing is lost by keeping it: the build installs into BuildInstall
	// (`+builddir`) and the rename at the end already removes paths.Install
	// immediately before replacing it. This one was redundant as well as
	// destructive — and dropping it means a FAILED rebuild no longer destroys
	// a working install, which is worth having on its own.
	for _, d := range []string{paths.Build, paths.StageRoot} {
		if err := osRemoveAll(d); err != nil {
			return res, err
		}
	}
	// Whether the final prefix is already there decides what a recipe that
	// ignores DESTDIR (writes straight to {{prefix}}) may leave behind.
	_, statErr := osStat(paths.Install)
	installPreexisted := statErr == nil
	if err := osMkdirAll(paths.Build, 0o755); err != nil {
		return res, err
	}
	if err := osMkdirAll(paths.Home, 0o755); err != nil {
		return res, err
	}

	// fetch source
	//
	// A recipe with NO distributable fetches nothing, and that is legitimate:
	// a few generate their whole tree from a script. But the build directory
	// is then EMPTY, and the first step that reaches for a file in it fails
	// with the least informative error the kernel has:
	//
	//	fork/exec …/gnu.org/gzip/v1.15/build/configure: no such file or
	//	directory
	//
	// which reads as "the script is missing" and sends its reader to look at
	// the tarball, the extractor and the shebang — three places that are
	// fine. Measured: that hunt cost six eliminated hypotheses on the s390x
	// second generation before anyone read this branch.
	//
	// So SAY it. One line, on the path where nothing is fetched, naming the
	// consequence rather than the fact.
	if recipe.Distributable == nil {
		logf("recipe declares no distributable: %s stays empty unless a script step fills it", paths.Build)
	}
	if recipe.Distributable != nil {
		srcs, err := sourcesOf(recipe.Distributable, version, tag)
		if err != nil {
			return res, err
		}
		// A list-form distributable lists the canonical source first and fallback
		// mirrors after. Try each in order; a transient failure on one mirror
		// (e.g. a 502 from the primary) then falls through to the next rather than
		// killing an otherwise-buildable recipe. Only fail if every candidate does.
		var fetchErr, otherErr error
		for i, src := range srcs {
			r.declarePin(src)
			var got string
			if src.git {
				got, fetchErr = r.FetchGit(src.url, src.ref, paths.Build)
			} else if src.file {
				got, fetchErr = r.FetchFile(src.url, paths.Build)
			} else {
				got, fetchErr = r.Fetch(src.url, paths.Build, src.strip)
			}
			if fetchErr == nil {
				// SAY SO. Nothing logged a fetch, and that silence cost a day:
				// four gen1 packages failed at `./configure` with the build
				// directory apparently empty, and the log could not distinguish
				// "the fetch did not happen" from "the fetch happened and put
				// the tree somewhere else" — because a SUCCESSFUL build's log
				// looked exactly the same, which is what finally ruled the
				// inference out. One line per build, naming what answered and
				// how much of it arrived.
				// Counted ONCE: two calls could disagree, and a line that
				// says "1 entries" is a line nobody trusts again.
				n := countEntries(paths.Build)
				logf("fetched %s → %s in %s", src.url, plural(n, "entry", "entries"), paths.Build)
				// Which candidate answered is half the record. A build that fell
				// through to a mirror and one that did not are different builds,
				// and only this says which happened.
				res.Source = SourceRef{URI: src.url}
				if src.git {
					res.Source.Commit = got
				} else {
					res.Source.SHA256 = got
				}
				if err := r.verifyChecksum(src, got); err != nil {
					// NOT a fetch failure, so NOT a reason to try the next mirror.
					// A build that quietly succeeded from a second host after the
					// first served bytes nobody expected is a build that hid the
					// one event this check exists to surface.
					return res, err
				}
				break
			}
			if !errors.Is(fetchErr, fetch.ErrNotFound) && otherErr == nil {
				otherErr = fetchErr
			}
			if i < len(srcs)-1 {
				logf("fetch %s failed (%v); trying next mirror", src.url, fetchErr)
			}
		}
		// The loop keeps only the LAST error. SOURCE-VERSION-ABSENT means EVERY
		// source answered "not found"; one source that failed any other way
		// (5xx, network, 403) proves nothing about the version, so that error
		// is the one reported, not the mirror's 404.
		if fetchErr != nil && otherErr != nil {
			fetchErr = otherErr
		}
		// An exact pin (`=X`) is planned with no network, so a version that
		// does not exist upstream is only discovered here, by the server
		// answering "not found" to the URL the version builds. Say WHICH
		// project and version, under a code a script can match. (errors.Is of
		// a nil error is false, so this guard needs no nil check of its own.)
		if errors.Is(fetchErr, fetch.ErrNotFound) {
			return res, fmt.Errorf("%s: %s@%s has no source upstream (%w); if the version was pinned with =%s, it does not exist",
				RefusalSourceVersionAbsent, project, version, fetchErr, version)
		}
		if fetchErr != nil {
			return res, fmt.Errorf("fetch: %w", fetchErr)
		}
		if err := r.Touch(paths.Build); err != nil {
			return res, err
		}
	}

	// ⛔ `sources:` IS NOT `distributable:`'s LIST FORM. That list is MIRRORS of
	// one source — the loop above stops at the first that answers — so it could
	// never have carried a second artifact. Here EVERY entry is fetched, each
	// pinned, and any failure is the build's failure: a recipe that names a patch
	// or a second tarball needs it, and building without it would produce an
	// artifact that looks identical to a complete one.
	extras, err := extraSourcesOf(recipe.Sources, version, tag)
	if err != nil {
		return res, err
	}
	extras, err = selectSources(extras, version, tgt.Platform, tgt.Arch)
	if err != nil {
		return res, err
	}
	for _, src := range extras {
		dst := filepath.Join(paths.Build, src.dest)
		r.declarePin(src)
		var got string
		var fetchErr error
		if src.file {
			got, fetchErr = r.FetchFile(src.url, dst)
		} else {
			got, fetchErr = r.Fetch(src.url, dst, src.strip)
		}
		if fetchErr != nil {
			return res, fmt.Errorf("fetch source %s: %w", src.url, fetchErr)
		}
		if err := r.verifyChecksum(src, got); err != nil {
			return res, err
		}
		logf("fetched source %s → %s", src.url, src.dest)
		res.Source.Extra = append(res.Source.Extra, SourceRef{URI: src.url, SHA256: got})
	}
	if len(extras) > 0 {
		if err := r.Touch(paths.Build); err != nil {
			return res, err
		}
	}

	// Expose the recipe's own directory as `props/` in the build tree — pkgx's
	// convention: a recipe references its sibling files (patches, helper scripts)
	// as `props/foo` or via the {{props}} moustache, where `props` IS the recipe
	// directory (e.g. gnu.org/tar's props/iconv.patch is projects/gnu.org/tar/
	// iconv.patch). Copy the whole recipe dir (package.yml included, harmless).
	propsDir := filepath.Join(paths.Build, "props")
	if r.RecipeDir != "" {
		if _, err := osStat(r.RecipeDir); err == nil {
			if err := copyProps(r.RecipeDir, propsDir); err != nil {
				return res, fmt.Errorf("copy props: %w", err)
			}
		}
	}

	// deps + tokens + script. The RESOLUTION happened before the prefix was
	// chosen — see the identity block above — so only the token assembly is
	// here, where `paths` exists.
	// ⛔ {{prefix}} IS THE FINAL PREFIX (go-zpkg/zpkb#575). It used to be
	// <Install>+builddir and was renamed afterwards, so every path configure
	// compiled in (bash's, openssl's OPENSSLDIR, ncurses' terminfo dirs) named a
	// directory that no longer existed. Staging is DESTDIR's job now (GNU Coding
	// Standards §7.2.4): the install step writes under paths.StageRoot, and the
	// atomic swap below keeps the rootfs-safety of go-zpkg/zpkb#292.
	toks := moustache.Prefix(paths.Install)
	toks = append(toks, moustache.Version(version, "version")...)
	toks = append(toks, moustache.Token{From: "version.tag", To: tag})
	toks = append(toks, moustache.Host(tgt.Arch, tgt.Triple, tgt.Platform, r.concurrency())...)
	toks = append(toks,
		moustache.Token{From: "srcroot", To: paths.Build},
		moustache.Token{From: "props", To: propsDir},
		moustache.Token{From: "pkgx.prefix", To: config.ZpkgDir()},
	)
	toks = append(toks, depToks...)
	// A recipe that build-depends on itself still interpolates its own prefix.
	// Appended AFTER the resolved tokens so it can only fill a gap, never
	// displace a real artifact's prefix: on an architecture where the artifact does
	// exist, nothing was dropped and this produces nothing.
	if selfDropped {
		toks = append(toks, HostPrefixForSelfDep(project, recipe.Provides, r.lookPath())...)
	}
	user, err := buildscript.Generate(recipe.Build, buildscript.Options{Target: tgt, PkgVersion: version, Tokens: toks})
	if err != nil {
		return res, fmt.Errorf("generate: %w", err)
	}
	// A token we dropped a dependency for is left verbatim in the script, and a
	// literal {{deps.…}} reaching the shell fails somewhere unrecognisable.
	// gnu.org/sed builds with {{deps.gnu.org/sed.prefix}}, so dropping ITS
	// self-edge would do exactly that.
	//
	// Checked as a SYMPTOM rather than against a list of the recipes known to
	// do it: the list would be right today and silently short later.
	if r.Bootstrap && strings.Contains(user, "{{deps.") {
		return res, fmt.Errorf("bootstrap: %s builds from a dependency prefix we cannot provide here "+
			"(an unresolved {{deps.…}} remains); it needs an artifact of its own build dependency first", project)
	}
	// Materialise the build-shim helpers (fix-shebangs.ts, …) into a per-build
	// libexec dir alongside the generated script, and prepend it to PATH via
	// ShimPath so recipes that exec them (`fix-shebangs.ts bin/*`) resolve.
	libexecDir := paths.Build + ".libexec"
	if err := writeLibexec(libexecDir, r.LibcMode == "zpkx", tgt.Triple, tgt.Platform, tgt.Arch); err != nil {
		return res, fmt.Errorf("write libexec: %w", err)
	}
	// The map is derived from the root the build really uses and refused when it
	// would not cover the build directories: a no-op map ships the builder's
	// path silently (go-zpkg/bk#387).
	prefixMap, err := buildscript.PrefixMapFor(paths.Root, paths.Home, paths.Src, paths.Build, paths.Test)
	if err != nil {
		return res, err
	}
	wo := buildscript.WrapOptions{
		PrefixMap:  prefixMap,
		UserScript: user, Deps: deps, ToolDeps: toolDeps, Target: tgt, Host: host,
		Home: paths.Home, SrcRoot: paths.Build, ZpkgDir: config.ZpkgDir(), Install: paths.Install, Destdir: paths.StageRoot, Project: project,
		ZpkxBin: r.ZpkxBin, BashPath: r.BashPath, ShimPath: libexecDir,
		LibcZpkx:     r.LibcMode == "zpkx",
		Glibc:        r.Glibc,
		Bootstrap:    r.Bootstrap,
		LinkPrefixes: p.linkPrefixes,
	}
	if r.Provision != nil {
		// ⛔ A SEED PASS PROVISIONS THE ENVIRONMENT HERE, BEFORE THE SCRIPT EXISTS.
		// The zpkx a script calls refuses every package request below a seed, so
		// the factory installs both closures itself (from the seed, recorded in its
		// ledger) and writes what they compose into the script. A failure is the
		// build's failure, named for the closure that did not install.
		if wo.ToolEnv, err = r.provision(wo.ToolSpecs(), "tool"); err != nil {
			return res, err
		}
		if wo.DepEnv, err = r.provision(wo.DepSpecs(), "dependency"); err != nil {
			return res, err
		}
		wo.Provisioned = true
	}
	script := buildscript.Wrap(wo)
	res.ScriptPath = paths.Build + ".sh"
	if err := osWriteFile(res.ScriptPath, []byte(script), 0o755); err != nil {
		return res, err
	}

	// ⛔ A step AFTER `make install` reads {{prefix}} (ncurses: `cd
	// {{prefix}}/lib/pkgconfig; sed -i *.pc`, pcre2: `sed pcre2-config`) and, with
	// the files staged under DESTDIR, found nothing there (seed pass 1l). While
	// the build runs, the final prefix is a SYMLINK to the stage, so {{prefix}}
	// names the files being installed whether they were written through DESTDIR
	// or straight at the prefix. A symlink rather than a bind mount: it needs no
	// privilege and no mount namespace, and it exists on every platform builds
	// run on. It is removed before the swap, so the atomic rename (go-zpkg/zpkb
	// #292) is untouched. Only when the prefix is NOT there already: a same-hash
	// rebuild must not replace a live directory the rootfs may point into.
	unlink := func() {}
	if !installPreexisted {
		var err error
		if unlink, err = linkPrefixToStage(paths); err != nil {
			return res, fmt.Errorf("stage install: %w", err)
		}
	}
	defer unlink()

	// run (sanitized env), stage, fix-up
	if err := r.Run(res.ScriptPath, SanitizedEnv(paths.Home, config.ZpkgDir())); err != nil {
		// Name what the host was asked to supply. Twice now a seed build has
		// died with `exit status 127` -- command not found -- because a tool
		// bootstrap left to the machine was not on the machine either:
		// facebook.com/zstd wanted cmake and ninja, and this Ubuntu had
		// neither. The drop is logged when it happens, but by the time the
		// failure prints, that line is hundreds of lines back and belongs to a
		// different recipe half the time.
		//
		// Attached to EVERY bootstrap failure, not only a 127, because reading
		// the exit code out of this error means matching on its text -- which
		// is how a transient failure quietly becomes a different diagnosis.
		// One extra clause on a failure that is already being read is cheap.
		if len(fromHost) > 0 {
			return res, fmt.Errorf("run: %w; bootstrap took these from the host, and one of them may not be there: %s%s",
				err, strings.Join(fromHost, ", "), buildDirListing(paths.Build, err))
		}
		return res, fmt.Errorf("run: %w%s", err, buildDirListing(paths.Build, err))
	}
	// ⛔ THE TOOLCHAIN IS READ HERE, AFTER THE SCRIPT, NOT AT PLAN TIME. The
	// wrapper adds +libcxx.llvm.org to every zpkx eval and looks the store up
	// for it only once that eval has installed it, so before the script ran a
	// fresh store has no libcxx and the plan would say libstdc++ for a build
	// that linked libc++. Same function the wrapper's decision is mirrored by.
	res.Toolchain = buildscript.ActualToolchainRuntime(config.ZpkgDir(), r.LibcMode == "zpkx", tgt.Platform)
	// Stage the completed +builddir tree onto the final versioned prefix. The
	// build and its install step have already succeeded; only this atomic rename
	// remains. If the destination prefix already exists — the same version got
	// built earlier in the dependency closure, or this is a re-run — it is a
	// completed duplicate install and is safe to replace, so remove it first and
	// let the rename proceed rather than fail with "file exists".
	// Move the old one ASIDE rather than delete it, and only drop it once the
	// new one is in place.
	//
	// The same hazard as the up-front removal, one window narrower: between
	// an unlink and a rename the prefix does not exist, and in the sovereign
	// rootfs /bin/sh and /lib/<loader> are symlinks INTO it. Two syscalls is
	// a short window, but a rename that FAILS — a full disk, a crossed
	// filesystem — leaves it open for good, and a rootfs with no shell cannot
	// run the next build or report why.
	//
	// Rename is atomic within a filesystem, so the swap either happens or
	// does not; the old tree goes back if the new one cannot land.
	unlink()
	staged, statErr := osReadDir(paths.BuildInstall)
	switch {
	case statErr != nil || (len(staged) == 0 && installPreexisted):
		// No stage content: the prefix already existed, so the recipe wrote it
		// in place (DESTDIR-blind: go build -o {{prefix}}/bin, pip --prefix).
		// An empty stage must never be renamed over that live prefix.
		_ = osRemoveAll(paths.StageRoot)
	case len(staged) == 0:
		// ⛔ The build step succeeded and put nothing in the stage (nor, through
		// the prefix link, in the prefix): renaming an empty tree onto the
		// final prefix would publish a package with no files in it.
		_ = osRemoveAll(paths.StageRoot)
		return res, fmt.Errorf("stage install: the build installed nothing under %s (does the install step honour DESTDIR?)", paths.Install)
	default:
		if err := swapIntoPlace(paths); err != nil {
			return res, err
		}
	}
	rootfs, err := RootfsSubdir(recipe)
	if err != nil {
		return res, fmt.Errorf("fix-up: %w", err)
	}
	var rootfsDeps []string
	if rootfs != "" {
		for _, d := range p.BuildEnv {
			rootfsDeps = append(rootfsDeps, d.Path)
		}
	}
	if err := r.FixUp(fixup.Options{Prefix: paths.Install, BuildInstall: paths.BuildInstall, Platform: tgt.Platform, ZpkgDir: config.ZpkgDir(), Rootfs: rootfs, RootfsDeps: rootfsDeps}); err != nil {
		return res, fmt.Errorf("fix-up: %w", err)
	}

	if r.Built == nil {
		r.Built = map[string]string{}
	}
	r.Built[BuiltKey(project, version)] = p.SpecHash

	// package
	if distOut != "" {
		// OSDir rather than Platform: the libc belongs in the artifact path, or
		// a glibc bottle and a musl bottle of the same version overwrite each
		// other and the survivor says nothing about which it is.
		p, err := r.WriteArtifact(paths.Install, project, version, tgt.OSDir(), tgt.Arch, distOut)
		if err != nil {
			return res, fmt.Errorf("package: %w", err)
		}
		res.ArtifactPath = p
	}
	return res, nil
}

// swapIntoPlace renames the staged prefix onto the final one, moving a previous
// install aside first and putting it back if the new one cannot land. The
// staging directory is dropped afterwards (best effort: the factory sweeps it).
func swapIntoPlace(paths config.Paths) error {
	stale := paths.Install + ".replacing"
	_ = osRemoveAll(stale) // a previous crash could have left one
	haveOld := false
	if _, err := osStat(paths.Install); err == nil {
		if err := osRename(paths.Install, stale); err != nil {
			return fmt.Errorf("stage install: move the old prefix aside: %w", err)
		}
		haveOld = true
	}
	if err := osRename(paths.BuildInstall, paths.Install); err != nil {
		if haveOld {
			// Put it back. A build that failed to install must not also have
			// removed what was working.
			_ = osRename(stale, paths.Install)
		}
		return fmt.Errorf("stage install: %w", err)
	}
	if haveOld {
		if err := osRemoveAll(stale); err != nil {
			return fmt.Errorf("stage install: drop the replaced prefix: %w", err)
		}
	}
	_ = osRemoveAll(paths.StageRoot)
	return nil
}

// linkPrefixToStage makes the (absent) final prefix a symlink to the staged
// tree and returns the function that removes it again. The removal only ever
// unlinks a symlink: it never deletes a directory that appeared at the prefix.
func linkPrefixToStage(paths config.Paths) (func(), error) {
	if err := os.MkdirAll(paths.BuildInstall, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(paths.Install), 0o755); err != nil {
		return nil, err
	}
	if err := os.Symlink(paths.BuildInstall, paths.Install); err != nil {
		return nil, err
	}
	return func() {
		if fi, err := os.Lstat(paths.Install); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(paths.Install)
		}
	}, nil
}

func (r *Runner) concurrency() int {
	if r.Concurrency > 0 {
		return r.Concurrency
	}
	return runtime.NumCPU()
}

// BuildDeps is a recipe's build-time dependency map, which lives under the
// free-form `build:` node rather than in a typed field. Exported because a
// recipe's build deps are as capable of naming an unpublishable version as its
// runtime ones — `bk depgaps` counts both.
func BuildDeps(recipe *pantry.Recipe) map[string]any { return buildDeps(recipe) }

// RootfsSubdir is the recipe's `build.rootfs`: the subdirectory of the install
// prefix that holds a root filesystem to be made self-contained, or "" when the
// recipe does not opt in. A key of the wrong type or shape is an error, not an
// absence: silently skipping it would ship the unclosed rootfs it asked to avoid.
func RootfsSubdir(recipe *pantry.Recipe) (string, error) {
	// A Build that is not a map (the script shorthand) leaves m nil, and a nil
	// map has no key: the lookup below answers "absent" for it.
	m, _ := recipe.Build.(map[string]any)
	v, present := m["rootfs"]
	if !present {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("build.rootfs must be a string, got %T", v)
	}
	if err := fixup.ValidRootfsSubdir(s); err != nil {
		return "", err
	}
	return s, nil
}

func buildDeps(recipe *pantry.Recipe) map[string]any {
	if m, ok := recipe.Build.(map[string]any); ok {
		if bd, ok := m["dependencies"].(map[string]any); ok {
			return bd
		}
	}
	return nil
}

type source struct {
	url   string
	strip int
	git   bool
	ref   string
	// sha is the URL of a file holding the expected checksum, which is how the
	// pantry format already spells this: `sha: ${{url}}.sha256`, pointing at
	// what the upstream publishes NEXT to the tarball. A digest written into
	// the recipe would have to be re-written for every version; this one moves
	// with the URL, which is why openssl.org — the only recipe that had one —
	// spells it this way.
	sha string
	// sha256 is the digest the RECIPE pins, already resolved for the version
	// being built. Empty when the recipe pins nothing.
	sha256 string
	// file is a plain file to be copied, not an archive to be unpacked: the
	// recipe said `extract: false`. It is asked for, never inferred from an
	// unrecognised extension, so a misspelt `.tar.gzz` still fails loudly.
	file bool
	// dest is the directory, relative to the build directory, a `sources:`
	// entry lands in. "." for the main distributable.
	dest string
	// platforms is the raw `platforms:` of a `sources:` entry, in the recipe-level
	// key's spelling (see pantry.Supports). nil means every platform.
	platforms any
	// versions is the `versions:` constraint of a `sources:` entry, in the
	// grammar the dependency constraints use (see checkSourceVersions). "" means
	// every version of the package.
	versions string
}

// oneSource derives a single fetch source from a scalar (string) or map-form
// distributable entry, applying the version moustaches to its fields. Each
// entry keeps its own url / strip-components / git ref.
func oneSource(dist any, version string, toks []moustache.Token) (source, error) {
	return oneSourceDigest(dist, version, toks, false)
}

// oneSourceDigest is oneSource with the option of NOT resolving the sha256: a
// `sources:` entry whose `versions` excludes the version being built is kept
// only so coverage can be judged, and its per-version digest map must not be
// consulted (it has no entry for this version, by design).
func oneSourceDigest(dist any, version string, toks []moustache.Token, skipDigest bool) (source, error) {
	switch d := dist.(type) {
	case string:
		return source{url: moustache.Apply(d, toks)}, nil
	case map[string]any:
		s := source{url: moustache.Apply(str(d["url"]), toks)}
		if ref, ok := d["ref"].(string); ok && ref != "" {
			s.git, s.ref = true, moustache.Apply(ref, toks)
		}
		if !skipDigest {
			pinned, err := pinnedDigest(d["sha256"], version)
			if err != nil {
				return s, err
			}
			s.sha256 = pinned
		}
		// `${{url}}` in a sha refers to this entry's own url, so the token is
		// added here rather than by the caller: a list-form distributable has a
		// different url per entry, and openssl.org is exactly that shape.
		if sha := str(d["sha"]); sha != "" {
			s.sha = moustache.Apply(sha, append(toks, moustache.Token{From: "url", To: s.url}))
		}
		switch sc := d["strip-components"].(type) {
		case int:
			s.strip = sc
		case string:
			s.strip, _ = strconv.Atoi(sc)
		}
		if s.url == "" {
			return s, fmt.Errorf("distributable has no url")
		}
		if raw, present := d["extract"]; present {
			ex, ok := raw.(bool)
			if !ok {
				return s, fmt.Errorf("%s: extract must be true or false, got %T", s.url, raw)
			}
			s.file = !ex
		}
		if s.file {
			// ⛔ A PLAIN FILE HAS NO STRUCTURE TO TELL IT FROM AN ERROR PAGE.
			// An archive that is really an HTML 404 fails in the decompressor; a
			// copied file that is one looks exactly like a short file. So the
			// digest is not optional here, and options that mean nothing for a
			// copied file are refused rather than silently ignored.
			if s.git {
				return s, fmt.Errorf("%s: extract: false and ref cannot be combined — a git checkout is a tree", s.url)
			}
			if _, has := d["strip-components"]; has {
				return s, fmt.Errorf("%s: strip-components has no meaning with extract: false", s.url)
			}
			if s.sha256 == "" && !skipDigest {
				return s, fmt.Errorf("%s: a plain file (extract: false) must pin a sha256", s.url)
			}
		}
		return s, nil
	default:
		return source{}, fmt.Errorf("unsupported distributable %T", dist)
	}
}

// sourcesOf derives the ordered candidate fetch sources from a recipe's
// distributable. A scalar or map yields a single candidate; a list yields one
// candidate per entry, in order — the canonical source first and fallback
// mirrors after (e.g. freetype.org ships the savannah tarball plus a mirror) —
// so Build can retry the next mirror when one is unreachable.
func sourcesOf(dist any, version, tag string) ([]source, error) {
	toks := moustache.Version(version, "version")
	// GitHub release download URLs interpolate {{version.tag}} (the raw upstream
	// git tag). Include it so the distributable URL fetches rather than 404ing on
	// a literal, unexpanded token. An empty tag falls back to the version string.
	if tag == "" {
		tag = version
	}
	toks = append(toks, moustache.Token{From: "version.tag", To: tag})
	if lst, ok := dist.([]any); ok {
		if len(lst) == 0 {
			return nil, fmt.Errorf("distributable list is empty")
		}
		srcs := make([]source, 0, len(lst))
		for _, e := range lst {
			s, err := oneSource(e, version, toks)
			if err != nil {
				return nil, err
			}
			srcs = append(srcs, s)
		}
		return srcs, nil
	}
	s, err := oneSource(dist, version, toks)
	if err != nil {
		return nil, err
	}
	return []source{s}, nil
}

// extraSourcesOf derives the recipe's `sources:`: a list in which EVERY entry
// is fetched. Unlike a list-form distributable (mirrors of one source), no entry
// stands in for another.
//
// Each entry must be a map carrying a `sha256` — the string shorthand is
// refused because it has nowhere to put one, which is the whole point of the
// key — and may carry `strip-components`, `dest` (a directory relative to the
// build directory, default ".") and `extract: false` for a plain file. A git
// `ref` is refused: a commit is not a hash of bytes, so it could not be pinned.
func extraSourcesOf(v any, version, tag string) ([]source, error) {
	if v == nil {
		return nil, nil
	}
	lst, ok := v.([]any)
	if !ok || len(lst) == 0 {
		return nil, fmt.Errorf("sources must be a non-empty list, got %T", v)
	}
	toks := moustache.Version(version, "version")
	if tag == "" {
		tag = version
	}
	toks = append(toks, moustache.Token{From: "version.tag", To: tag})
	out := make([]source, 0, len(lst))
	for i, e := range lst {
		d, ok := e.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("sources[%d] must be a map with url and sha256, got %T", i, e)
		}
		// The version filter runs BEFORE the digest is resolved: an entry for
		// another version has no pin for this one, and must not fail the build.
		constraint := ""
		if raw, present := d["versions"]; present && raw != nil {
			vs, err := checkSourceVersions(raw)
			if err != nil {
				return nil, fmt.Errorf("sources[%d] %s: %w", i, str(d["url"]), err)
			}
			constraint = vs
		}
		// FAIL CLOSED, like VersionConstraintHolds (lint, lock and plan ask the
		// same question): a version that cannot be compared with the constraint
		// is a refusal of the build, not an entry fetched on a guess.
		holds, herr := VersionConstraintHolds(constraint, version)
		if herr != nil {
			return nil, fmt.Errorf("sources[%d] %s: %w", i, str(d["url"]), herr)
		}
		excluded := constraint != "" && !holds
		s, err := oneSourceDigest(d, version, toks, excluded)
		if err != nil {
			return nil, fmt.Errorf("sources[%d]: %w", i, err)
		}
		s.versions = constraint
		if s.git {
			return nil, fmt.Errorf("sources[%d] %s: a git ref cannot be pinned by a sha256, so it is not a source", i, s.url)
		}
		if s.sha256 == "" && !excluded {
			return nil, fmt.Errorf("sources[%d] %s: sha256 is required — an unpinned extra source is the defect this key exists to remove", i, s.url)
		}
		if raw, present := d["platforms"]; present && raw != nil {
			if err := checkSourcePlatforms(raw); err != nil {
				return nil, fmt.Errorf("sources[%d] %s: %w", i, s.url, err)
			}
			s.platforms = raw
		}
		s.dest = "."
		if raw, present := d["dest"]; present {
			ds, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("sources[%d] %s: dest must be a string, got %T", i, s.url, raw)
			}
			ds = moustache.Apply(ds, toks)
			if !filepath.IsLocal(ds) {
				return nil, fmt.Errorf("sources[%d] %s: dest %q must be a directory inside the build directory", i, s.url, ds)
			}
			s.dest = ds
		}
		out = append(out, s)
	}
	return out, nil
}

// checkSourcePlatforms refuses a `platforms:` of a `sources:` entry that names
// no machine the builder knows: an unknown spelling would otherwise match
// nothing, and the entry would be skipped on every host without a word.
// The grammar is the recipe-level key's (a string or a list of `os` or
// `os/arch`), checked against the one vocabulary in package target.
func checkSourcePlatforms(v any) error {
	var entries []any
	switch x := v.(type) {
	case string:
		entries = []any{x}
	case []any:
		entries = x
	default:
		return fmt.Errorf("platforms must be a string or a list of strings, got %T", v)
	}
	if len(entries) == 0 {
		return fmt.Errorf("platforms is an empty list, which would skip the entry everywhere")
	}
	for _, e := range entries {
		s, ok := e.(string)
		if !ok {
			return fmt.Errorf("platforms entry %v is not a string", e)
		}
		osn, arch, hasArch := strings.Cut(strings.TrimSpace(s), "/")
		if !target.IsPlatform(osn) || (hasArch && !target.IsPair(osn, arch)) {
			return fmt.Errorf("platforms entry %q is not a known platform (want an OS such as linux, or os/arch such as linux/x86-64)", s)
		}
	}
	return nil
}

// selectSources keeps the `sources:` entries that apply to the target. An entry
// with no `platforms` applies everywhere. When some entries are restricted and
// NONE of them covers the target the build is refused — a bootstrap archive
// for another host is not a substitute for the one this host needs, and going
// on without it fails later, somewhere unrecognisable.
func selectSources(all []source, version, platform, arch string) ([]source, error) {
	var out []source
	restricted, covered := 0, 0
	for _, s := range all {
		if s.platforms == nil {
			out = append(out, s)
			continue
		}
		restricted++
		if pantry.Supports(&pantry.Recipe{Platforms: s.platforms}, platform, arch) {
			covered++
			out = append(out, s)
		}
	}
	if restricted > 0 && covered == 0 {
		return nil, fmt.Errorf("sources: no platform-restricted entry covers the target %s/%s", platform, arch)
	}
	return selectSourceVersions(out, version)
}

// Refusal codes of the `versions:` condition of a `sources:` entry.
const (
	// RefusalSourcesVersionUncovered: entries carry `versions:`, and none holds
	// for the version being built.
	RefusalSourcesVersionUncovered = "SOURCES-VERSION-UNCOVERED"
	// RefusalSourcesAmbiguous: two entries that both hold for the version land
	// on the same destination (and file name), one of them version-restricted,
	// so which one wins would be an accident.
	RefusalSourcesAmbiguous = "SOURCES-AMBIGUOUS"
	// RefusalSourcesVersionsInvalid: a `versions:` that is not a string, or not
	// a constraint of the dependency grammar.
	RefusalSourcesVersionsInvalid = "SOURCES-VERSIONS-INVALID"
)

// selectSourceVersions applies the `versions:` of the entries to the version
// being built, the version twin of the platform filter above. An entry without
// `versions` applies to every version. When some entries are restricted and NONE
// holds for the version, the build is refused and the version named.
func selectSourceVersions(in []source, version string) ([]source, error) {
	restricted := 0
	for _, s := range in {
		if s.versions != "" {
			restricted++
		}
	}
	if restricted == 0 {
		return in, nil
	}
	v := artifact.ParseVer(version)
	if v.Raw == "" {
		return nil, fmt.Errorf("%s: sources: version %q cannot be compared with a `versions` constraint", RefusalSourcesVersionUncovered, version)
	}
	// Entries that land on the same (cleaned) destination are judged together.
	//  - one restricted entry alone is OPTIONAL: not fetched for other versions;
	//  - two or more restricted entries, no unrestricted one, are ALTERNATIVES:
	//    exactly one must hold (none: UNCOVERED, several: AMBIGUOUS);
	//  - an unrestricted entry beside restricted ones is an OVERLAY, as two
	//    unrestricted archives on one dest are today: nothing is refused.
	var keys []string
	groups := map[string][]int{}
	for i, s := range in {
		k := sourceKey(s)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], i)
	}
	keep := make([]bool, len(in))
	for _, k := range keys {
		unrestricted := 0
		var matched []int
		for _, i := range groups[k] {
			s := in[i]
			if s.versions == "" {
				unrestricted++
				keep[i] = true
			} else if disableSourceVersionFilter || v.Satisfies(s.versions) {
				matched = append(matched, i)
				keep[i] = true
			}
		}
		if unrestricted > 0 || len(groups[k]) < 2 {
			continue
		}
		switch {
		case len(matched) == 0:
			return nil, fmt.Errorf("%s: sources: no entry for destination %q holds for version %s", RefusalSourcesVersionUncovered, k, version)
		case len(matched) > 1:
			return nil, fmt.Errorf("%s: sources: %s and %s both apply to version %s and land on %q", RefusalSourcesAmbiguous, in[matched[0]].url, in[matched[1]].url, version, k)
		}
	}
	var out []source
	for i, s := range in {
		if keep[i] {
			out = append(out, s)
		}
	}
	return out, nil
}

// sourceKey names where an entry lands: its cleaned destination, plus the file
// name for a plain file (two files in one directory only collide on a name).
func sourceKey(s source) string {
	k := path.Clean(s.dest)
	if s.file {
		k += "/" + path.Base(s.url)
	}
	return k
}

// VersionConstraintHolds answers whether a `sources:` entry's `versions`
// constraint holds for version. The builder (extraSourcesOf) and the callers
// outside the package (`zpkb lint --check-newest-pinned`, `zpkb lock`, `zpkb
// plan`) all ask this one function: a `sources:` entry whose `versions` does not
// hold for a version is not judged against that version's pins.
//
// It FAILS CLOSED. An absent constraint (nil or "") holds for every version;
// anything else must be a constraint the grammar reads, and the version must
// parse. A constraint that is not a string, not in the grammar, or a version
// that cannot be compared is an ERROR, never "holds" and never "does not hold":
// both answers would be a guess, and a caller that skips an entry on a guess
// reports a clean sweep over what it did not read.
func VersionConstraintHolds(constraint any, version string) (bool, error) {
	if constraint == nil {
		return true, nil
	}
	if s, ok := constraint.(string); ok && s == "" {
		return true, nil
	}
	c, err := checkSourceVersions(constraint)
	if err != nil {
		return false, err
	}
	v := artifact.ParseVer(version)
	// ParseVer reads any string (a non-numeric segment parses as 0), so "can be
	// compared" is a property of the text: it must start with a digit.
	if v.Raw == "" || v.Raw[0] < '0' || v.Raw[0] > '9' {
		return false, fmt.Errorf("version %q cannot be compared with the constraint %q", version, c)
	}
	return v.Satisfies(c), nil
}

// disableSourceVersionFilter exists for the ablation test only: it turns the
// version filter off so a test can prove it is what keeps the wrong entry out.
var disableSourceVersionFilter bool

// sourceVersionsRE is the grammar artifact's Ver.Satisfies reads, which is the
// one dependency constraints use: alternatives joined by `||`, each a
// comparator (`^ ~ = >= <= > <` or none) with a version, optionally followed by
// further `<`/`>` comparators (">=2.12<3"), or `*`. It must stay the schema's
// `sourceVersions` pattern.
const sourceVersionsRE = `^\s*(\*|(>=|<=|>|<|\^|~|=)?\s*[0-9][0-9A-Za-z]*([._+-][0-9A-Za-z]+)*)(\s*(>=|<=|>|<)\s*[0-9][0-9A-Za-z]*([._+-][0-9A-Za-z]+)*)*(\s*\|\|\s*(\*|(>=|<=|>|<|\^|~|=)?\s*[0-9][0-9A-Za-z]*([._+-][0-9A-Za-z]+)*)(\s*(>=|<=|>|<)\s*[0-9][0-9A-Za-z]*([._+-][0-9A-Za-z]+)*)*)*\s*$`

var sourceVersionsPattern = regexp.MustCompile(sourceVersionsRE)

// checkSourceVersions refuses a `versions:` that is not a constraint of the
// dependency grammar. artifact's Satisfies is lenient (garbage reads as a
// version with no digits), so an unchecked typo would silently select nothing or
// everything.
func checkSourceVersions(v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s: versions must be a string constraint such as \"^2.12\", got %T", RefusalSourcesVersionsInvalid, v)
	}
	if !sourceVersionsPattern.MatchString(s) {
		return "", fmt.Errorf("%s: versions %q is not a version constraint (want e.g. ^2.12, >=2.12<3, =2.11.4, or alternatives joined by ||)", RefusalSourcesVersionsInvalid, s)
	}
	return strings.TrimSpace(s), nil
}

// hex64 is a lowercase SHA-256 in hex, which is the only shape a pinned
// digest may take. A pin that is almost a digest is worse than none: it reads
// as a control and compares against nothing real.
var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// pinnedDigest resolves the recipe's `sha256:` for the version being built.
//
// ⛔⛔ A PIN BELONGS TO A VERSION, NOT TO A URL. The distributable's url
// interpolates {{version.raw}}, so one entry serves every version the recipe
// can resolve, and a single scalar digest would be right for exactly one of
// them and a lie for the rest. Spack pins on `version(…, sha256=)` and Guix
// on the origin of a specific source for the same reason. So the map form —
// version → digest — is the real shape, and the scalar is allowed only as
// the degenerate case of a recipe that resolves one version.
//
// ⛔ AND A RECIPE THAT PINS IS FAIL-CLOSED. If `sha256:` is present and the
// version being built has no entry, the build is REFUSED rather than falling
// back to an unverified fetch. Opting in and then silently skipping the
// versions nobody got round to is how a control becomes decoration; a
// version the author did not pin is a version they have not vouched for.
func pinnedDigest(v any, version string) (string, error) {
	switch d := v.(type) {
	case nil:
		return "", nil
	case string:
		if !hex64.MatchString(d) {
			return "", fmt.Errorf("sha256 %q is not a lowercase hex SHA-256", d)
		}
		return d, nil
	case map[string]any:
		raw, ok := d[version]
		if !ok {
			return "", fmt.Errorf("sha256 is pinned for %s but not for %s, which is "+
				"the version being built — pin it or remove the others",
				strings.Join(sortedKeys(d), ", "), version)
		}
		got := str(raw)
		if !hex64.MatchString(got) {
			return "", fmt.Errorf("sha256 for %s is %q, not a lowercase hex SHA-256", version, got)
		}
		return got, nil
	default:
		return "", fmt.Errorf("sha256 must be a digest or a map of version to digest, got %T", v)
	}
}

// PinnedDigest is pinnedDigest for callers outside the package: `zpkb lint
// --check-newest-pinned` asks the builder's own function whether a version is
// pinned, rather than re-stating its rules.
func PinnedDigest(v any, version string) (string, error) { return pinnedDigest(v, version) }

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ErrChecksumMismatch is returned when a downloaded archive does not match the
// digest its recipe's `sha:` URL declares.
var ErrChecksumMismatch = errors.New("build: source checksum mismatch")

// verifyChecksum compares what arrived against what the upstream declares.
//
// It is silent about a source with no `sha:` — 1857 of 1858 recipes are that
// case today and failing them would ship nothing — and about a git checkout,
// which has a commit rather than a hash of bytes.
//
// A checksum file that cannot be FETCHED is a different matter from one that
// disagrees, and is treated as a build failure too: "the upstream's checksum
// was unavailable, so we built anyway" is exactly the reasoning that leaves a
// verification permanently disarmed.
// declarePin hands the recipe's pinned sha256 of src, if any, to the fetcher
// before the fetch, so a GNU mirror may be used for it (see Runner.DeclarePin).
func (r *Runner) declarePin(src source) {
	if r.DeclarePin != nil && src.sha256 != "" && !src.git {
		r.DeclarePin(src.url, src.sha256)
	}
}

func (r *Runner) verifyChecksum(src source, got string) error {
	// ⛔ THE PINNED DIGEST IS CHECKED FIRST, AND IT IS THE STRONGER CONTROL.
	// `sha:` names a .sha256 served by the same host as the archive, so it
	// catches corruption and not substitution; fetch.Pin is trust on first
	// use and by construction cannot refuse a FIRST fetch — it records it.
	// Only a digest written into the recipe by whoever read the release
	// covers that case, and it needs no network to do it.
	if src.sha256 != "" {
		if src.git {
			return fmt.Errorf("%w: %s pins a sha256 and is a git checkout — a commit "+
				"is not a hash of bytes, so the pin can never be checked",
				ErrChecksumMismatch, src.url)
		}
		if !strings.EqualFold(src.sha256, got) {
			return fmt.Errorf("%w: %s\n  pinned by the recipe: %s\n  actually arrived: %s",
				ErrChecksumMismatch, src.url, src.sha256, got)
		}
		logf("source digest matches the recipe's pin")
	}
	if src.sha == "" || src.git || r.FetchSHA == nil {
		return nil
	}
	if r.Offline {
		// An offline run never reaches the network, and the `sha:` file lives
		// there. The bytes it holds were checked against that file when the
		// lock was written (`zpkb lock -sources`) and again against the lock.
		logf("offline: not fetching %s", src.sha)
		return nil
	}
	want, err := r.FetchSHA(src.sha, src.url)
	if err != nil {
		return err
	}
	if !strings.EqualFold(want, got) {
		return fmt.Errorf("%w: %s\n  declared by %s: %s\n  actually arrived: %s",
			ErrChecksumMismatch, src.url, src.sha, want, got)
	}
	logf("source checksum verified against %s", src.sha)
	return nil
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// copyPropsTree recursively copies src into dst, preserving each file's
// permission bits (patches ship 0644, helper scripts may be executable). Every
// filesystem call goes through an os seam so all error branches are testable.
func copyPropsTree(src, dst string) error {
	info, err := osStat(src)
	if err != nil {
		return err
	}
	if err := osMkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := osReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		sp, dp := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyPropsTree(sp, dp); err != nil {
				return err
			}
			continue
		}
		fi, err := osStat(sp)
		if err != nil {
			return err
		}
		data, err := osReadFile(sp)
		if err != nil {
			return err
		}
		if err := osWriteFile(dp, data, fi.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

// buildDirListing says what the build directory holds, when the failure is a
// step that could not find a file in it.
//
// `run: fork/exec …/build/configure: no such file or directory` is the whole
// of what four gen1 packages reported, and it is not enough to act on: the
// script ran, the `cd` into the directory succeeded, and the one thing the
// message asserts — that `configure` is not there — is the thing a reader
// most wants corroborated. Two very different stories fit it. The directory
// is empty, so the source never landed; or the source landed and `configure`
// sits one level down, which is a strip-components fault. Nothing in the log
// separated them, and the class stayed open for a day.
//
// So the error carries the answer. An empty directory says so in those words,
// because "0 entries" is the single most informative thing this can report.
//
// Attached only when the error mentions a path under the build directory. A
// compiler error or a failing test has nothing to do with this listing, and a
// diagnostic that prints for every failure is one readers learn to skip.
func buildDirListing(dir string, cause error) string {
	if dir == "" || cause == nil || !strings.Contains(cause.Error(), dir) {
		return ""
	}
	ents, err := osReadDir(dir)
	if err != nil {
		return fmt.Sprintf("\n  (%s could not be read: %v)", dir, err)
	}
	if len(ents) == 0 {
		return fmt.Sprintf("\n  %s is EMPTY — the source never landed there", dir)
	}
	// Answer the question the error asked, instead of leaving it to a reader
	// with a truncated alphabetical list. The first version printed twelve
	// names and `configure` sorts after every capital letter in ASCII, so for
	// gnu.org/bash it fell into "… and 115 more" and the one thing worth
	// knowing was the one thing not shown.
	if named := missingName(cause, dir); named != "" {
		if fi, err := osStat(filepath.Join(dir, named)); err == nil {
			return fmt.Sprintf("\n  but %s IS there (%s, %d bytes) — so the exec failed for another reason: "+
				"an interpreter its #! names, or an ELF whose loader is absent",
				named, fi.Mode(), fi.Size())
		}
	}
	const show = 12
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
		if len(names) == show {
			break
		}
	}
	more := ""
	if len(ents) > show {
		more = fmt.Sprintf(" … and %d more", len(ents)-show)
	}
	return fmt.Sprintf("\n  %s holds %s: %s%s", dir,
		plural(len(ents), "entry", "entries"), strings.Join(names, " "), more)
}

// countEntries is how many things a fetch put in the build directory, or -1
// when the directory cannot be read.
//
// -1 rather than 0: a directory that cannot be read and one that is empty are
// different facts, and the whole point of this line is to tell them apart.
func countEntries(dir string) int {
	ents, err := osReadDir(dir)
	if err != nil {
		return -1
	}
	return len(ents)
}

// plural renders a count with the right noun, and says so when the count
// could not be taken at all.
func plural(n int, one, many string) string {
	switch {
	case n < 0:
		return "an unreadable number of " + many
	case n == 1:
		return "1 " + one
	default:
		return fmt.Sprintf("%d %s", n, many)
	}
}

// missingName is the file an exec failure named, when it names one inside
// dir. "fork/exec <dir>/configure: no such file or directory" yields
// "configure".
//
// Only a direct child: a deeper path is a different question, and guessing
// at one would put a wrong answer in an error message.
func missingName(cause error, dir string) string {
	msg := cause.Error()
	i := strings.Index(msg, dir+string(filepath.Separator))
	if i < 0 {
		return ""
	}
	rest := msg[i+len(dir)+1:]
	if j := strings.IndexAny(rest, ": \t\n"); j >= 0 {
		rest = rest[:j]
	}
	if rest == "" || strings.Contains(rest, string(filepath.Separator)) {
		return ""
	}
	return rest
}
