package recipefile

import (
	"strings"
	"testing"
)

// A key repeated in an object keeps only its last value in HCL, so a recipe
// that says "1.27.5" twice in a checksum map reads green with one checksum
// silently gone. Every reader of an HCL recipe must refuse it, by assertion on
// the message, so a reader that stops looking is a red test and not a panic.
const dupHCL = `distributable {
  url = "https://acme.org/{{version}}.tar.gz"
  sha256 = {
    "1.0.0" = "aa"
    "1.0.0" = "bb"
  }
}
`

func wantRepeated(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("a recipe stating a key twice must be refused")
	}
	if !strings.Contains(err.Error(), "more than once") || !strings.Contains(err.Error(), `"1.0.0"`) {
		t.Errorf("err = %v, want the repeated key named", err)
	}
}

func TestLoadOverriddenRefusesARepeatedKey(t *testing.T) {
	pantry := t.TempDir()
	writeRecipe(t, pantry, "x.org", "package.hcl", dupHCL)
	set := setFrom(t, `
project = "x.org"
why     = "w"
edits   = [{ path = "provides", set = ["bin/x"] }]
`)
	_, err := LoadOverridden(set, pantry, "x.org")
	wantRepeated(t, err)
}

func TestLoadMergedRefusesARepeatedKeyOnEitherSide(t *testing.T) {
	for _, side := range []string{"overlay", "pantry"} {
		t.Run(side, func(t *testing.T) {
			pantry, overlay := t.TempDir(), t.TempDir()
			good, bad := pantry, overlay
			if side == "pantry" {
				good, bad = overlay, pantry
			}
			writeRecipe(t, good, "x.org", "package.hcl", "provides = [\"bin/x\"]\n")
			writeRecipe(t, bad, "x.org", "package.hcl", dupHCL)
			_, err := LoadMerged(nil, overlay, pantry, "x.org")
			wantRepeated(t, err)
		})
	}
}
