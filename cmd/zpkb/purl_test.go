package main

import (
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// ⛔ A purl is read back as the name and version it was built from, whatever
// those hold (ECMA-427 §5.4, §5.6.5). Before the encoding, a version with "@"
// moved the separator, and "?" or "#" opened a qualifier or a subpath.
func TestPurlRoundTripsWhateverTheVersionHolds(t *testing.T) {
	for _, c := range []struct{ project, version string }{
		{"gnu.org/bash", "5.2.37"},
		{"gnu.org/bash", "1.2+build"},
		{"gnu.org/bash", "1.2~rc1"},
		{"gnu.org/bash", "1@2"},
		{"gnu.org/bash", "1?x=y"},
		{"gnu.org/bash", "1#frag"},
		{"gnu.org/bash", "1/2"},
		{"gnu.org/bash", "100%"},
		{"gnu.org/bash", "%41"},
		{"gnu.org/bash", "a b"},
		{"gnu.org/bash", "é"},
		{"x@y/z?q#r", "1.0"},
	} {
		uri := purlFor(c.project, c.version)
		p, v, ok := cutPurl(uri)
		if !ok || p != c.project || v != c.version {
			t.Errorf("purlFor(%q, %q) = %q reads back as %q @ %q (ok=%v)", c.project, c.version, uri, p, v, ok)
		}
		// Separators that are not separators must not survive unencoded.
		rest := uri[len(purlPrefix):]
		if strings.Count(rest, "@") != 1 || strings.ContainsAny(rest, "?# ") {
			t.Errorf("%q carries an unencoded separator", uri)
		}
	}
}

// A name made of unreserved characters is spelled as before the encoding, so
// no published identity moves; "+" is the one ordinary character that does.
func TestPurlSpellingOfOrdinaryNamesIsUnchanged(t *testing.T) {
	if got, want := purlFor("gnu.org/c++", "1.0_1"), "pkg:generic/gnu.org/c%2B%2B@1.0_1"; got != want {
		t.Errorf("purlFor = %q, want %q", got, want)
	}
	if got, want := purlFor("go.dev", "1.25.3-rc.1"), "pkg:generic/go.dev@1.25.3-rc.1"; got != want {
		t.Errorf("purlFor = %q, want %q", got, want)
	}
}

// A purl minted before the encoding, holding a bare "+", still reads.
func TestPurlMintedBeforeTheEncodingStillReads(t *testing.T) {
	for _, c := range []struct{ uri, project, version string }{
		{"pkg:generic/gnu.org/bash@1.2+b", "gnu.org/bash", "1.2+b"},
		{"pkg:pkgx/x@1@2", "x@1", "2"},
	} {
		p, v, ok := cutPurl(c.uri)
		if !ok || p != c.project || v != c.version {
			t.Errorf("cutPurl(%q) = %q @ %q (ok=%v)", c.uri, p, v, ok)
		}
	}
}

// ⛔ A malformed escape refuses the whole purl (ECMA-427 §5.4: "%" only starts
// an escape); it is not half-decoded. "100%%41" used to come back with "%41"
// left undecoded because the "%" before it failed.
func TestPurlWithAMalformedEscapeIsRefused(t *testing.T) {
	for _, uri := range []string{
		"pkg:generic/gnu.org/bash@100%",
		"pkg:generic/gnu.org/bash@100%%41",
		"pkg:generic/gnu.org/bash@1%zz",
		"pkg:generic/gnu.org/ba%sh@1.0",
		"pkg:generic/gnu.org/bash@1%4",
	} {
		if p, v, ok := cutPurl(uri); ok {
			t.Errorf("cutPurl(%q) = %q @ %q, want a refusal", uri, p, v)
		}
	}
}

// ⛔ A purl the reader refuses is a dependency dropped from the answer, so it
// is an error, not a skipped entry; a non-purl URI (a source archive) is still
// legitimately skipped.
func TestRefusedPurlDependencyIsAnErrorNotASkip(t *testing.T) {
	good := map[string]any{"uri": "pkg:generic/go.dev@1.27.2"}
	for _, bad := range []string{"pkg:generic/a%2F@1", "pkg:pkgx/a//b@1", "pkg:generic/x@%zz"} {
		b := map[string]any{"uri": bad, "digest": map[string]string{"sha256": "ab"}}
		if _, err := envAttestedBy([]artifact.Referrer{provWith(good, b)}); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("envAttestedBy with %q: err = %v, want one naming it", bad, err)
		}
		raw := provWith(good, b).Blob
		if _, err := parseSeedMaterials(raw); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("parseSeedMaterials with %q: err = %v, want one naming it", bad, err)
		}
	}
	src := map[string]any{"uri": "https://example.org/x-1.tar.gz", "digest": map[string]string{"sha256": "ab"}}
	if env, err := envAttestedBy([]artifact.Referrer{provWith(good, src)}); err != nil || len(env) != 1 {
		t.Errorf("a source URI must still be skipped: %v, %v", env, err)
	}
	if _, err := parseSeedMaterials(provWith(good, src).Blob); err != nil {
		t.Errorf("a source URI must still be skipped: %v", err)
	}
}

