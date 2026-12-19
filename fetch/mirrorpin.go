package fetch

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// A GNU mirror may serve a source only when the recipe pins the sha256 of that
// source: the digest is what makes a host we did not choose safe to read from.
// Every command that knows the digest declares it here before it fetches
// (DeclarePin): the build runner and `zpkb lock -sources` from the recipe,
// `zpkb sources` from the lock's sidecar. Without a declared pin a download
// falls back to the mirror chain only under the signed-discovery grant.

// ErrMirrorDigestMismatch is returned when bytes read from a GNU mirror do not
// hash to the digest the recipe pins. The bytes are discarded; the next mirror
// is not tried, because a mirror serving other bytes is a reason to look.
var ErrMirrorDigestMismatch = errors.New("fetch: bytes from a GNU mirror do not match the pinned sha256")

var (
	pinMu     sync.Mutex
	pinned    = map[string]string{}
	viaMirror = map[string]string{}
)

// DeclarePin records that url is pinned to sha256hex by its recipe. An empty
// digest removes the pin.
func DeclarePin(url, sha256hex string) {
	pinMu.Lock()
	defer pinMu.Unlock()
	sha256hex = strings.ToLower(strings.TrimSpace(sha256hex))
	if sha256hex == "" {
		delete(pinned, url)
		return
	}
	pinned[url] = sha256hex
}

// pinFor is the digest url is pinned to, by a recipe or by the source lock.
func pinFor(url string) (string, bool) {
	pinMu.Lock()
	d, ok := pinned[url]
	pinMu.Unlock()
	if ok {
		return d, true
	}
	if Local != nil {
		if d, ok := Local.Expect[url]; ok && d != "" {
			return strings.ToLower(d), true
		}
	}
	return "", false
}

// markViaMirror remembers that the bytes of url came from mirror.
func markViaMirror(url, mirror string) {
	pinMu.Lock()
	viaMirror[url] = mirror
	pinMu.Unlock()
}

// takeViaMirror reports, and forgets, the mirror the bytes of url came from.
func takeViaMirror(url string) (string, bool) {
	pinMu.Lock()
	defer pinMu.Unlock()
	m, ok := viaMirror[url]
	delete(viaMirror, url)
	return m, ok
}

// checkMirrorBytes refuses bytes that came from a mirror unless they hash to
// the pin.
func checkMirrorBytes(url, digest string) error {
	mirror, ok := takeViaMirror(url)
	if !ok {
		return nil
	}
	want, pinnedOK := pinFor(url)
	if !pinnedOK {
		return fmt.Errorf("%w: %s read from %s has no pinned sha256", ErrMirrorDigestMismatch, url, mirror)
	}
	if want != digest {
		return fmt.Errorf("%w: %s read from %s hashes to %s, pinned %s", ErrMirrorDigestMismatch, url, mirror, digest, want)
	}
	return nil
}
