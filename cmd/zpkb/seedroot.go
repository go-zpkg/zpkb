package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
)

// seedTarget is one installed artifact: <project>/v<version> under a root, the
// layout zpkb builds and zpkx installs (project names carry slashes).
type seedTarget struct {
	path             string
	project, version string
}

// isVersionDir says a directory name is the v<version> of an install: a v, then
// dot-separated components that each start with a digit, up to the first "-"
// (v16.2.0-h<hash>, v2.44.0, v12.0). A project segment such as v8.dev does not
// fit; one such as the v2 of pcre.org/v2 does, and seedTargets tells it apart
// by what it holds.
func isVersionDir(name string) bool {
	if len(name) < 2 || name[0] != 'v' {
		return false
	}
	ver, _, _ := strings.Cut(name[1:], "-")
	for _, c := range strings.Split(ver, ".") {
		if c == "" || c[0] < '0' || c[0] > '9' {
			return false
		}
	}
	return true
}

// holdsVersionDir says p has a version-named directory directly inside it: then
// p is a project segment (pcre.org/v2 holds v10.44-h…), not an install.
func holdsVersionDir(p string) (bool, error) {
	es, err := os.ReadDir(p)
	if err != nil {
		return false, err
	}
	for _, e := range es {
		if e.IsDir() && isVersionDir(e.Name()) {
			return true, nil
		}
	}
	return false, nil
}

// seedTargets lists every <project>/v<version> under root: the FIRST
// version-named directory of a chain that does not itself hold one, and nothing
// inside it. An installed tree has directories of its own, and one of them may
// be named like a version: the deepest-wins rule this replaced took
// gnu.org/gcc/libstdcxx/v16.2.0-h…/share/gcc-16.2.0/python/libstdcxx/v6 for an
// install of the project "…/python/libstdcxx" (go-zpkg/packages run
// 47422979503). An empty answer is an error: a batch check that finds nothing to
// check would pass for the wrong reason, and "no artifact was installed" is not
// "every artifact was seed-built".
func seedTargets(root string) ([]seedTarget, error) {
	root = filepath.Clean(root)
	var out []seedTarget
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || p == root || !isVersionDir(d.Name()) {
			return nil
		}
		parent := strings.Trim(strings.TrimPrefix(filepath.Dir(p), root), string(filepath.Separator))
		if parent == "" {
			return nil // directly under the root: a project, not a version
		}
		project, err := holdsVersionDir(p)
		if err != nil {
			return err
		}
		if project {
			return nil
		}
		out = append(out, seedTarget{path: p, project: filepath.ToSlash(parent), version: d.Name()[1:]})
		return filepath.SkipDir
	})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", root, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no <project>/v<version> directory under %s: nothing to verify, and that is not a pass", root)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// seedPrefix reads a target's seed marker; a seam for the tests.
var seedPrefix = artifact.IsSeedPrefix

// verifySeededRoot is `origin --seeded --root`: every artifact under root must
// carry a verified seed claim. One refusal fails the whole, and every refusal
// is listed, so a pass-2 run names all that are wrong at once.
//
// ⛔ A prefix that carries the seed marker is a SEED artifact staged into the
// build environment (the pass-1 seed glibc, zpkb#590): it was not built by pass
// 1 and is not in its registry, so asking the registry about it refused it
// (run 47422979503). It is accepted only when a verified pass-1 provenance of
// another artifact under the same root names it as a seed material, with the
// digest its marker records; nothing else vouches for it.
func verifySeededRoot(dist, root, osn, arch, want string, stderr io.Writer) int {
	ts, err := seedTargets(root)
	if err != nil {
		fmt.Fprintln(stderr, "origin:", err)
		return 1
	}
	var errs []error
	fail := func(t seedTarget, err error) {
		errs = append(errs, fmt.Errorf("%s %s (%s/%s): %v", t.project, t.version, osn, arch, err))
	}
	type marked struct {
		t      seedTarget
		digest string
	}
	var seeds []marked
	materials := map[string]bool{} // project + "@" + hex digest
	for _, t := range ts {
		d, seeded, err := seedPrefix(t.path)
		if err != nil {
			fail(t, fmt.Errorf("its seed marker cannot be read: %w", err))
			continue
		}
		if seeded {
			seeds = append(seeds, marked{t, strings.TrimPrefix(d, "sha256:")})
			continue
		}
		_, digest, prov, err := seedProvenance(dist, t.project, t.version, osn, arch, want)
		if err == nil {
			// ⛔ The directory NAME is a claim the installer made; the signed
			// digest is about a tarball. Compare the installed BYTES to it.
			err = installedBytes(dist, t, osn, arch, digest)
		}
		if err != nil {
			fail(t, err)
			continue
		}
		mats, err := parseSeedMaterials(prov)
		if err != nil {
			fail(t, err)
			continue
		}
		for _, m := range mats {
			materials[m.Project+"@"+m.Digest] = true
		}
	}
	for _, s := range seeds {
		if s.digest == "" || !materials[s.t.project+"@"+s.digest] {
			fail(s.t, fmt.Errorf("a seed-marked prefix (digest %q) that no verified pass-1 provenance under this root names as a seed material", s.digest))
		}
	}
	if err := errors.Join(errs...); err != nil {
		fmt.Fprintf(stderr, "origin: %d of %d artifacts are not verifiably seed-built:\n%v\n", len(errs), len(ts), err)
		return 1
	}
	return 0
}
