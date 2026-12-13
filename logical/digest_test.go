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
		return s.DigestOf([]string{"x.org", "y.org"})
	}
	if dig(d1) == "" || dig(d1) != dig(d2) {
		t.Errorf("same content, different layout: %q vs %q", dig(d1), dig(d2))
	}
	if dig(d1) == dig(d3) {
		t.Error("a missing override did not move the digest")
	}
	// The nil set is TestDigestOfWithoutOverridesIsEmpty's, which survives a crash.
	if dig(t.TempDir()) != "" {
		t.Error("an empty set must have no digest")
	}
}

// Only the projects named enter, and only their effect: an override outside
// the closure, a comment, and a `why` do not move the digest; an operand does.
func TestDigestOfIsScopedAndCanonical(t *testing.T) {
	x := "project = \"x.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 1, why = \"r\" }]\n"
	xPretty := "# a comment\nproject = \"x.org\"\nwhy = \"another reason\"\n\nedits = [\n  { path = \"a\", set = 1, why = \"other\" },\n]\n"
	xOther := "project = \"x.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 2, why = \"r\" }]\n"
	y := "project = \"y.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 1 }]\n"
	yOther := "project = \"y.org\"\nwhy = \"w\"\nedits = [{ path = \"a\", set = 9 }]\n"
	load := func(files ...string) *Set {
		d := t.TempDir()
		for i, f := range files {
			writeOverride(t, d, string(rune('a'+i))+".hcl", f)
		}
		s, err := LoadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	closure := []string{"x.org", "lib.org"}
	base := load(x).DigestOf(closure)
	if base == "" {
		t.Fatal("an overridden project in the closure has no digest")
	}
	if got := load(x, y).DigestOf(closure); got != base {
		t.Errorf("an override outside the closure moved the digest: %q vs %q", got, base)
	}
	if got := load(x, yOther).DigestOf(closure); got != base {
		t.Errorf("an edit outside the closure moved the digest: %q vs %q", got, base)
	}
	if got := load(xPretty).DigestOf(closure); got != base {
		t.Errorf("a comment/why/layout edit moved the digest: %q vs %q", got, base)
	}
	if got := load(xOther).DigestOf(closure); got == base {
		t.Error("a changed operand did not move the digest")
	}
	if got := load(y).DigestOf(closure); got != "" {
		t.Errorf("no override in the closure must have no digest, got %q", got)
	}
	if got := load(x).DigestOf([]string{"lib.org", "x.org", "x.org"}); got != base {
		t.Errorf("order or duplicates of the closure moved the digest: %q vs %q", got, base)
	}
}

// No overrides at all — no directory given (a nil *Set) or an empty one — is
// what a lock written without overrides says: "", never a hash of nothing.
func TestDigestOfWithoutOverridesIsEmpty(t *testing.T) {
	// No --overrides given means a nil *Set: DigestOf must answer "" for it,
	// not crash, so a crash is reported as this assertion's failure.
	nilDigest := func() (got string, panicked any) {
		defer func() { panicked = recover() }()
		var none *Set
		return none.DigestOf([]string{"x.org"}), nil
	}
	if got, p := nilDigest(); p != nil || got != "" {
		t.Errorf("nil set: got %q (panic: %v), want \"\"", got, p)
	}
	empty, err := LoadDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := empty.DigestOf([]string{"x.org"}); got != "" {
		t.Errorf("empty set: got %q, want \"\"", got)
	}
}
