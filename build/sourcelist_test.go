package build

import (
	"reflect"
	"testing"

	"github.com/go-zpkg/zpkb/pantry"
)

func TestRecipeSourceURLs(t *testing.T) {
	extra := func(url string, platforms any) map[string]any { return platSrc(url, platforms) }

	cases := []struct {
		name string
		r    pantry.Recipe
		want []SourceURL
	}{
		{"nothing to fetch", pantry.Recipe{}, nil},
		{"one archive", pantry.Recipe{Distributable: "https://x/v{{version.raw}}.tgz"},
			[]SourceURL{{URL: "https://x/v1.2.3.tgz"}}},
		{"a git source", pantry.Recipe{Distributable: map[string]any{"url": "https://x/r.git", "ref": "v{{version.raw}}"}},
			[]SourceURL{{URL: "https://x/r.git", Git: true}}},
		{"mirrors of one source", pantry.Recipe{Distributable: []any{"https://up/a.tgz", "https://mirror/a.tgz"}},
			[]SourceURL{{URL: "https://up/a.tgz", Mirror: true}, {URL: "https://mirror/a.tgz", Mirror: true}}},
		{"extras follow the distributable, filtered by platform",
			pantry.Recipe{
				Distributable: "https://x/a.tgz",
				Sources: []any{
					extra("https://x/all.tgz", nil),
					extra("https://x/linux.tgz", []any{"linux"}),
					extra("https://x/darwin.tgz", []any{"darwin"}),
				},
			},
			[]SourceURL{{URL: "https://x/a.tgz"}, {URL: "https://x/all.tgz", SHA256: digA}, {URL: "https://x/linux.tgz", SHA256: digA}}},
		{"a pinned digest and a checksum URL are carried",
			pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha256": digA, "sha": "https://x/a.tgz.sha256"}},
			[]SourceURL{{URL: "https://x/a.tgz", SHA256: digA, SHA: "https://x/a.tgz.sha256"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := c.r
			got, err := RecipeSourceURLs(&r, "1.2.3", "v1.2.3", "linux", "x86-64")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestRecipeSourceURLsErrors(t *testing.T) {
	bad := []pantry.Recipe{
		{Distributable: 42},
		{Sources: "not a list"},
		{Sources: []any{platSrc("https://x/a.tgz", []any{"linux"})}},
	}
	for i, r := range bad {
		r := r
		plat := "linux"
		if i == 2 {
			plat = "windows"
		}
		if _, err := RecipeSourceURLs(&r, "1.2.3", "", plat, "x86-64"); err == nil {
			t.Errorf("case %d: accepted", i)
		}
	}
}
