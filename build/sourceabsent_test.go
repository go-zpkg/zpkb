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

	// SOURCE-VERSION-ABSENT only when EVERY source answered not-found; any other
	// failure keeps the old class and is the one reported.
	nf := func(url string) error {
		return fmt.Errorf("fetch: GET %s: 404 Not Found: %w", url, fetch.ErrNotFound)
	}
	gone := func(url string) error {
		return fmt.Errorf("fetch: GET %s: 410 Gone: %w", url, fetch.ErrNotFound)
	}
	e503 := func(url string) error { return fmt.Errorf("fetch: GET %s: 503 Service Unavailable", url) }
	netErr := func(url string) error { return fmt.Errorf("fetch: GET %s: dial tcp: connection refused", url) }
	for _, tc := range []struct {
		name            string
		primary, mirror func(string) error
		absent          bool
		want            string // text the error must carry when not absent
	}{
		{"404+404", nf, nf, true, ""},
		{"404+410", nf, gone, true, ""},
		{"503 primary + 404 mirror", e503, nf, false, "503"},
		{"404 primary + 503 mirror", nf, e503, false, "503"},
		{"network error + 410", netErr, gone, false, "connection refused"},
		{"410 + network error", gone, netErr, false, "connection refused"},
		{"503+503", e503, e503, false, "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenv(t)
			r := okRunner(project, tgt)
			rec := okRecipe()
			rec.Distributable = []any{
				"https://primary/v{{version.raw}}.tgz",
				map[string]any{"url": "https://mirror/v{{version.raw}}.tgz"},
			}
			r.Fetch = func(url, _ string, _ int) (string, error) {
				if strings.Contains(url, "primary") {
					return "", tc.primary(url)
				}
				return "", tc.mirror(url)
			}
			_, err := r.Build(rec, project, "=1.2.3", tgt, tgt, "")
			if err == nil {
				t.Fatal("every source failed, the build must refuse")
			}
			if got := strings.Contains(err.Error(), RefusalSourceVersionAbsent); got != tc.absent {
				t.Fatalf("absent=%v, want %v: %v", got, tc.absent, err)
			}
			if !tc.absent && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q must carry the non-404 failure %q", err, tc.want)
			}
		})
	}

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
