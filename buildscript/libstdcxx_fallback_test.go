package buildscript

import (
	"slices"
	"testing"
)

// The projects that stand in for libcxx when a build has none: the libstdc++
// runtime and its compiler owner, which the publish writer announces.
func TestLibstdcxxFallbackProjects(t *testing.T) {
	got := LibstdcxxFallbackProjects()
	want := []string{"gnu.org/gcc/libstdcxx", "gnu.org/gcc"}
	if !slices.Equal(got, want) {
		t.Errorf("LibstdcxxFallbackProjects() = %v, want %v", got, want)
	}
}
