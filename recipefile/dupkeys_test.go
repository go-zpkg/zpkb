package recipefile

import (
	"fmt"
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

// An empty recipe plus an override used to panic (assignment to a nil map in
// logical.set). It must come back as a value or an error, never a crash, and
// the override's edit must have landed in the document.
func TestLoadOverriddenOnAnEmptyRecipeDoesNotPanic(t *testing.T) {
	for _, name := range []string{"package.yml", "package.hcl"} {
		t.Run(name, func(t *testing.T) {
			pantry := t.TempDir()
			writeRecipe(t, pantry, "x.org", name, "")
			set := setFrom(t, `
project = "x.org"
why     = "w"
edits   = [{ path = "provides", set = ["bin/x"] }]
`)
			r, _, err := LoadOverriddenReporting(set, pantry, "x.org")
			if err != nil {
				t.Fatalf("an empty recipe plus an override must load: %v", err)
			}
			if got := fmt.Sprint(r.Provides); got != "[bin/x]" {
				t.Fatalf("provides = %s, want [bin/x] (the override's edit)", got)
			}
		})
	}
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
