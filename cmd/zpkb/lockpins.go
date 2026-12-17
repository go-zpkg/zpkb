package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
)

// pinEntry is one `distributable` or `sources` entry that carries a sha256.
type pinEntry struct {
	label string
	sha   any
	// versions is the entry's `versions` constraint: an entry that does not hold
	// for a version is not judged against its pins.
	versions any
}

// pinEntries reads every entry of a recipe that pins a sha256: `distributable`
// (a map, or a list of maps) and each `sources:` entry, the places a
// version-keyed digest lives (#424 / v0.92.0).
func pinEntries(dist, sources any) []pinEntry {
	var pins []pinEntry
	// `versions` is honoured on a `sources:` entry only: that is the one place the
	// builder reads it (build.extraSourcesOf). sourcesOf/oneSource never look at
	// it on a distributable, so there it filters nothing and must not here
	// either (go-zpkg/zpkb#626 review).
	addEntry := func(label string, e any, honourVersions bool) {
		if m, ok := e.(map[string]any); ok && m["sha256"] != nil {
			var vs any
			if honourVersions {
				vs = m["versions"]
			}
			pins = append(pins, pinEntry{label, m["sha256"], vs})
		}
	}
	if lst, ok := dist.([]any); ok {
		for i, e := range lst {
			addEntry(fmt.Sprintf("distributable[%d]", i), e, false)
		}
	} else {
		addEntry("distributable", dist, false)
	}
	if lst, ok := sources.([]any); ok {
		for i, e := range lst {
			addEntry(fmt.Sprintf("sources[%d]", i), e, true)
		}
	}
	return pins
}

// pinRefusal is why the BUILD would refuse version of a recipe, or nil. The
// judge is build.PinnedDigest, the one function the builder calls, never a copy
// of its rule: a lock that pins a version the build refuses is a lock that
// fails after the solver said yes (go-zpkg/packages seed-pass2.lock.hcl:
// cmake 3.28.6, python 3.11.18 and zlib 1.3.1 chosen, pinned only at 4.5.x,
// 3.15.x and 1.4). A recipe with no sha256 pins nothing and refuses nothing.
func pinRefusal(pins []pinEntry, version string) error {
	for _, p := range pins {
		holds, err := build.VersionConstraintHolds(p.versions, version)
		if err != nil {
			return fmt.Errorf("%s: %w", p.label, err)
		}
		if !holds {
			continue
		}
		if _, err := build.PinnedDigest(p.sha, version); err != nil {
			return fmt.Errorf("%s: %w", p.label, err)
		}
	}
	return nil
}

// pinnedVersions lists the versions the map-form pins name, sorted, for the
// message that says what a recipe DOES pin.
func pinnedVersions(pins []pinEntry) []string {
	set := map[string]bool{}
	for _, p := range pins {
		if m, ok := p.sha.(map[string]any); ok {
			for v := range m {
				set[v] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// recipePinRefusal is pinRefusal for a loaded recipe.
func recipePinRefusal(r *pantry.Recipe, version string) error {
	return pinRefusal(pinEntries(r.Distributable, r.Sources), version)
}

// noPinnedVersion is the sentence for a project none of whose candidates the
// build would accept.
//
// refusal is the build's reason for the newest candidate (pinRefusal), or nil.
// It is part of the sentence: an unreadable `versions` constraint or an
// uncomparable version is not "pins only X", and hiding it sends the reader to
// the wrong place.
func noPinnedVersion(pins []pinEntry, cs []string, refusal error) string {
	pinned := strings.Join(pinnedVersions(pins), ", ")
	if pinned == "" {
		pinned = "no version"
	}
	if len(cs) == 0 {
		return fmt.Sprintf("no listed version is one the build accepts; sha256 pins only %s", pinned) + refusalNote(refusal)
	}
	return fmt.Sprintf("no pinned version satisfies every demand: %s; sha256 pins only %s", strings.Join(cs, " and "), pinned) + refusalNote(refusal)
}

// refusalNote is the build's reason, as a sentence suffix; empty for nil.
func refusalNote(refusal error) string {
	if refusal == nil {
		return ""
	}
	return fmt.Sprintf(" (the build refuses the newest: %v)", refusal)
}
