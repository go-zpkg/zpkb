package logical

import "testing"

// The digest depends on the project names and the bytes, not on the directory,
// the file names or the order they were written in; and an empty set has none.
func TestDigestIsContentOnly(t *testing.T) {
	x := "project = \"x.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 1 }]\n"
	y := "project = \"y.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 2 }]\n"
	d1, d2, d3 := t.TempDir(), t.TempDir(), t.TempDir()
	writeOverride(t, d1, "x.hcl", x)
	writeOverride(t, d1, "y.hcl", y)
	writeOverride(t, d2, "zz.hcl", y)
	writeOverride(t, d2, "aa.hcl", x)
	writeOverride(t, d3, "x.hcl", x)
	dig := func(d string) string {
		s, err := LoadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		return s.Digest()
	}
	if dig(d1) == "" || dig(d1) != dig(d2) {
		t.Errorf("same content, different layout: %q vs %q", dig(d1), dig(d2))
	}
	if dig(d1) == dig(d3) {
		t.Error("a missing override did not move the digest")
	}
	if dig(t.TempDir()) != "" || (*Set)(nil).Digest() != "" {
		t.Error("an empty set must have no digest")
	}
}
