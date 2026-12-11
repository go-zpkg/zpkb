package versions

import "testing"

func TestTagMatchesVersion(t *testing.T) {
	for _, c := range []struct {
		name         string
		spec         any
		tag, version string
		want         bool
	}{
		{"strip prefix", map[string]any{"github": "a/b", "strip": "/^tool-/"}, "tool-1.2.3", "1.2.3", true},
		{"strip prefix, other version", map[string]any{"github": "a/b", "strip": "/^tool-/"}, "tool-9.9.9", "1.2.3", false},
		{"v prefix dropped", map[string]any{"github": "a/b"}, "v1.2.3", "1.2.3", true},
		{"no strip, prefixed tag", map[string]any{"github": "a/b"}, "tool-1.2.3", "1.2.3", false},
		{"calver", map[string]any{"github": "a/b"}, "2025-08-12", "2025.08.12", true},
		{"releases listing is not derivable", map[string]any{"github": "a/b/releases"}, "release-76-1", "76.1", true},
		{"list: second block matches", []any{
			map[string]any{"github": "a/b", "strip": "/^x-/"},
			map[string]any{"github": "a/b", "strip": "/^tool-/"}}, "tool-1.2.3", "1.2.3", true},
		// The resolver applies every block's rules to every candidate, so a tag
		// the plain block lists is stripped by the other block's rule too.
		{"list: another block's strip applies", []any{
			map[string]any{"github": "a/b"},
			map[string]any{"github": "a/c", "strip": "/^tool-/"}}, "tool-1.2.3", "1.2.3", true},
		{"list: strip of the block before", []any{
			map[string]any{"github": "a/b", "strip": "/^tool-/"},
			map[string]any{"github": "a/c"}}, "tool-1.2.3", "1.2.3", true},
		{"list: a releases block is not derivable", []any{
			map[string]any{"github": "a/b", "strip": "/^x-/"},
			map[string]any{"github": "a/c/releases"}}, "rel-76", "76", true},
		{"list: no block matches", []any{
			map[string]any{"github": "a/b", "strip": "/^x-/"}}, "tool-1.2.3", "1.2.3", false},
		{"empty list derives nothing", []any{}, "1.2.3", "1.2.3", false},
		{"list of literals", []any{"1.2.3", "1.2.4"}, "1.2.3", "1.2.3", true},
		{"list of literals, tag is another version", []any{"1.2.3", "1.2.4"}, "1.2.3", "9.9", false},
		{"unsupported spec", "x", "1.2.3", "1.2.3", false},
	} {
		got, err := TagMatchesVersion(c.spec, c.tag, c.version)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: TagMatchesVersion = %v, want %v", c.name, got, c.want)
		}
	}
	if _, err := TagMatchesVersion(map[string]any{"strip": "/(/"}, "a", "a"); err == nil {
		t.Error("an invalid strip regex was accepted")
	}
	// In a list, an invalid block is an error even when a later block would match.
	bad := []any{map[string]any{"strip": "/(/"}, map[string]any{"github": "a/b"}}
	if ok, err := TagMatchesVersion(bad, "1.2.3", "1.2.3"); err == nil || ok {
		t.Errorf("an invalid block in a list: %v, %v", ok, err)
	}
}