// ⛔ The segment rules apply to the DECODED segment (ECMA-427 §5.6.3 for a
// namespace: "shall not contain any slash", "shall not be empty"): `a%2F` is
// "a/", `%2F` is "/". §5.6.4 sets no slash rule for the name; holding it to the
// same rule is this command's own policy, because a project is a path.
func TestPurlSegmentIsJudgedAfterDecoding(t *testing.T) {
	for _, uri := range []string{
		"pkg:generic/a%2F@1",
		"pkg:generic/a%2f@1",
		"pkg:generic/a/%2Fb@1",
		"pkg:generic/%2F@1",
		"pkg:generic/a%2Fb@1",
	} {
		if p, v, ok := cutPurl(uri); ok {
			t.Errorf("cutPurl(%q) = %q @ %q, want a refusal", uri, p, v)
		}
	}
	// A decoded segment that is not a separator still reads.
	if p, v, ok := cutPurl("pkg:generic/gnu.org/c%2B%2B@1"); !ok || p != "gnu.org/c++" || v != "1" {
		t.Errorf("cutPurl = %q @ %q ok=%v", p, v, ok)
	}
}

// ⛔ An empty namespace or name segment is not a purl (ECMA-427 §5.6.3), so the
// read refuses it too, and a project the plan parser lets through is never one.
func TestPurlWithAnEmptySegmentIsRefused(t *testing.T) {
	for _, project := range []string{"a//b", "a/", "/a", "a/b//"} {
		uri := purlFor(project, "1.0")
		if p, v, ok := cutPurl(uri); ok {
			t.Errorf("cutPurl(%q) = %q @ %q, want a refusal", uri, p, v)
		}
	}
}

// ⛔⛔ EVERY ARTIFACT ALREADY PUBLISHED RECORDS `pkg:pkgx/`, AND THIS COMMAND'S
// JOB IS TO ANSWER ABOUT ARTIFACTS THAT EXIST.
//
// `zpkb buildenv` reads a published artifact's provenance to say what it was
// built against. If the read path followed the mint path to `pkg:generic/`,
// the answer for the whole existing registry would become "the provenance
// records no build environment" — a sentence that is indistinguishable from a
// artifact published before provenance existed at all, which is the one
// distinction envAttestedBy was written to preserve.
func TestAArtifactSignedWithTheRetiredPurlIsStillUnderstood(t *testing.T) {
	for _, tc := range []struct{ uri, project, version string }{
		{"pkg:pkgx/go.dev@1.27.1", "go.dev", "1.27.1"},
		{"pkg:generic/go.dev@1.27.1", "go.dev", "1.27.1"},
		// A project name is a PATH, and the version is what follows the LAST
		// "@" — cutting at the first would shorten the project silently.
		{"pkg:pkgx/gnu.org/glibc@2.44.0", "gnu.org/glibc", "2.44.0"},
		{"pkg:generic/gnu.org/glibc@2.44.0", "gnu.org/glibc", "2.44.0"},
		{"pkg:generic/weird@name@1.2.3", "weird@name", "1.2.3"},
	} {
		project, version, ok := cutPurl(tc.uri)
		if !ok {
			t.Errorf("%q was not understood at all", tc.uri)
			continue
		}
		if project != tc.project || version != tc.version {
			t.Errorf("%q → %q @ %q, want %q @ %q", tc.uri, project, version, tc.project, tc.version)
		}
	}
}

// What is not a purl of ours is not read as one, and a malformed one is
// skipped rather than guessed at.
func TestWhatIsNotOursIsNotRead(t *testing.T) {
	for _, uri := range []string{
		"pkg:npm/left-pad@1.3.0",         // somebody else's ecosystem
		"pkg:genericx/go.dev@1.0",        // a longer type that merely starts the same
		"https://example.org/go.dev@1.0", // not a purl
		"pkg:generic/go.dev",             // no version
		"pkg:generic/@1.0",               // no project
		"pkg:generic/go.dev@",            // empty version
		"pkg:pkgx/go.dev",                // the retired spelling, still malformed
	} {
		if _, _, ok := cutPurl(uri); ok {
			t.Errorf("%q was read as a purl of ours", uri)
		}
	}
}

// ⛔ THE MINT PATH HAS ONE SPELLING. Two current spellings would mean the
// change never finishes: a later reader could not tell which artifacts were
// built after it.
func TestOnlyOneSpellingIsMinted(t *testing.T) {
	got := purlFor("gnu.org/bash", "5.2.37")
	if want := "pkg:generic/gnu.org/bash@5.2.37"; got != want {
		t.Errorf("purlFor = %q, want %q", got, want)
	}
	if purlPrefix == legacyPurlPrefix {
		t.Fatal("the minted prefix and the retired one are the same string")
	}
	// And what it mints is what it reads back, which is the property that
	// stops the two halves drifting apart.
	project, version, ok := cutPurl(got)
	if !ok || project != "gnu.org/bash" || version != "5.2.37" {
		t.Errorf("cutPurl(purlFor(...)) = %q @ %q, ok=%v", project, version, ok)
	}
}
