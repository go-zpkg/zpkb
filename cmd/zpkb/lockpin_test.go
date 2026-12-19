package main

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/pantry"
)

// recordFetches records, in order, each pin declared to the fetcher and each
// download asked of it.
func recordFetches(t *testing.T, bodies map[string][]byte) *[]string {
	t.Helper()
	stubDownload(t, bodies)
	download, declare := sourceDownload, sourceDeclarePin
	t.Cleanup(func() { sourceDeclarePin = declare })
	var events []string
	sourceDeclarePin = func(url, pin string) { events = append(events, "pin "+url+" "+pin) }
	sourceDownload = func(url string) (string, string, error) {
		events = append(events, "get "+url)
		return download(url)
	}
	return &events
}

// The fetcher accepts a GNU source read from a mirror on its pinned sha256, so
// the recipe's pin must reach it BEFORE the download. `zpkb lock -sources` did
// not declare it, and refused gawk 5.3.2, which its recipe pins, as
// GNU-SIGNER-UNPINNED whenever ftp.gnu.org was unreachable.
func TestLockSourcesDeclaresTheRecipePinBeforeTheDownload(t *testing.T) {
	body := []byte("extra")
	sha := osrcSHA(body)
	stubRecipes(t, map[string]*pantry.Recipe{"a.org": {
		Distributable: "https://x/a.tgz",
		Sources:       []any{map[string]any{"url": "https://x/e.tgz", "sha256": sha}},
	}})
	events := recordFetches(t, map[string][]byte{"https://x/a.tgz": []byte("a"), "https://x/e.tgz": body})
	if _, err := lockSources(nil, "", "", "linux", "x86-64", []lockedPin{pin("a.org")}); err != nil {
		t.Fatal(err)
	}
	// The unpinned source declares an EMPTY pin: it clears one left by another
	// recipe instead of inheriting it.
	want := []string{"pin https://x/a.tgz ", "get https://x/a.tgz", "pin https://x/e.tgz " + sha, "get https://x/e.tgz"}
	if !slices.Equal(*events, want) {
		t.Errorf("events = %q\nwant     %q", *events, want)
	}
}

// `zpkb sources` falls back to the upstream with the digest the lock recorded.
func TestSourcesFillDeclaresTheLockDigestBeforeTheDownload(t *testing.T) {
	body := []byte("a")
	sha := osrcSHA(body)
	events := recordFetches(t, map[string][]byte{"https://x/a.tgz": body})
	var stderr bytes.Buffer
	if err := fillOne(t.TempDir(), sha, "https://x/a.tgz", "", &stderr); err != nil {
		t.Fatal(err)
	}
	if want := []string{"pin https://x/a.tgz " + sha, "get https://x/a.tgz"}; !slices.Equal(*events, want) {
		t.Errorf("events = %q\nwant     %q", *events, want)
	}
}

// The seam is the table the fetcher reads, not a stand-in for it.
func TestSourceDeclarePinIsTheFetchers(t *testing.T) {
	if reflect.ValueOf(sourceDeclarePin).Pointer() != reflect.ValueOf(fetch.DeclarePin).Pointer() {
		t.Error("sourceDeclarePin is not fetch.DeclarePin")
	}
}
