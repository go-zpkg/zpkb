package build

import (
	"reflect"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/target"
)

// The closure walk (go-zpkg/artifact) and a build (here) read ONE recipe, and
// used to reduce it two ways: a random third pass here, a platform block nested
// in a scope copied through unreduced. Both now call artifact.ReduceDepKeys;
// this is the witness that they cannot drift apart again, across the cases that
// diverged: a scope, a platform block inside a scope, a scope inside a platform
// block, and a collision between scopes.
func TestBuildAndArtifactReduceTheSameMapTheSameWay(t *testing.T) {
	maps := map[string]map[string]any{
		"tk": {
			"tcl-lang.org": "^8",
			">=9":          map[string]any{"tcl-lang.org": "^9"},
			"linux":        map[string]any{"x.org/x11": "^1"},
		},
		"platform inside a scope": {
			"a.org": "1",
			">=2": map[string]any{
				"linux":  map[string]any{"b.org": "x"},
				"darwin": map[string]any{"c.org": "y"},
			},
		},
		"scope inside a platform block": {
			"linux": map[string]any{
				"a.org": "1",
				"<3":    map[string]any{"a.org": "0.9", "d.org": "*"},
			},
		},
		"colliding scopes": {
			"a.org": "1",
			"<5":    map[string]any{"a.org": "2"},
			">=1":   map[string]any{"a.org": "3"},
			"^2":    map[string]any{"a.org": "4"},
		},
		"platform and plain": {
			"a.org":        "1",
			"linux":        map[string]any{"a.org": "2"},
			"linux/x86-64": map[string]any{"a.org": "3"},
		},
	}
	tgts := []target.Target{
		{Platform: "linux", Arch: "x86-64"},
		{Platform: "darwin", Arch: "aarch64"},
	}
	for name, m := range maps {
		for _, tgt := range tgts {
			for _, ver := range []string{"", "1.5", "2.1", "8.6.18", "9.0.4"} {
				for i := 0; i < 20; i++ {
					got := ReduceDepsAt(m, tgt, ver)
					want := artifact.ReduceDeps(m, tgt.Platform, tgt.Arch, ver)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("%s on %s/%s at %q (run %d): build %v, artifact %v",
							name, tgt.Platform, tgt.Arch, ver, i, got, want)
					}
				}
			}
		}
	}
}

// The scope is read against the version being built: tk 8.6.18 asks for tcl ^8.
func TestBuildReadsTheTkScopeAgainstItsVersion(t *testing.T) {
	m := map[string]any{"tcl-lang.org": "^8", ">=9": map[string]any{"tcl-lang.org": "^9"}}
	for ver, want := range map[string]string{"8.6.18": "^8", "9.0.4": "^9"} {
		if got := ReduceDepsAt(m, lin(), ver); got["tcl-lang.org"] != want {
			t.Errorf("tk %s: tcl-lang.org = %q, want %q", ver, got["tcl-lang.org"], want)
		}
	}
}

// A platform block nested in a scope is reduced for the target, not emitted as
// a project called "linux".
func TestBuildReducesAPlatformBlockNestedInAScope(t *testing.T) {
	m := map[string]any{">=2": map[string]any{"linux": map[string]any{"b.org": "x"}}}
	got := ReduceDepsAt(m, lin(), "2.1")
	if !reflect.DeepEqual(got, map[string]string{"b.org": "x"}) {
		t.Errorf("got %v", got)
	}
}
