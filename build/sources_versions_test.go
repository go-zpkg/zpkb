package build

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/pantry/hcl"
	"github.com/go-zpkg/zpkb/target"
)

const (
	lz4Old = "https://github.com/lz4/lz4/archive/0015e74e.tar.gz"
	lz4New = "https://github.com/lz4/lz4/archive/7683d53a.tar.gz"
)

// lavinmqHCL is the recipe shape the feature exists for: one package, two lz4
// commits, chosen by the version being built.
const lavinmqHCL = `
distributable {
  url = "https://x/lavinmq-{{version.raw}}.tar.gz"
}
sources = [
  { url = "` + lz4Old + `", sha256 = "` + digA + `", dest = "lib/lz4", "strip-components" = 1, versions = "<2.12" },
  { url = "` + lz4New + `", sha256 = "` + digA + `", dest = "lib/lz4", "strip-components" = 1, versions = ">=2.12" },
]
`

// loadHCL writes src to a package.hcl and reads it through the real loader.
func loadHCL(t *testing.T, src string) (*pantry.Recipe, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "package.hcl")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return hcl.Parse(b, p)
}

func buildVersion(t *testing.T, rec *pantry.Recipe, version string) ([]string, SourceRef, error) {
	t.Helper()
	tenv(t)
	defer func() { logf = origLogf }()
	logf = func(string, ...any) {}
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r, calls := srcsRunner("acme.org/lavinmq", tgt)
	r.ResolveVersion = func(any, string) (string, string, error) { return version, "v" + version, nil }
	rec.Build = okRecipe().Build
	res, err := r.Build(rec, "acme.org/lavinmq", "*", tgt, tgt, "")
	return *calls, res.Source, err
}

func fetchedExtras(src SourceRef) []string {
	var out []string
	for _, e := range src.Extra {
		out = append(out, e.URI)
	}
	return out
}

// From a package.hcl through the real loader (which round-trips the file
// through YAML, go-zpkg/zpkb#501) to what Build fetches: each version gets the
// lz4 commit its shard.lock names, and provenance lists only that one.
func TestSourcesVersionsSelectTheEntryForTheVersionBuilt(t *testing.T) {
	for _, c := range []struct{ version, want string }{
		{"2.11.4", lz4Old},
		{"2.12.1", lz4New},
	} {
		rec, err := loadHCL(t, lavinmqHCL)
		if err != nil {
			t.Fatal(err)
		}
		calls, src, err := buildVersion(t, rec, c.version)
		if err != nil {
			t.Fatalf("%s: %v", c.version, err)
		}
		if got := fetchedExtras(src); !reflect.DeepEqual(got, []string{c.want}) {
			t.Errorf("%s: provenance = %v, want [%s]", c.version, got, c.want)
		}
		for _, call := range calls {
			if strings.Contains(call, "lz4") && !strings.Contains(call, c.want) {
				t.Errorf("%s: fetched %s", c.version, call)
			}
		}
		// The offline path (`zpkb sources`, --source-dir) lists through
		// RecipeSourceURLs: it must see the same single entry.
		urls, err := RecipeSourceURLs(rec, c.version, "", "linux", "x86-64")
		if err != nil {
			t.Fatal(err)
		}
		var lz []string
		for _, u := range urls {
			if strings.Contains(u.URL, "lz4") {
				lz = append(lz, u.URL)
			}
		}
		if !reflect.DeepEqual(lz, []string{c.want}) {
			t.Errorf("%s: RecipeSourceURLs lz4 = %v, want [%s]", c.version, lz, c.want)
		}
	}
}

// Ablation: with the version filter off, the test above must go red (both
// entries are then selected, and the build is refused as ambiguous).
func TestSourcesVersionsAblationTurnsTheSelectionRed(t *testing.T) {
	disableSourceVersionFilter = true
	defer func() { disableSourceVersionFilter = false }()
	rec, err := loadHCL(t, lavinmqHCL)
	if err != nil {
		t.Fatal(err)
	}
	_, src, err := buildVersion(t, rec, "2.11.4")
	if err == nil && reflect.DeepEqual(fetchedExtras(src), []string{lz4Old}) {
		t.Fatal("the version filter is disabled and the selection is still right: the tests do not depend on it")
	}
}

func TestSourcesVersionsRefuseAVersionNoEntryCovers(t *testing.T) {
	rec, err := loadHCL(t, `
sources = [
  { url = "`+lz4Old+`", sha256 = "`+digA+`", dest = "lib/lz4", versions = "^2.11" },
  { url = "`+lz4New+`", sha256 = "`+digA+`", dest = "lib/lz4", versions = "^2.12" },
]
`)
	if err != nil {
		t.Fatal(err)
	}
	calls, _, err := buildVersion(t, rec, "3.0.1")
	if err == nil || !strings.Contains(err.Error(), RefusalSourcesVersionUncovered) || !strings.Contains(err.Error(), "3.0.1") || !strings.Contains(err.Error(), "lib/lz4") {
		t.Fatalf("err = %v, want %s naming 3.0.1", err, RefusalSourcesVersionUncovered)
	}
	for _, c := range calls {
		if strings.Contains(c, "lz4") {
			t.Errorf("fetched %s for a version no entry covers", c)
		}
	}
	// A version that does match is still built.
	if _, _, err := buildVersion(t, rec, "2.11.9"); err != nil {
		t.Errorf("2.11.9: %v", err)
	}
}

