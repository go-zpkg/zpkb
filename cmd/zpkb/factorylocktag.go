package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/versions"
)

// checkPinsHaveTags is the pre-flight of a registry-only run: an exact pin
// ("=X") with no tag recorded for that version in the lock is refused BEFORE
// anything builds, naming the first such project in sorted order. Without it
// the refusal would surface per recipe, mid-run, recorded in failures.txt while
// the run exits 0.
func checkPinsHaveTags(pins map[string]string, tags map[string]build.LockedTag) error {
	projects := make([]string, 0, len(pins))
	for p := range pins {
		projects = append(projects, p)
	}
	sort.Strings(projects)
	for _, p := range projects {
		ver, exact := strings.CutPrefix(pins[p], "=")
		if !exact {
			continue
		}
		if lt, ok := tags[p]; !ok || lt.Version != ver || lt.Tag == "" {
			return build.PinWithoutTag(p, ver)
		}
	}
	return nil
}

// checkLockTagsMatch is the other half of the pre-flight: every exact pin of the
// run whose lock entry carries a tag for that version is judged against the
// recipe's own `versions:` rules NOW, so a wrong pin refuses the run before
// anything builds (a bootstrap pass must fail on it, not record it per recipe).
// A recipe that cannot be loaded here is left to the plan, which reports it.
func checkLockTagsMatch(list []string, pins map[string]string, tags map[string]build.LockedTag,
	load func(proj string) (*pantry.Recipe, error)) error {
	for _, p := range list {
		ver, exact := strings.CutPrefix(pins[p], "=")
		lt, ok := tags[p]
		if !exact || !ok || lt.Version != ver || lt.Tag == "" {
			continue
		}
		rec, err := load(p)
		if err != nil || rec == nil {
			continue
		}
		match, err := versions.TagMatchesVersion(rec.Versions, lt.Tag, ver)
		if err != nil {
			return fmt.Errorf("%s: %s: reading the recipe's strip rules: %w", build.RefusalLockTagMismatch, p, err)
		}
		if !match {
			return build.TagMismatch(p, ver, lt.Tag)
		}
	}
	return nil
}

// isLockRefusal reports whether err is a refusal of the lock's pins (a wrong or
// missing tag), which fails the run whatever its --strict setting.
func isLockRefusal(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, build.RefusalLockTagMismatch+": ") || strings.Contains(m, build.RefusalPinWithoutTag+": ")
}

// RefusalOfflineUnpinned is the stable code of a registry-only run that would
// have to resolve a project it holds no exact pin for.
const RefusalOfflineUnpinned = "OFFLINE-UNPINNED"

// checkOfflineList refuses, before any network call, the first project of the
// run (requested or closure) that a registry-only run could only resolve by
// listing its upstream: one with no exact pin. A pinned one is then judged by
// checkPinsHaveTags.
func checkOfflineList(list []string, pins map[string]string, tags map[string]build.LockedTag) error {
	for _, p := range list {
		if c, ok := pins[p]; !ok || !strings.HasPrefix(c, "=") {
			return fmt.Errorf("%s: %s has no exact pin (project@=X, or a --lock pin) and a registry-only run (--offline) never lists an upstream; see docs/refusal-codes.md", RefusalOfflineUnpinned, p)
		}
	}
	return checkPinsHaveTags(pins, tags)
}

// lockTagsOf reads the version and upstream tag each pin of a lock recorded,
// for build.Runner.LockTags. No lock, no tags: a run that names none is not an
// error. The lock is parsed by readLock, the one reader, so a tag ReadLock
// refuses is refused here too.
func lockTagsOf(lockPath string) (map[string]build.LockedTag, error) {
	if strings.TrimSpace(lockPath) == "" {
		return nil, nil
	}
	d, err := readLock(lockPath)
	if err != nil {
		return nil, err
	}
	out := make(map[string]build.LockedTag, len(d.Pins))
	for _, p := range d.Pins {
		out[p.Project] = build.LockedTag{Version: p.Version, Tag: p.Tag}
	}
	return out, nil
}
