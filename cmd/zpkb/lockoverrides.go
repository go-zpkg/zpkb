package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/logical"
)

// lockOverridesNone is what a lock written WITHOUT overrides says. A lock with
// no `overrides` line at all predates the field and is not judged (see
// checkLockOverrides); one that says "none" is a lock that states it was
// resolved against the unpatched pantry, so checking it WITH overrides is a
// different question and is refused.
const lockOverridesNone = "none"

// lockOverridesValue is the header value for a set: its digest, or "none".
func lockOverridesValue(s *logical.Set) string {
	if d := s.Digest(); d != "" {
		return d
	}
	return lockOverridesNone
}

// withOverridesField adds the `overrides = "<value>"` header line to a lock
// rendered by artifact.RenderLock, just before `pinned`. The format lives in
// go-zpkg/artifact, which ignores keys it does not know (the same bar the
// `pinned` key used), so the line costs no reader a thing; lockfile_version is
// not bumped.
func withOverridesField(rendered, value string) string {
	const anchor = "\npinned           = "
	line := fmt.Sprintf("\noverrides        = %q", value)
	if before, after, ok := strings.Cut(rendered, anchor); ok {
		return before + line + anchor + after
	}
	// An unexpected layout: append to the header rather than lose the fact.
	return rendered + strings.TrimPrefix(line, "\n") + "\n"
}

// lockOverridesOf reads the `overrides` header of a lock file: ("", false) when
// the file has none.
func lockOverridesOf(path string) (string, bool, error) {
	src, err := osReadFile(path)
	if err != nil {
		return "", false, err
	}
	m, err := artifact.HCLToMap(src, path)
	if err != nil {
		return "", false, err
	}
	v, ok := m["overrides"].(string)
	return v, ok && v != "", nil
}

// checkLockOverrides refuses a --check made against other overrides than the
// ones that produced the lock, BEFORE any spec diff: a spec that moved because
// the overrides differ is not a moved pantry, and the diff would not say so.
// It returns 0 when the check may go on, else the exit code (2).
//
// A lock without the field behaves as it always did: nothing is judged.
func checkLockOverrides(path, overridesDir string, stderr io.Writer) int {
	was, has, err := lockOverridesOf(path)
	if err != nil {
		fmt.Fprintln(stderr, "lock:", err)
		return 2
	}
	if !has {
		return 0
	}
	lset, err := logical.LoadDir(overridesDir)
	if err != nil {
		fmt.Fprintln(stderr, "lock:", err)
		return 2
	}
	now := lockOverridesValue(lset)
	if was == now {
		return 0
	}
	hint := "pass the same --overrides directory it was written with"
	if was == lockOverridesNone {
		hint = "omit --overrides (and OVERRIDES), as it was written without overrides"
	}
	fmt.Fprintf(stderr, "lock: LOCK-OVERRIDES-MISMATCH: %s was written with overrides %s, but this check has %s — %s\n",
		path, was, now, hint)
	return 2
}