func TestSourcesVersionsRefuseAnAmbiguousPair(t *testing.T) {
	rec, err := loadHCL(t, `
sources = [
  { url = "`+lz4Old+`", sha256 = "`+digA+`", dest = "lib/lz4", versions = "^2" },
  { url = "`+lz4New+`", sha256 = "`+digA+`", dest = "lib/lz4", versions = ">=2.12" },
]
`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := buildVersion(t, rec, "2.12.1"); err == nil || !strings.Contains(err.Error(), RefusalSourcesAmbiguous) {
		t.Errorf("err = %v, want %s", err, RefusalSourcesAmbiguous)
	}
	// 2.11 is matched by one entry only.
	if _, _, err := buildVersion(t, rec, "2.11.0"); err != nil {
		t.Errorf("2.11.0: %v", err)
	}
	// Unrestricted entries keep today's meaning: the same dest twice is not
	// this refusal's business.
	got, err := selectSources([]source{{url: "a", dest: "."}, {url: "b", dest: "."}}, "1.0", "linux", "x86-64")
	if err != nil || len(got) != 2 {
		t.Errorf("unrestricted pair: %v, %v", got, err)
	}
}

// Plain files share a dest directory: only the same file name collides.
func TestSourcesVersionsPlainFilesCollideOnTheirName(t *testing.T) {
	mk := func(url, v string) source {
		return source{url: url, dest: "dl", file: true, versions: v}
	}
	got, err := selectSourceVersions([]source{mk("https://x/a/one.bin", "^2"), mk("https://x/a/two.bin", "^2")}, "2.1")
	if err != nil || len(got) != 2 {
		t.Errorf("different names: %v, %v", got, err)
	}
	_, err = selectSourceVersions([]source{mk("https://x/a/one.bin", "^2"), mk("https://x/b/one.bin", ">=2")}, "2.1")
	if err == nil || !strings.Contains(err.Error(), RefusalSourcesAmbiguous) {
		t.Errorf("same name: err = %v, want %s", err, RefusalSourcesAmbiguous)
	}
}

// A version that cannot be parsed is refused by name, even against `*`, and a
// constraint that is not a string is refused as such, not as a bad pattern.
func TestSourcesVersionsRefuseWhatCannotBeCompared(t *testing.T) {
	_, err := selectSourceVersions([]source{{url: lz4Old, versions: "*"}}, "")
	if err == nil || !strings.Contains(err.Error(), "cannot be compared") {
		t.Errorf("empty version: err = %v, want cannot be compared", err)
	}
	_, err = extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA, "versions": 2}}, "1.0", "")
	if err == nil || !strings.Contains(err.Error(), "must be a string") {
		t.Errorf("number: err = %v, want must be a string", err)
	}
}

func TestSourcesVersionsRefuseAConstraintThatDoesNotParse(t *testing.T) {
	for _, bad := range []string{"", "latest", "^", ">=", "1.x y", "^2 ^3", "2..", `["^2"]`} {
		v := `"` + bad + `"`
		if strings.HasPrefix(bad, "[") {
			v = bad
		}
		_, err := loadHCL(t, `
sources = [
  { url = "`+lz4Old+`", sha256 = "`+digA+`", versions = `+v+` },
]
`)
		if err == nil {
			t.Errorf("loader accepted versions = %s", v)
		}
		if _, err := extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA, "versions": bad}}, "1.0", ""); err == nil {
			t.Errorf("extraSourcesOf accepted versions %q", bad)
		}
	}
	if _, err := extraSourcesOf([]any{map[string]any{"url": lz4Old, "sha256": digA, "versions": 2}}, "1.0", ""); err == nil {
		t.Error("a number was accepted")
	}
}

// The HCL → YAML → Recipe hop must hand the constraint over as the string the
// author wrote, including spellings YAML would read as something else.
func TestSourcesVersionsSurviveTheLoaderHop(t *testing.T) {
	for _, c := range []string{"2", "*", "=2.11.4", ">=2.12<3", "^2.12 || ^3", "<2.12", "~2.11", "2.10"} {
		rec, err := loadHCL(t, `
sources = [
  { url = "`+lz4Old+`", sha256 = "`+digA+`", versions = "`+c+`" },
]
`)
		if err != nil {
			t.Errorf("%q: %v", c, err)
			continue
		}
		got, err := extraSourcesOf(rec.Sources, "2.11.4", "")
		if err != nil || len(got) != 1 || got[0].versions != c {
			t.Errorf("%q: got %+v, %v", c, got, err)
		}
	}
}

// The loader's grammar and the schema's pattern are one definition written
// twice; this keeps them equal.
func TestSourcesVersionsSchemaPatternIsTheLoadersGrammar(t *testing.T) {
	b, err := os.ReadFile("../schema/package.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs struct {
			SourceObject struct {
				Properties struct {
					Versions struct{ Pattern string }
				}
			}
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Defs.SourceObject.Properties.Versions.Pattern; got != sourceVersionsRE {
		t.Errorf("schema pattern %q != loader grammar %q", got, sourceVersionsRE)
	}
}
