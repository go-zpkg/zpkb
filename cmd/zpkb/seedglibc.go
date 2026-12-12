package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
)

// The seed glibc, staged beside the closure's.
//
// ⛔ WHY IT IS STAGED AT ALL. A second pass reads the first pass's outputs as its
// build environment, and those outputs were built INSIDE the seed: their
// binaries name the SEED glibc's loader as PT_INTERP
// (/zpkg/gnu.org/glibc/v2.44.0-h<seed>/lib/glibc-2.44/ld-linux-x86-64.so.2), a
// path the second pass's registry does not hold. Every stub the builder writes
// for such a binary then dies with "required file not found". Nix has the same
// shape: the bootstrap tools carry the bootstrap loader, and the stage that runs
// them has to have it.
//
// What this does about it, and what it does NOT:
//
//   - the glibc is NAMED by the first pass's own signed provenance, whose seed
//     materials are covered by a signature that claims the pass-1 ledger the
//     caller gave (--pass1-ledger-sha256). It is never "whatever glibc the
//     registry lists", and never the closure's own;
//   - it is installed THROUGH THE SEED PATH (artifact.WithSeedSource), so its
//     signatures are verified against the compiled-in keys and the prefix is
//     marked .zpkg-seeded: a build environment only, refused as a dependency
//     (refuseSeededPrefixes) and as an output (refuseSeedReferences);
//   - the bytes are compared with the digest the provenance names, at the REAL
//     hashed path the first pass's binaries carry;
//   - the closure's glibc stays the one a build LINKS against, recorded in
//     $ZPKG_DIR/.zpkb-build-glibc for the wrapper. The seed's is staged LAST,
//     after the census and the library linking, so nothing that walks the tree
//     to decide what the build links against ever sees it.

// seedMaterial is one dependency of a provenance that carries a digest: a seed
// artifact. Environment dependencies are purls WITHOUT one, and source
// dependencies are archive URIs.
type seedMaterial struct {
	Project string
	Version string
	Digest  string // hex, no "sha256:"
}

// parseSeedMaterials reads the seed artifacts a provenance names.
func parseSeedMaterials(prov []byte) ([]seedMaterial, error) {
	var stmt struct {
		Predicate struct {
			BuildDefinition struct {
				ResolvedDependencies []struct {
					URI    string            `json:"uri"`
					Digest map[string]string `json:"digest"`
				} `json:"resolvedDependencies"`
			} `json:"buildDefinition"`
		} `json:"predicate"`
	}
	if err := json.Unmarshal(prov, &stmt); err != nil {
		return nil, fmt.Errorf("provenance: %w", err)
	}
	var out []seedMaterial
	for _, d := range stmt.Predicate.BuildDefinition.ResolvedDependencies {
		project, version, ok := cutPurl(d.URI)
		if !ok && refusedPurl(d.URI) {
			return nil, fmt.Errorf("provenance: dependency %q is a purl this command refuses to read", d.URI)
		}
		sum := strings.TrimPrefix(d.Digest["sha256"], "sha256:")
		if !ok || sum == "" {
			continue
		}
		out = append(out, seedMaterial{Project: project, Version: version, Digest: sum})
	}
	return out, nil
}

// pickSeedGlibc chooses the seed's glibc among a provenance's seed materials:
// the gnu.org/glibc one that is not the closure's own artifact. Exactly one
// distinct candidate, or a refusal naming them — a choice between two seed
// glibcs would be a guess about which one the stubs were linked against.
func pickSeedGlibc(mats []seedMaterial, closureDigest string) (seedMaterial, error) {
	closureDigest = strings.TrimPrefix(closureDigest, "sha256:")
	seen := map[seedMaterial]bool{}
	var cands []seedMaterial
	for _, m := range mats {
		if m.Project != artifact.GlibcProject || m.Digest == closureDigest || seen[m] {
			continue
		}
		seen[m] = true
		cands = append(cands, m)
	}
	switch len(cands) {
	case 1:
		return cands[0], nil
	case 0:
		return seedMaterial{}, errors.New("the pass-1 provenance names no seed gnu.org/glibc other than the closure's own: there is no seed loader to stage")
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.Version + "@sha256:" + c.Digest
	}
	sort.Strings(names)
	return seedMaterial{}, fmt.Errorf("the pass-1 provenance names %d seed gnu.org/glibc artifacts (%s): refusing to pick one", len(cands), strings.Join(names, ", "))
}

// normalizePass1Ledger accepts sha256:<hex> or <hex> and returns the 64 lowercase
// hex characters, or "" for "". Anything else is refused: this value selects
// which signed claim the seed's glibc is read from.
func normalizePass1Ledger(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	h := strings.TrimPrefix(s, "sha256:")
	if len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" {
		return "", fmt.Errorf("--pass1-ledger-sha256 %q is not sha256:<64 lowercase hex characters>", s)
	}
	return h, nil
}

// Seams: the registry and the seed installer are the network.
var (
	withSeedSource  = artifact.WithSeedSource
	pickSeedVersion = artifact.PickVersionForAll
)

// buildTagOf is the registry tag a closure entry was published under: the
// version, plus the build hash when the closure knows it.
func buildTagOf(v artifact.Ver) string {
	if v.Variant != "" {
		return v.Raw + "-h" + v.Variant
	}
	return v.Raw
}

