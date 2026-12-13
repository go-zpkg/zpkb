package main

import (
	"strings"
	"testing"
)

// A `sources:` entry whose `versions` excludes the newest version has no pin
// for it by design: the check must not flag it, and must still flag an entry
// that does apply.
func TestCheckNewestPinnedSkipsAnEntryThatVersionsExcludes(t *testing.T) {
	old := lintResolve
	lintResolve = func(any, string) (string, string, error) { return "2.12.1", "v2.12.1", nil }
	defer func() { lintResolve = old }()
	pins := map[string]any{"2.11.4": dig}
	sources := []any{
		map[string]any{"url": "http://x/old.tgz", "sha256": pins, "versions": "<2.12"},
		map[string]any{"url": "http://x/new.tgz", "sha256": pins, "versions": ">=2.12"},
	}
	got, err := newestPinGaps(nil, nil, sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "sources[1]:") {
		t.Errorf("gaps = %v, want only sources[1]", got)
	}
}
