package buildscript

import (
	"strings"
	"testing"
)

// The test script appends its dependencies' lib and lib64 to LD_LIBRARY_PATH
// with the build's own loaderPathLine, after the environment is evaluated and
// before the package's own directories are put first.
func TestWrapTestAppendsTheDependenciesLoaderPath(t *testing.T) {
	s := WrapTest(TestWrapOptions{
		UserScript: "perl -v", Package: "perl.org@5.44.0",
		PackagePrefix: "/zpkg/perl.org/v5.44.0-h1",
		LinkPrefixes:  []string{"/zpkg/xcrypt/v4-h2", ""},
		Home:          "/h", Sandbox: "/s", Host: linuxHost(),
	})
	line := loaderPathLine([]string{"/zpkg/xcrypt/v4-h2"})
	if line == "" || !strings.Contains(s, line) {
		t.Fatalf("missing %q in:\n%s", line, s)
	}
	if strings.Index(s, line) > strings.Index(s, `export PATH="/zpkg/perl.org/v5.44.0-h1/bin`) {
		t.Errorf("the dependencies' loader path must come before the package's own directories:\n%s", s)
	}
}

// With no link prefixes the script is what it was.
func TestWrapTestWithoutLinkPrefixesAddsNoLoaderLine(t *testing.T) {
	s := WrapTest(TestWrapOptions{UserScript: "true", Home: "/h", Sandbox: "/s", Host: linuxHost()})
	if strings.Contains(s, "LD_LIBRARY_PATH") {
		t.Errorf("unexpected loader path:\n%s", s)
	}
}
