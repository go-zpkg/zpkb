package main

import (
	"fmt"
	"os"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// sourceDownload is a seam: lock-time digesting downloads every source, which
// a test cannot let run free.
var sourceDownload = fetch.Download

// sourceDigestOf downloads url and returns the sha256 of what arrived. The
// bytes are not kept: `zpkb sources` stores them, by digest, outside the sandbox.
func sourceDigestOf(url string) (string, error) {
	path, digest, err := sourceDownload(url)
	if err != nil {
		return "", err
	}
	os.Remove(path)
	return digest, nil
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
	digest := func(url string) (string, error) {
		if d, ok := seen[url]; ok {
			return d, nil
		}
		d, err := sourceDigestOf(url)
		if err == nil {
			seen[url] = d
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
				d, err := digest(u.URL)
				switch {
				case err == nil:
					lk.Sources = append(lk.Sources, sourcelock.Source{Project: p.Project, SHA256: d, URL: u.URL})
					mirrorDone = mirrorDone || u.Mirror
				case u.Mirror:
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
