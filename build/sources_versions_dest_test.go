package build

import (
	"strings"
	"testing"
)

func vsrc(url, dest, versions string) source {
	return source{url: url, dest: dest, versions: versions}
}

func urlsOf(in []source) []string {
	var out []string
	for _, s := range in {
		out = append(out, s.url)
	}
	return out
}

// With no restricted entry the version is never compared, so a version that
// cannot be parsed still builds (it is only refused when a constraint needs it).
func TestSourcesVersionsUnrestrictedEntriesNeverCompareTheVersion(t *testing.T) {
	in := []source{vsrc("a", ".", ""), vsrc("b", "x", "")}
	got, err := selectSourceVersions(in, "")
	if err != nil || len(got) != 2 {
		t.Errorf("unrestricted at an empty version: %v, %v", urlsOf(got), err)
	}
}

// Coverage is judged per destination (review of #614, finding 1).
func TestSourcesVersionsCoverageIsPerDestination(t *testing.T) {
	// A source only some versions need is optional: a patch added in 2.12.
	got, err := selectSourceVersions([]source{vsrc("main", ".", ""), vsrc("patch", "patches", ">=2.12")}, "2.11.4")
	if err != nil || strings.Join(urlsOf(got), ",") != "main" {
		t.Errorf("optional entry at 2.11.4: %v, %v", urlsOf(got), err)
	}
	got, err = selectSourceVersions([]source{vsrc("main", ".", ""), vsrc("patch", "patches", ">=2.12")}, "2.12.1")
	if err != nil || strings.Join(urlsOf(got), ",") != "main,patch" {
		t.Errorf("optional entry at 2.12.1: %v, %v", urlsOf(got), err)
	}

	// Alternatives on one dest: lz4 for 2.12 is missing, though another dest
	// has an entry that holds. This used to be accepted.
	_, err = selectSourceVersions([]source{vsrc("lz4-old", "lib/lz4", "<2.12"), vsrc("lz4-also-old", "lib/lz4", "<2.11"), vsrc("other", "lib/other", ">=2.12")}, "2.12.1")
	if err == nil || !strings.Contains(err.Error(), RefusalSourcesVersionUncovered) || !strings.Contains(err.Error(), `"lib/lz4"`) || !strings.Contains(err.Error(), "2.12.1") {
		t.Errorf("uncovered dest: err = %v, want %s naming lib/lz4 and 2.12.1", err, RefusalSourcesVersionUncovered)
	}

	// A `*` sibling on another dest no longer disables the check.
	_, err = selectSourceVersions([]source{vsrc("lz4-old", "lib/lz4", "<2.12"), vsrc("lz4-older", "lib/lz4", "<2.11"), vsrc("any", "lib/any", "*")}, "2.12.1")
	if err == nil || !strings.Contains(err.Error(), RefusalSourcesVersionUncovered) {
		t.Errorf("* sibling: err = %v, want %s", err, RefusalSourcesVersionUncovered)
	}
}

// The ambiguity key is the cleaned destination (finding 3).
func TestSourcesVersionsAmbiguityKeyIsCleaned(t *testing.T) {
	for _, other := range []string{"lib/lz4/", "./lib/lz4", "lib//lz4"} {
		_, err := selectSourceVersions([]source{vsrc("a", "lib/lz4", "^2"), vsrc("b", other, ">=2.12")}, "2.12.1")
		if err == nil || !strings.Contains(err.Error(), RefusalSourcesAmbiguous) {
			t.Errorf("dest %q: err = %v, want %s", other, err, RefusalSourcesAmbiguous)
		}
	}
	// Different directories are not the same destination.
	got, err := selectSourceVersions([]source{vsrc("a", "lib/lz4", "^2"), vsrc("b", "lib/lz5", ">=2.12")}, "2.12.1")
	if err != nil || len(got) != 2 {
		t.Errorf("distinct dests: %v, %v", urlsOf(got), err)
	}
}

