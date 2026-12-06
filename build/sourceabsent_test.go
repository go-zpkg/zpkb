package build

import (
	"fmt"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/target"
)

// An exact pin of a version that does not exist upstream is planned with no
// network, so the build is the first stage to learn it. The refusal must name
// the project AND the version, under a stable code.
func TestBuildRefusesAPinnedVersionWithNoSource(t *testing.T) {
	defer func() { logf = origLogf }()
	logf = func(string, ...any) {}
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	project := "acme.org/tool"

	t.Run("not-found", func(t *testing.T) {
		tenv(t)
		r := okRunner(project, tgt)
		rec := okRecipe()
		rec.Distributable = "https://primary/v{{version.raw}}.tgz"
		r.Fetch = func(url, _ string, _ int) (string, error) {
			return "", fmt.Errorf("fetch: GET %s: 404 Not Found: %w", url, fetch.ErrNotFound)
		}
		_, err := r.Build(rec, project, "=1.2.3", tgt, tgt, "")
		if err == nil {
			t.Fatal("a version with no source must refuse")
		}
		for _, want := range []string{RefusalSourceVersionAbsent, project + "@1.2.3"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q lacks %q", err, want)
			}
		}
	})

	t.Run("other-failure-keeps-its-old-text", func(t *testing.T) {
		tenv(t)
		r := okRunner(project, tgt)
		rec := okRecipe()
		rec.Distributable = "https://primary/v{{version.raw}}.tgz"
		r.Fetch = func(string, string, int) (string, error) { return "", errBoom }
		_, err := r.Build(rec, project, "=1.2.3", tgt, tgt, "")
		if err == nil || strings.Contains(err.Error(), RefusalSourceVersionAbsent) {
			t.Fatalf("a non-404 failure must not claim the version is absent: %v", err)
		}
	})
}
