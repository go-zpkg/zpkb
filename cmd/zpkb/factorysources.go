package main

import (
	"fmt"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// checkOfflineSources is the pre-flight of an offline run with a source store:
// every project of the run must have its sources in the store, or the run is
// refused BEFORE anything builds, naming the first hole. Without it the same
// hole surfaces per recipe, mid-run, recorded in failures.txt while the run
// exits 0.
//
// Four holes are refused: a project the source lock says nothing about (it was
// locked without that pin), a project with a git source (a checkout has no
// archive digest, so nothing can serve it offline), a source whose file the
// store does not hold (OFFLINE-SOURCE-MISSING), and one whose file does not
// hash to its name (SOURCE-DIGEST-MISMATCH).
//
// derive, when it answers for a project, lists the sources the recipe would
// fetch TODAY (at the locked version and tag). The lock's own record is not
// trusted to be complete: every archive the recipe needs must be in it, a git
// source that is not a mirror of an archive is refused, and a mirror group
// needs at least one archive in the lock. derive may be nil, or answer nil for
// a project it cannot read, and the lock's record alone is then used.
func checkOfflineSources(list []string, lk sourcelock.Lock, dir string, derive func(project string) ([]build.SourceURL, error)) error {
	bySource := map[string][]sourcelock.Source{}
	for _, s := range lk.Sources {
		bySource[s.Project] = append(bySource[s.Project], s)
	}
	for _, p := range list {
		if !lk.Knows(p) {
			return fmt.Errorf("%w: %s is not in the source lock (lock it again with `zpkb lock -sources`), and an offline run never downloads", fetch.ErrOfflineSourceMissing, p)
		}
		if len(lk.Git[p]) > 0 {
			return fmt.Errorf("%w: %s builds from a git checkout (%s), which has no archive digest and cannot be served offline", fetch.ErrOfflineSourceMissing, p, lk.Git[p][0])
		}
		if derive != nil {
			urls, err := derive(p)
			if err != nil {
				return fmt.Errorf("%w: %s: cannot list its sources: %v", fetch.ErrOfflineSourceMissing, p, err)
			}
			locked := map[string]bool{}
			for _, s := range bySource[p] {
				locked[s.URL] = true
			}
			mirrorCovered, mirrorSeen := false, false
			for _, u := range urls {
				switch {
				case u.Mirror:
					mirrorSeen = true
					mirrorCovered = mirrorCovered || (!u.Git && locked[u.URL])
				case u.Git:
					return fmt.Errorf("%w: %s builds from a git checkout (%s), which has no archive digest and cannot be served offline", fetch.ErrOfflineSourceMissing, p, u.URL)
				case !locked[u.URL]:
					return fmt.Errorf("%w: %s needs %s, which the source lock does not record (lock it again with `zpkb lock -sources`)", fetch.ErrOfflineSourceMissing, p, u.URL)
				}
			}
			if mirrorSeen && !mirrorCovered {
				return fmt.Errorf("%w: %s has no archive mirror in the source lock (lock it again with `zpkb lock -sources`), and a git mirror is never used offline", fetch.ErrOfflineSourceMissing, p)
			}
		}
		for _, s := range bySource[p] {
			ok, err := fetch.VerifyStored(dir, s.SHA256)
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			if !ok {
				return fmt.Errorf("%w: %s needs %s (%s), which %s does not hold — run `zpkb sources` on a host with network", fetch.ErrOfflineSourceMissing, p, s.SHA256, s.URL, dir)
			}
		}
	}
	return nil
}

// installLocalSources reads the source lock beside lockPath and points fetch at
// the store in dir. Strictness (never download, refuse a miss) applies only
// with offline: a run that may use the network keeps its old behaviour, and
// the store is then an accelerator whose bytes are still checked.
func installLocalSources(lockPath, dir string, offline bool) (sourcelock.Lock, error) {
	lk, err := sourcelock.ReadFor(lockPath)
	if err != nil {
		return lk, err
	}
	fetch.Local = &fetch.LocalSources{Dir: dir, Expect: lk.Expect(), Offline: offline}
	return lk, nil
}