// An unrestricted archive beside a restricted one on the same dest (the
// default `.`) is an overlay, as two unrestricted archives are today. It is
// not ambiguous: nothing says one stands in for the other (finding 5).
func TestSourcesVersionsAnUnrestrictedArchiveOverlaysARestrictedOne(t *testing.T) {
	in := []source{vsrc("base", ".", ""), vsrc("extra", ".", ">=2.12")}
	got, err := selectSourceVersions(in, "2.12.1")
	if err != nil || strings.Join(urlsOf(got), ",") != "base,extra" {
		t.Errorf("2.12.1: %v, %v", urlsOf(got), err)
	}
	got, err = selectSourceVersions(in, "2.11.4")
	if err != nil || strings.Join(urlsOf(got), ",") != "base" {
		t.Errorf("2.11.4: %v, %v", urlsOf(got), err)
	}
}

// The version filter runs before the digest is resolved (finding 2): an entry
// pinned only for the versions it applies to must not fail another build.
func TestSourcesVersionsDoNotResolveTheDigestOfAnExcludedEntry(t *testing.T) {
	entries := []any{
		map[string]any{"url": lz4Old, "dest": "lib/lz4", "versions": "<2.12", "sha256": map[string]any{"2.11.4": digA}},
		map[string]any{"url": lz4New, "dest": "lib/lz4", "versions": ">=2.12", "sha256": map[string]any{"2.12.1": digA}},
	}
	for _, v := range []string{"2.11.4", "2.12.1"} {
		got, err := extraSourcesOf(entries, v, "")
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		got, err = selectSourceVersions(got, v)
		if err != nil || len(got) != 1 || got[0].sha256 != digA {
			t.Errorf("%s: %v, %v", v, got, err)
		}
	}
	// An entry that DOES apply is still refused for a missing pin.
	_, err := extraSourcesOf(entries[:1], "2.11.5", "")
	if err == nil || !strings.Contains(err.Error(), "pinned for 2.11.4 but not for 2.11.5") {
		t.Errorf("applicable entry without a pin: err = %v", err)
	}
}

// The refusals of a bad `versions` carry a code (finding 4).
func TestSourcesVersionsInvalidCarriesItsCode(t *testing.T) {
	for _, v := range []any{"latest", 2, []any{"^2"}} {
		_, err := extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA, "versions": v}}, "1.0", "")
		if err == nil || !strings.Contains(err.Error(), RefusalSourcesVersionsInvalid) {
			t.Errorf("versions %v: err = %v, want %s", v, err, RefusalSourcesVersionsInvalid)
		}
	}
}

func TestVersionConstraintHolds(t *testing.T) {
	for _, c := range []struct {
		constraint any
		version    string
		want       bool
	}{
		{nil, "1.0", true}, {"", "1.0", true},
		{"<2.12", "2.11.4", true}, {"<2.12", "2.12.1", false},
	} {
		got, err := VersionConstraintHolds(c.constraint, c.version)
		if err != nil || got != c.want {
			t.Errorf("VersionConstraintHolds(%v, %s) = %v, %v; want %v", c.constraint, c.version, got, err, c.want)
		}
	}
}

// go-zpkg/zpkb#626 review: the builder used to treat a version it could not
// compare as "the constraint holds" (versionAllowed) while lint, lock and plan
// (VersionConstraintHolds) failed closed. The builder refuses too.
func TestExtraSourcesRefuseAnUncomparableVersion(t *testing.T) {
	for _, v := range []string{"not-a-version", "master", ""} {
		_, err := extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA, "versions": "<2"}}, v, "")
		if err == nil || !strings.Contains(err.Error(), "cannot be compared") {
			t.Errorf("version %q: err = %v; want a refusal", v, err)
		}
	}
	// No constraint: any version is fine, as before.
	if _, err := extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA}}, "not-a-version", ""); err != nil {
		t.Errorf("an entry with no versions refused an odd version: %v", err)
	}
}

// Fail closed: what cannot be read is an error, not a guess in either direction.
func TestVersionConstraintHoldsFailsClosed(t *testing.T) {
	for _, c := range []struct {
		name       string
		constraint any
		version    string
	}{
		{"a number", 3, "1.0"},
		{"a list", []any{"^2"}, "1.0"},
		{"outside the grammar", "latest", "1.0"},
		{"an unparseable version", "<2", "not-a-version"},
		{"an empty version", "<2", ""},
	} {
		if got, err := VersionConstraintHolds(c.constraint, c.version); err == nil || got {
			t.Errorf("%s: got %v, %v; want an error", c.name, got, err)
		}
	}
}
