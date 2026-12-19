package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// sourceDownload is a seam: lock-time digesting downloads every source, which
// a test cannot let run free.
var sourceDownload = fetch.DownloadChecked

// sourceDeclarePin is a seam over the fetcher's pin table.
var sourceDeclarePin = fetch.DeclarePin

// downloadPinned downloads url after telling the fetcher the sha256 it is known
// by: the recipe's pin at lock time, the lock's digest in `zpkb sources`. The
// fetcher needs it BEFORE the download: a GNU source read from a mirror is
// accepted on that digest, and without one it is accepted only on the signature
// of a declared signer. An empty pin clears any earlier one, so a recipe that
// pins nothing never inherits the pin of another.
func downloadPinned(url, pin string) (path, digest string, err error) {
	sourceDeclarePin(url, pin)
	return sourceDownload(url)
}

// sourceDigestOf downloads url, pinned to pin when it is not empty, and returns
// the sha256 of what arrived. The bytes are not kept: `zpkb sources` stores
// them, by digest, outside the sandbox.
func sourceDigestOf(url, pin string) (string, error) {
	path, digest, err := downloadPinned(url, pin)
	if err != nil {
		return "", err
	}
	os.Remove(path)
	return digest, nil
}

// sourceDeclaredSHA is a seam for the `sha:` checksum fetch a lock-time check makes.
var sourceDeclaredSHA = fetch.DeclaredSHA256

// checkDeclared holds the digest of u to what its recipe declares. An offline
// build verifies nothing against the network (the lock digest is what it
// trusts), so the recipe's pin and `sha:` checksum are checked HERE, once, with
// the network: a lock must not bless bytes the recipe itself would refuse.
func checkDeclared(u build.SourceURL, digest string) error {
	if u.SHA256 != "" && !strings.EqualFold(u.SHA256, digest) {
		return fmt.Errorf("%w: %s\n  pinned by the recipe: %s\n  actually arrived: %s",
			build.ErrChecksumMismatch, u.URL, u.SHA256, digest)
	}
	if u.SHA != "" {
		want, err := sourceDeclaredSHA(u.SHA, u.URL)
		if err != nil {
			return err
		}
		if !strings.EqualFold(want, digest) {
			return fmt.Errorf("%w: %s\n  declared by %s: %s\n  actually arrived: %s",
				build.ErrChecksumMismatch, u.URL, u.SHA, want, digest)
		}
	}
	return nil
}

// lockSources records, for every pin, the sha256 of each source its build
// would fetch (see package sourcelock for what the record is for).
//
// Candidates of a list-form distributable are mirrors of one source, so the
// FIRST that answers is recorded; every other source is fetched in full by
// the build, so each must answer here. A source that cannot be digested is an
// error and no sidecar is written: a lock that claims to be replayable
// offline with a source missing from it would fail later, inside a sandbox.
func lockSources(set *logical.Set, overlayDir, pantryDir, osn, arch string, pins []lockedPin) (sourcelock.Lock, error) {
	lk := sourcelock.Lock{Git: map[string][]string{}, None: map[string]bool{}}
	seen := map[string]string{}
	digest := func(u build.SourceURL) (string, error) {
		if d, ok := seen[u.URL]; ok {
			return d, nil
		}
		d, err := sourceDigestOf(u.URL, u.SHA256)
		if err == nil {
			seen[u.URL] = d
		}
		return d, err
	}
	for _, p := range pins {
		r, _, err := recipeLoader(set, overlayDir, pantryDir, p.Project)
		if err != nil || r == nil {
			return lk, fmt.Errorf("sources: %s: no recipe: %v", p.Project, err)
		}
		urls, err := build.RecipeSourceURLs(r, p.Version, p.Tag, osn, arch)
		if err != nil {
			return lk, fmt.Errorf("sources: %s@%s: %w", p.Project, p.Version, err)
		}
		if len(urls) == 0 {
			lk.None[p.Project] = true
			continue
		}
		var mirrorErr error
		var mirrorGit []string
		mirrorDone := false
		for _, u := range urls {
			switch {
			case u.Git && u.Mirror:
				mirrorGit = append(mirrorGit, u.URL)
			case u.Git:
				lk.Git[p.Project] = append(lk.Git[p.Project], u.URL)
			case u.Mirror && mirrorDone:
				// An earlier mirror answered; this one stands in for it.
			default:
				d, err := digest(u)
				if err == nil {
					err = checkDeclared(u, d)
				}
				switch {
				case err == nil:
					lk.Sources = append(lk.Sources, sourcelock.Source{Project: p.Project, SHA256: d, URL: u.URL})
					mirrorDone = mirrorDone || u.Mirror
				case u.Mirror && !errors.Is(err, fetch.ErrGNUSigUnverified) && !errors.Is(err, fetch.ErrGNUSignerUnpinned) && !errors.Is(err, fetch.ErrMirrorDigestMismatch):
					// A refusal of the SOURCE's authenticity is not an outage: the next
					// mirror must not be tried in its place.
					mirrorErr = err
				default:
					return lk, fmt.Errorf("sources: %s@%s: %s: %w", p.Project, p.Version, u.URL, err)
				}
			}
		}
		if !mirrorDone && mirrorErr != nil && len(mirrorGit) == 0 {
			return lk, fmt.Errorf("sources: %s@%s: no mirror answered: %w", p.Project, p.Version, mirrorErr)
		}
		if !mirrorDone {
			lk.Git[p.Project] = append(lk.Git[p.Project], mirrorGit...)
		}
	}
	return lk, nil
}
