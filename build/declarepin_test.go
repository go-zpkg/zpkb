package build

import "testing"

// declarePin hands a recipe's pinned sha256 to the fetcher, and only that: no
// pin, a git checkout, or a nil hook declare nothing.
func TestDeclarePinPassesOnlyRealPins(t *testing.T) {
	got := map[string]string{}
	r := &Runner{DeclarePin: func(u, d string) { got[u] = d }}
	r.declarePin(source{url: "https://ftp.gnu.org/gnu/grep/grep-3.12.tar.xz", sha256: digestA})
	r.declarePin(source{url: "https://example.org/nopin.tar.gz"})
	r.declarePin(source{url: "https://example.org/repo", git: true, sha256: digestA})
	if len(got) != 1 || got["https://ftp.gnu.org/gnu/grep/grep-3.12.tar.xz"] != digestA {
		t.Errorf("declared %v, want only the pinned archive", got)
	}
	(&Runner{}).declarePin(source{url: "u", sha256: digestA}) // nil hook: no panic
}