// stageSeedGlibc stages the seed's glibc into zpkgDir and records the
// closure's. It does nothing without a pass-1 ledger. See the comment at the top
// of the file for the whole contract.
func stageSeedGlibc(o stageOptions, zpkgDir string, closure []artifact.Resolved) (string, error) {
	if o.Pass1Ledger == "" {
		return "", nil
	}
	var cg *artifact.Resolved
	for i := range closure {
		if closure[i].Project == artifact.GlibcProject {
			cg = &closure[i]
		}
	}
	if cg == nil {
		return "", fmt.Errorf("--pass1-ledger-sha256 stages the seed's glibc beside the closure's, and the closure has no %s", artifact.GlibcProject)
	}
	srcs := artifact.SplitDistList(o.Dist)
	if len(srcs) == 0 {
		return "", errors.New("--pass1-ledger-sha256 needs a registry to read the pass-1 provenance from (--dist or $ZPKG_DIST)")
	}
	closureDigest, prov, failures := pass1Provenance(o, srcs, cg)
	if err := errors.Join(failures...); err != nil {
		return "", fmt.Errorf("the closure's %s %s is not vouched for as built from the pass-1 seed by any of %d registries: %w", artifact.GlibcProject, cg.Version.Raw, len(srcs), err)
	}
	mats, err := parseSeedMaterials(prov)
	if err != nil {
		return "", err
	}
	m, err := pickSeedGlibc(mats, closureDigest)
	if err != nil {
		return "", err
	}

	// The closure's glibc, found BEFORE the seed's goes in: with two builds of
	// one version on disk the question has no answer afterwards.
	closurePrefix := artifact.StorePrefix(zpkgDir, artifact.GlibcProject, cg.Version)
	if _, seeded, err := artifact.IsSeedPrefix(closurePrefix); err != nil {
		return "", err
	} else if seeded {
		return "", fmt.Errorf("the closure's glibc %s carries the seed marker: the closure is not the pass-1 output it must be", closurePrefix)
	}
	if st, err := os.Stat(closurePrefix); err != nil || !st.IsDir() {
		return "", fmt.Errorf("the closure's glibc is not at %s", closurePrefix)
	}

	scratch, err := os.MkdirTemp(filepath.Dir(filepath.Clean(o.Root)), ".seed-glibc-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	setSeedLedger(filepath.Join(scratch, "ledger"))
	defer setSeedLedger(seedLedgerPath)

	err = withSeedSource(artifact.SeedRegistry, func() error {
		v, err := pickSeedVersion(artifact.GlibcProject, []string{"=" + m.Version}, o.OS, o.Arch)
		if err != nil {
			return fmt.Errorf("pick the seed glibc %s: %w", m.Version, err)
		}
		_, err = installFor(artifact.Resolved{Project: artifact.GlibcProject, Version: v}, zpkgDir, o.OS, o.Arch)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("install the seed glibc %s (sha256:%s): %w", m.Version, m.Digest, err)
	}

	seedPrefix, err := findSeedPrefix(zpkgDir, m.Digest)
	if err != nil {
		return "", err
	}
	if seedPrefix == closurePrefix {
		return "", fmt.Errorf("the seed glibc resolved to the closure's own prefix %s", closurePrefix)
	}

	rec := filepath.Join(zpkgDir, buildscript.BuildGlibcRecord)
	if err := os.WriteFile(rec, []byte(guestPath(closurePrefix, zpkgDir)+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("record the build glibc: %w", err)
	}
	return seedPrefix, nil
}

// pass1Provenance reads the signed pass-1 provenance of the closure's glibc.
// The ledger the signature claims is compared with o.Pass1Ledger INSIDE
// seedProvenance (its `want`), so it is not read back here.
// $ZPKG_DIST is a LIST (a pass's own destination often leads it, empty); the
// registry holding the pass-1 glibc is whichever entry vouches for it, so each
// is asked in order and the refusals of all are kept.
// It returns the refusal of every registry asked, or none when one vouched.
func pass1Provenance(o stageOptions, srcs []string, cg *artifact.Resolved) (string, []byte, []error) {
	var failures []error
	for _, src := range srcs {
		_, d, p, err := seedProvenance(src, artifact.GlibcProject, buildTagOf(cg.Version), o.OS, o.Arch, o.Pass1Ledger)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", src, err))
			continue
		}
		return d, p, nil
	}
	return "", nil, failures
}

// findSeedPrefix finds, among the glibc prefixes of a store, the one marked as a
// seed install of the artifact with this digest. Its absence after an install is
// the signature of an install that was SKIPPED (a prefix for the version already
// existed), and the answer is a refusal, not a retry.
func findSeedPrefix(zpkgDir, digest string) (string, error) {
	dirs, err := filepath.Glob(filepath.Join(zpkgDir, artifact.GlibcProject, "v*"))
	if err != nil {
		return "", err
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		got, seeded, err := artifact.IsSeedPrefix(d)
		if err != nil {
			return "", err
		}
		if seeded && strings.TrimPrefix(got, "sha256:") == digest {
			return d, nil
		}
	}
	return "", fmt.Errorf("no %s prefix under %s is a seed install of sha256:%s: the install was skipped or fetched other bytes than the pass-1 provenance names (a prefix for the same version may already be staged)", artifact.GlibcProject, zpkgDir, digest)
}
