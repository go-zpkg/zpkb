package build

import (
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/moustache"
)

func TestLinkPrefixesAreTheResolvedPrefixesWithoutTheLibc(t *testing.T) {
	got := LinkPrefixes([]moustache.Dep{
		{Project: "besser82.github.io/libxcrypt", Path: "/zpkg/libxcrypt/v4.5.2-h"},
		{Project: artifact.GlibcProject, Path: "/zpkg/glibc/v2.44-h"},
		{Project: "empty.org/x"},
	})
	if strings.Join(got, "|") != "/zpkg/libxcrypt/v4.5.2-h" {
		t.Fatalf("LinkPrefixes = %q", got)
	}
}
