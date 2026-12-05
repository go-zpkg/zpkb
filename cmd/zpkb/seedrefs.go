package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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
	// hit compares a CLEANED path (`//`, `.` and `..` do not hide a prefix); origin,
	// when not empty, is the directory $ORIGIN stands for.
	hit := func(path, origin string) string {
		// An empty path cleans to "." and is under nothing.
		if origin != "" {
			path = strings.ReplaceAll(strings.ReplaceAll(path, "${ORIGIN}", origin), "$ORIGIN", origin)
		}
		path = filepath.Clean(path)
		for _, f := range forbidden {
			if path == f || strings.HasPrefix(path, f+"/") {
				return f
			}
		}
		return ""
	}
	var problems []stageRefusal
	add := func(rel, f, detail string) {
		problems = append(problems, stageRefusal{Code: codeSeedReference, File: rel, Expected: "no path under the seed prefix " + f, Detail: detail})
	}
	err := filepath.WalkDir(install, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(install, p)
		// A symlink is not followed (its target is somebody else's file), but WHERE
		// it points is a reference of this output.
		if d.Type()&fs.ModeSymlink != 0 {
			target, lerr := readlink(p)
			if lerr != nil {
				return lerr
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			if f := hit(target, ""); f != "" {
				add(rel, f, fmt.Sprintf("symlink to %s is under the seed prefix %s", target, f))
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		// A file that is not an ELF yields "" and no lists, which name nothing: the
		// errors are the reader's way of saying so, not a verdict to act on.
		interp, _ := artifact.ELFInterp(p)
		if f := hit(interp, ""); f != "" {
			add(rel, f, fmt.Sprintf("PT_INTERP %s is under the seed prefix %s", interp, f))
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
					if f := hit(entry, filepath.Dir(p)); f != "" {
						add(rel, f, fmt.Sprintf("%s %s is under the seed prefix %s", e.kind, entry, f))
					}
				}
			}
		}
		// A file that is not an ELF (libtool, .la, .pc, Config.pm, scripts) names a
		// seed path as plain text, and what reads it later is a build, not a loader.
		if f, terr := textNamesSeed(p, forbidden); terr != nil {
			return terr
		} else if f != "" {
			add(rel, f, fmt.Sprintf("the text names the seed prefix %s", f))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan %s for seed references: %w", install, err)
	}
	if len(problems) == 0 {
		return nil
	}
	return refuse("the output names a seed path, so it would run only where the seed is installed (never publish it):", problems...)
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

// readlink is the seam that lets a test make a link unreadable between the walk
// seeing it and the gate reading it.
var readlink = os.Readlink

// textScanLimit bounds what is read of one file to look for a seed path. A file
// larger than this is read in its first textScanLimit bytes only; the output of a
// build is not an adversary, and a path that sits past 8 MiB of a text file is
// not how a libtool archive or a pkg-config file names its prefix.
const textScanLimit = 8 << 20

// textNamesSeed reports the first forbidden path that appears in a file that is
// not an ELF. An ELF is judged by its headers (interp, RUNPATH, RPATH), where a
// byte match would blame a compiler for the search directory it was told about.
func textNamesSeed(path string, forbidden []string) (string, error) {
	var buf []byte
	f, err := os.Open(path)
	if err == nil {
		defer f.Close()
		buf, err = io.ReadAll(io.LimitReader(f, textScanLimit))
	}
	if err != nil {
		return "", err
	}
	if bytes.HasPrefix(buf, []byte("\x7fELF")) {
		return "", nil
	}
	for _, p := range forbidden {
		needle := []byte(p)
		for off := 0; ; {
			i := bytes.Index(buf[off:], needle)
			if i < 0 {
				break
			}
			end := off + i + len(needle)
			// "…/v2.44.0-hseed" followed by a name character is another prefix.
			if end >= len(buf) || !isNameByte(buf[end]) {
				return p, nil
			}
			off = end
		}
	}
	return "", nil
}

func isNameByte(b byte) bool {
	return b == '.' || b == '_' || b == '-' || b == '+' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
