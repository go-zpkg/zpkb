package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/go-zpkg/zpkb/build"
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
