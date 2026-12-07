package build

import (
	"fmt"
	"strings"

	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/versions"
)

// Stable refusal codes, documented in docs/refusal-codes.md; a script may match
// on them.
const (
	RefusalPinWithoutTag   = "PASS2-PIN-WITHOUT-TAG"
	RefusalLockTagMismatch = "LOCK-TAG-MISMATCH"
)

// LockedTag is what a lock recorded for a project: the pinned version and the
// upstream tag it was resolved from (empty for a lock written before tags).
type LockedTag struct {
	Version string
	Tag     string
}

// PinWithoutTag is the refusal of an exact pin that has no upstream tag in a
// registry-only run. It is built here so the factory's pre-flight check and
// Plan say the same thing.
func PinWithoutTag(project, ver string) error {
	return fmt.Errorf("%s: %s is pinned to %s with no upstream tag in the lock, and a registry-only run does not list the upstream. "+
		"Regenerate the lock with this zpkb so it records the tag. See docs/refusal-codes.md",
		RefusalPinWithoutTag, project, ver)
}

// TagMismatch is the refusal of a lock tag the recipe's rules do not derive to
// the pinned version. Built here so the factory's pre-flight check and Plan say
// the same thing (a test holds the two texts equal).
func TagMismatch(project, ver, tag string) error {
	return fmt.Errorf("%s: the lock pins %s %s with tag %q, which the recipe's versions: rules do not derive to that version. "+
		"Regenerate the lock, or fix the tag. See docs/refusal-codes.md",
		RefusalLockTagMismatch, project, ver, tag)
}

// versionAndTag is Plan's first step. An exact pin ("=X") that the lock holds
// with a tag takes that tag, after checking it still derives to X under the
// recipe's strip rules (the lock's spec hash does not cover the tag), and never
// calls ResolveVersion. An exact pin without a tag is a refusal when
// RequireLockTag is set, rather than a listing of the upstream.
func (r *Runner) versionAndTag(recipe *pantry.Recipe, project, constraint string) (string, string, error) {
	if ver, exact := strings.CutPrefix(constraint, "="); exact {
		if lt, ok := r.LockTags[project]; ok && lt.Version == ver && lt.Tag != "" {
			match, err := versions.TagMatchesVersion(recipe.Versions, lt.Tag, ver)
			if err != nil {
				return "", "", fmt.Errorf("%s: %s: reading the recipe's strip rules: %w", RefusalLockTagMismatch, project, err)
			}
			if !match {
				return "", "", fmt.Errorf("%s: the lock pins %s %s with tag %q, which the recipe's versions: rules do not derive to that version. "+
					"Regenerate the lock, or fix the tag. See docs/refusal-codes.md",
					RefusalLockTagMismatch, project, ver, lt.Tag)
			}
			return ver, lt.Tag, nil
		}
		if r.RequireLockTag {
			return "", "", PinWithoutTag(project, ver)
		}
	}
	version, tag, err := r.ResolveVersion(recipe.Versions, constraint)
	if err != nil {
		return "", "", fmt.Errorf("resolve version: %w", err)
	}
	return version, tag, nil
}
