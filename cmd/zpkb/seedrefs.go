package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/config"
)

// The post-build gate: an output that names a seed path.
//
// Nix's `disallowedRequisites` (derivation attribute, checked after the build
// by the daemon in src/libstore/build/derivation-goal.cc) fails a build whose
// output closure reaches a forbidden store path. This is the same check for the
// one reference that matters here: the seed glibc staged by stageSeedGlibc is a
// build environment, and a binary that records it as its loader (PT_INTERP) or
// its library search path (RUNPATH, RPATH) runs only where the seed is
// installed. Published, it would be a package nothing but a seeded machine can
// start — the failure this whole path was written to fix, moved one pass later.
//
// The forbidden set is every prefix of the store carrying the installer's
// .zpkg-seeded marker, so it needs no list handed over: the marker is written by
// the install that staged the seed, and a prefix nobody marked is not one.

// seedPrefixes returns the prefixes under zpkgDir that carry the seed marker. A
// missing store has none; any other read failure is an error, because "could
// not look" must not read as "nothing is marked".
func seedPrefixes(zpkgDir string) ([]string, error) {
	var out []string
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && depth == 0 {
				return nil
			}
			return err
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if strings.HasPrefix(e.Name(), "v") && depth > 0 {
				if _, marked, err := artifact.IsSeedPrefix(p); err != nil {
					return err
				} else if marked {
					out = append(out, p)
					continue
				}
			}
			// A project is at most three segments (host/org/repo) above its versions.
			if depth < 4 {
				if err := walk(p, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(zpkgDir, 0); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// refuseSeedReferences scans every ELF under install and refuses the first
// whose PT_INTERP, RUNPATH or RPATH is, or lies under, a seed prefix. Both the
// host spelling of a prefix and its guest spelling (/zpkg/...) are forbidden.
func refuseSeedReferences(install, zpkgDir string, prefixes []string) error {
	if len(prefixes) == 0 || install == "" {
		return nil
	}
	forbidden := append([]string(nil), prefixes...)
	for _, p := range prefixes {
		if g := guestPath(p, zpkgDir); g != p {
			forbidden = append(forbidden, g)
		}
	}
	hit := func(path string) string {
		for _, f := range forbidden {
			if path == f || strings.HasPrefix(path, f+"/") {
				return f
			}
		}
		return ""
	}
	var problems []string
	err := filepath.WalkDir(install, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(install, p)
		// A file that is not an ELF yields "" and no lists, which name nothing: the
		// errors are the reader's way of saying so, not a verdict to act on.
		interp, _ := artifact.ELFInterp(p)
		if f := hit(interp); f != "" {
			problems = append(problems, fmt.Sprintf("  %s: PT_INTERP %s is under the seed prefix %s", rel, interp, f))
		}
		runpath, rpath, _ := artifact.ELFRunpath(p)
		for _, e := range []struct {
			kind string
			list []string
		}{{"RUNPATH", runpath}, {"RPATH", rpath}} {
			for _, value := range e.list {
				// A value is a colon-separated list, and ELFRunpath hands it back
				// unsplit: one entry under the seed hides behind the others.
				for _, entry := range strings.Split(value, ":") {
					if f := hit(entry); f != "" {
						problems = append(problems, fmt.Sprintf("  %s: %s %s is under the seed prefix %s", rel, e.kind, entry, f))
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan %s for seed references: %w", install, err)
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("the output names a seed path, so it would run only where the seed is installed (never publish it):\n%s", strings.Join(problems, "\n"))
}

// refuseSeedRefs is the factory's use of refuseSeedReferences. A seeded pass
// (--seed-ledger) is the one whose outputs are EXPECTED to be built inside the
// seed, so it is not gated here; its outputs are never promotable anyway.
func (f *factory) refuseSeedRefs(install string) error {
	if f.seeded {
		return nil
	}
	// Read per build, not cached on the factory: the parallel runner copies the
	// factory by value, and the store is a few directories deep.
	prefixes, err := seedPrefixes(config.ZpkgDir())
	if err != nil {
		return fmt.Errorf("cannot tell which prefixes of %s are seeds: %w", config.ZpkgDir(), err)
	}
	return refuseSeedReferences(install, config.ZpkgDir(), prefixes)
}
