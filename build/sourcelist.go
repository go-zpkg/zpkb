package build

import "github.com/go-zpkg/zpkb/pantry"

// SourceURL is one thing a build would fetch, as `zpkb lock --sources` needs
// to know it.
type SourceURL struct {
	URL string
	// Git is a git checkout: it has a commit, not an archive digest.
	Git bool
	// Mirror marks a candidate of a list-form distributable. Candidates are
	// mirrors of ONE source, so one of them is enough; everything else
	// (Mirror false) is fetched in full.
	Mirror bool
}

// RecipeSourceURLs lists what Build would fetch for recipe at version and tag
// on platform/arch, by the same derivation Build uses (sourcesOf,
// extraSourcesOf, selectSources), so the list cannot drift from the fetches.
func RecipeSourceURLs(r *pantry.Recipe, version, tag, platform, arch string) ([]SourceURL, error) {
	var out []SourceURL
	if r.Distributable != nil {
		srcs, err := sourcesOf(r.Distributable, version, tag)
		if err != nil {
			return nil, err
		}
		for _, s := range srcs {
			out = append(out, SourceURL{URL: s.url, Git: s.git, Mirror: len(srcs) > 1})
		}
	}
	extras, err := extraSourcesOf(r.Sources, version, tag)
	if err != nil {
		return nil, err
	}
	extras, err = selectSources(extras, platform, arch)
	if err != nil {
		return nil, err
	}
	for _, s := range extras {
		out = append(out, SourceURL{URL: s.url})
	}
	return out, nil
}
