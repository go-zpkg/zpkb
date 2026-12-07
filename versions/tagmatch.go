package versions

import onigmo "github.com/go-regexp/engine"

// TagMatchesVersion says whether tag, put through the recipe's own `strip:`
// rules, the CalVer rewrite and the leading-v drop, is version — the same
// derivation listVersions applies to a candidate, run backwards from a recorded
// tag and offline. A lock's spec hash does not cover its tag, so a tag edited by
// hand would otherwise be fetched for whatever version the lock names.
//
// A spec whose tag cannot be derived from its version offline (a GitHub
// `.../releases` listing, where the version is the release's display name and
// the tag is a separate field) is reported as matching: there is nothing to
// compare, and a refusal there would reject every honest lock. A list spec
// matches when any of its source blocks does.
func TagMatchesVersion(spec any, tag, version string) (bool, error) {
	switch v := spec.(type) {
	case map[string]any:
		return blockMatches(v, tag, version)
	case []any:
		// The resolver (Resolve) applies EVERY block's strip rules to EVERY
		// candidate of a list, so the derivation here does too: a tag a block
		// lists is judged under the rules of all of them, not its own alone.
		var strips []*onigmo.Regexp
		for _, e := range v {
			sub, ok := e.(map[string]any)
			if !ok {
				continue
			}
			if gh, _ := sub["github"].(string); gh != "" && githubMode(gh) == ghReleaseNames {
				return true, nil
			}
			s, err := regexList(sub["strip"])
			if err != nil {
				return false, err
			}
			strips = append(strips, s...)
		}
		if len(v) == 0 {
			return false, nil
		}
		// With no block there are no strips, and the literals are compared as is.
		if ok := tagToVersion(strips, tag) == version; ok {
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

func blockMatches(m map[string]any, tag, version string) (bool, error) {
	if gh, _ := m["github"].(string); gh != "" && githubMode(gh) == ghReleaseNames {
		return true, nil
	}
	strips, err := regexList(m["strip"])
	if err != nil {
		return false, err
	}
	return tagToVersion(strips, tag) == version, nil
}

func tagToVersion(strips []*onigmo.Regexp, tag string) string {
	s := tag
	for _, re := range strips {
		s = re.ReplaceAllString(s, "")
	}
	return dropVPrefix(calverToDotted(s))
}
