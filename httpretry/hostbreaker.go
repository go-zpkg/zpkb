package httpretry

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// The two defences against ONE unreachable host eating a whole run, shared by
// version resolution (package versions) and source download (package fetch) so
// that there is ONE breaker and ONE mirror rule.
//
// Seed pass 1e spent 90 minutes on `ftp.gnu.org ... i/o timeout` while
// ftpmirror.gnu.org answered; #560 fixed the listings. Seed pass 1f then lost
// ~64 minutes to 24 GNU tarball GETs that went straight to ftp.gnu.org because
// the download path did not know either defence.
//
//  1. Breaker: once a host exhausted its retries on a transport failure, every
//     later request to it in THIS PROCESS fails at once, naming the first
//     failure. In memory only; the next run asks again.
//  2. Mirror: a request for https://ftp.gnu.org/gnu/... that failed to be
//     answered is asked again of GNUMirrorEnv (default https://ftpmirror.gnu.org).
//     A mirror changes WHERE bytes come from, never what is accepted: sources
//     are digest-pinned by the caller against the ORIGINAL URL.

// GNUMirrorEnv names the environment variable that overrides the GNU mirror.
// "off" (or "none") disables the fallback.
const GNUMirrorEnv = "ZPKB_GNU_MIRROR"

// GNUHost is the host whose /gnu/ requests have a mirror.
const GNUHost = "ftp.gnu.org"

const defaultGNUMirror = "https://ftpmirror.gnu.org"

// Breaker remembers, per host, the failure that opened its circuit.
type Breaker struct {
	mu     sync.Mutex
	opened map[string]error
}

// Hosts is the process-wide breaker shared by every HTTP client of zpkb.
var Hosts = &Breaker{}

// Open returns the failure that opened host's circuit, or nil when it is closed.
func (b *Breaker) Open(host string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opened[host]
}

// Trip opens host's circuit with e; the FIRST failure is the one kept.
func (b *Breaker) Trip(host string, e error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.opened == nil {
		b.opened = map[string]error{}
	}
	if _, ok := b.opened[host]; !ok {
		b.opened[host] = e
	}
}

// Reset closes every circuit (tests).
func (b *Breaker) Reset() {
	b.mu.Lock()
	b.opened = nil
	b.mu.Unlock()
}

// GNUMirrorBase is the mirror to ask for a GNU request, "" when disabled.
// getenv is injected so a test needs no process environment.
func GNUMirrorBase(getenv func(string) string) string {
	m := strings.TrimRight(strings.TrimSpace(getenv(GNUMirrorEnv)), "/")
	switch strings.ToLower(m) {
	case "":
		return defaultGNUMirror
	case "off", "none":
		return ""
	}
	return m
}

// GNUMirrorRequest rewrites a request for https://ftp.gnu.org/gnu/... onto the
// mirror; ok is false for any other request or when the fallback is off.
func GNUMirrorRequest(req *http.Request, getenv func(string) string) (*http.Request, bool) {
	if req.URL.Host != GNUHost || !strings.HasPrefix(req.URL.Path, "/gnu/") {
		return nil, false
	}
	// An empty base (fallback off) parses to an empty Host and is refused below.
	mu, err := url.Parse(GNUMirrorBase(getenv))
	if err != nil || mu.Host == "" || mu.Host == GNUHost {
		return nil, false
	}
	m := req.Clone(req.Context())
	u := *req.URL
	u.Scheme, u.Host = mu.Scheme, mu.Host
	u.Path = strings.TrimRight(mu.Path, "/") + u.Path
	m.URL, m.Host = &u, ""
	return m, true
}
