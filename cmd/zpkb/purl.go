package main

import (
	"net/url"
	"strings"
)

// ⛔⛔ THE PURL TYPE IS `generic`, AND `pkgx` WAS A NAMESPACE NOBODY OWNS.
//
// `oci.go:47-59` in go-zpkg/artifact already ruled this question for media
// types — *"`vnd.pkgx.*` WAS A VENDOR NAMESPACE WE DO NOT OWN, FOR A FORMAT
// ITS OWNER DOES NOT DEFINE"* — and moved them to `vnd.go-zpkg.*`. The purl
// was left behind (go-zpkg/artifact#221), so every signature payload, SBOM
// component, VEX statement and provenance material still named pkgx's
// ecosystem for packages this project is not compatible with.
//
// `pkgx` is not a registered purl type. Neither is `zpkg`, and neither is
// `go-zpkg` — so swapping one unregistered namespace for another would have
// reproduced the defect one name over. `generic` IS registered, and the purl
// specification defines it for exactly this case: a package that is not in an
// ecosystem a database indexes.
//
// ⛔ IT IS NOT A FUNCTIONAL LOSS, because there was no function to lose.
// Measured 2026-10-11 and recorded in versions/identity.go: *"`pkg:pkgx/
// openssl.org@4.0.2` is known to NO database — OSV answers `{}` to a
// `pkg:generic/...` purl"*. BOTH answer nothing. The key a database will
// accept is derived separately by [versions.Identity] from what the recipe
// names — a GitHub repository, an npm or crates.io package — which is what
// `zpkb vulnid` queries with. An artifact's own purl is an identity LABEL, and
// the only question about a label is whether it claims something untrue.
const purlType = "generic"

// legacyPurlPrefix is what every artifact published before this change carries.
//
// ⛔ IT IS READ AND NEVER WRITTEN. The read path must accept it or `zpkb
// buildenv` cannot answer about a single published artifact; the mint path must
// not, or the two spellings would both be current and the change would never
// finish.
const legacyPurlPrefix = "pkg:pkgx/"

// purlPrefix is the prefix of a purl this command mints today.
const purlPrefix = "pkg:" + purlType + "/"

// purlFor renders the identity of one project at one version.
//
// A project name is a path (`gnu.org/bash`), which the purl specification
// allows: everything before the last segment is the namespace.
//
// ⛔ EVERY SEGMENT AND THE VERSION ARE PERCENT-ENCODED (ECMA-427 §5.4,
// §5.6.3-5.6.5: "a version shall be a percent-encoded string"; the separators
// '@' '?' '#' '/' are unencoded only when they ARE separators). Without it a
// version holding "@", "?" or "#" reads back as another name and version. The
// slashes of the project stay: they are the namespace separators. A name
// made of letters, digits and "._-~:" is spelled exactly as before; a "+"
// (a project may hold one) is now "%2B", and cutPurl reads both spellings.
func purlFor(project, version string) string {
	segs := strings.Split(project, "/")
	for i, s := range segs {
		segs[i] = purlEscape(s)
	}
	return purlPrefix + strings.Join(segs, "/") + "@" + purlEscape(version)
}

// purlEscape percent-encodes every byte but the RFC 3986 unreserved set and
// ':' (§5.4: the colon is never encoded).
func purlEscape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '-' || c == '.' || c == '_' || c == '~' || c == ':' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// purlUnescape undoes purlEscape. ⛔ A malformed escape is a REFUSAL, not a
// partial read: ECMA-427 §5.4 allows "%" only as the start of an escape, so a
// string holding a bare one is not a purl, and half-decoding it ("100%%41" with
// "%41" left as it is) would answer with a name nobody wrote. No purl this
// command ever minted holds one: the old patterns excluded "%".
func purlUnescape(s string) (string, bool) {
	if u, err := url.PathUnescape(s); err == nil {
		return u, true
	}
	return "", false
}

// refusedPurl reports whether uri is a purl (either spelling) that cutPurl
// refuses. ⛔ A resolved dependency that is not a purl (a source archive URL)
// is legitimately not read as one; a purl that is refused is a dependency that
// would vanish from the answer, so the callers return it as an error.
func refusedPurl(uri string) bool {
	if !strings.HasPrefix(uri, purlPrefix) && !strings.HasPrefix(uri, legacyPurlPrefix) {
		return false
	}
	_, _, ok := cutPurl(uri)
	return !ok
}

// cutPurl splits a purl this command may READ into its project and version,
// accepting the retired spelling as well as the current one.
//
// ⛔ THE LAST "@" IS THE SEPARATOR, not the first: a project name is a path
// and may itself hold one, while a version never does. Cutting at the first
// would split `pkg:generic/x@1@2` in the wrong place and would silently
// shorten a project whose name contained one. This rule came from the code it
// replaces and is kept deliberately.
func cutPurl(uri string) (project, version string, ok bool) {
	rest := ""
	switch {
	case strings.HasPrefix(uri, purlPrefix):
		rest = strings.TrimPrefix(uri, purlPrefix)
	case strings.HasPrefix(uri, legacyPurlPrefix):
		rest = strings.TrimPrefix(uri, legacyPurlPrefix)
	default:
		return "", "", false
	}
	i := strings.LastIndex(rest, "@")
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	version, ok2 := purlUnescape(rest[i+1:])
	if !ok2 {
		return "", "", false
	}
	// ⛔ SEGMENTS ARE JUDGED AFTER DECODING. §5.6.3: a namespace segment,
	// percent-decoded, "shall not be empty" and "shall not contain any slash":
	// `a%2F` is the segment "a/", which a check on the raw text lets through and
	// which would read back as a project the plan parser refuses. The name is
	// held to the same rule: a project is a path of such segments.
	segs := strings.Split(rest[:i], "/")
	for k, s := range segs {
		d, ok := purlUnescape(s)
		if !ok || d == "" || strings.Contains(d, "/") {
			return "", "", false
		}
		segs[k] = d
	}
	return strings.Join(segs, "/"), version, true
}
