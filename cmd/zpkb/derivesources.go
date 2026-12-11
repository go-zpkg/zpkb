package main

import (
	"fmt"

	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/pantry"
)

// deriveSources answers, for a locked project, the sources its recipe declares
// at the locked version and tag. A project with no locked tag answers nil (the
// lock's record alone is then used); a recipe that cannot be read is an error.
func deriveSources(tags map[string]build.LockedTag, load func(string) (*pantry.Recipe, error), osn, arch string) func(string) ([]build.SourceURL, error) {
	return func(p string) ([]build.SourceURL, error) {
		lt, ok := tags[p]
		if !ok {
			return nil, nil
		}
		r, err := load(p)
		if err != nil || r == nil {
			return nil, fmt.Errorf("no recipe: %v", err)
		}
		return build.RecipeSourceURLs(r, lt.Version, lt.Tag, osn, arch)
	}
}
