package httpretry

import (
	"fmt"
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
//     answered is asked again of each mirror of the chain GNUMirrorEnv names
//     (default DefaultGNUMirrors), in order, each with its own breaker entry.
//     A mirror changes WHERE bytes come from, never what is accepted: a source
//     is fetched from a mirror only when the recipe pins its sha256, and the
//     bytes are refused unless they hash to it.

// GNUMirrorEnv names the environment variable that overrides the GNU mirror.
// "off" (or "none") disables the fallback.
const GNUMirrorEnv = "ZPKB_GNU_MIRROR"

// GNUHost is the host whose /gnu/ requests have a mirror.
const GNUHost = "ftp.gnu.org"

// DefaultGNUMirrors is the chain asked, in order, when ZPKB_GNU_MIRROR is unset.
// Seed pass 1f (2026-12-17) showed that ftp.gnu.org AND ftpmirror.gnu.org time
// out together from one runner: both are in the FSF's own network (209.51.188.0/24),
// so a mirror there shares the failure it is meant to cover. The rest of the
// chain is outside it, taken from the official list at
// https://www.gnu.org/prep/ftp.html (read 2026-12-17; each serves /gnu/<project>/):
//
//   - ftpmirror.gnu.org: the FSF redirector, which sends the client to a
//     nearby third-party mirror when the FSF network is reachable;
//   - mirrors.kernel.org: kernel.org, United States;
//   - ftp.fau.de: Friedrich-Alexander-Universitat Erlangen-Nurnberg, Germany.
//
// Each entry is a base URL: scheme, host and an optional path prefix put before
// the request's /gnu/... path.
var DefaultGNUMirrors = []string{
	"https://ftpmirror.gnu.org",
	"https://mirrors.kernel.org",
	"https://ftp.fau.de",
}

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

// GNUMirrorBases is the ordered mirror chain for a GNU request, empty when the
// fallback is off. ZPKB_GNU_MIRROR unset gives DefaultGNUMirrors; "off"/"none"
// gives nothing; otherwise it is a list of base URLs separated by commas or
// white space (a single value, the form of #560, is a list of one and REPLACES
// the default chain). getenv is injected so a test needs no process environment.
func GNUMirrorBases(getenv func(string) string) []string {
	raw := strings.TrimSpace(getenv(GNUMirrorEnv))
	switch strings.ToLower(strings.Trim(raw, "/")) {
	case "":
		return append([]string(nil), DefaultGNUMirrors...)
	case "off", "none":
		return nil
	}
	var out []string
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if f = strings.TrimRight(f, "/"); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// GNUMirrorBase is the first mirror of the chain, "" when disabled.
func GNUMirrorBase(getenv func(string) string) string {
	if b := GNUMirrorBases(getenv); len(b) > 0 {
		return b[0]
	}
	return ""
}

// IsGNURequest reports whether req is for https://ftp.gnu.org/gnu/...: the only
// requests that have mirrors.
func IsGNURequest(req *http.Request) bool {
	// A request that failed to build has no URL; it has no mirrors either.
	return req != nil && req.URL != nil && NormHost(req.URL) == GNUHost && strings.HasPrefix(req.URL.Path, "/gnu/")
}

// NormHost is the host of u as a comparison key: the name without a port,
// lowercased, so "FTP.GNU.ORG" and "ftp.gnu.org:443" are the same host.
func NormHost(u *url.URL) string {
	return strings.ToLower(u.Hostname())
}

// HostKey is the breaker key of u: NormHost, plus ":port" unless the port is
// empty or the scheme's default. Two spellings of one endpoint share a circuit
// ("FTP.GNU.ORG", "ftp.gnu.org:443"); two ports of one machine do not.
func HostKey(u *url.URL) string {
	h, p := NormHost(u), u.Port()
	if p == "" || (p == "443" && u.Scheme == "https") || (p == "80" && u.Scheme == "http") {
		return h
	}
	return h + ":" + p
}

// GNUMirrorRefusals names, one message per entry, each configured mirror that
// is refused: a mirror must be https, because a plain-http listing has no
// integrity check at all and a source's digest would be the only defence.
func GNUMirrorRefusals(getenv func(string) string) []string {
	var out []string
	for _, base := range GNUMirrorBases(getenv) {
		mu, err := url.Parse(base)
		if err != nil || mu.Host == "" {
			out = append(out, fmt.Sprintf("%s: %q is not an absolute URL; ignored", GNUMirrorEnv, base))
			continue
		}
		if !strings.EqualFold(mu.Scheme, "https") {
			out = append(out, fmt.Sprintf("%s: %q refused: a GNU mirror must be https:// (a plain-http listing cannot be verified)", GNUMirrorEnv, base))
		}
	}
	return out
}

// GNUMirrorRequests rewrites a request for https://ftp.gnu.org/gnu/... onto each
// mirror of the chain, in order. An entry that is not an absolute URL, or is
// ftp.gnu.org itself, is skipped; the result is empty for any other request or
// when the fallback is off.
func GNUMirrorRequests(req *http.Request, getenv func(string) string) []*http.Request {
	if !IsGNURequest(req) {
		return nil
	}
	var out []*http.Request
	for _, base := range GNUMirrorBases(getenv) {
		mu, err := url.Parse(base)
		if err != nil || mu.Host == "" || NormHost(mu) == GNUHost || !strings.EqualFold(mu.Scheme, "https") {
			continue
		}
		m := req.Clone(req.Context())
		u := *req.URL
		u.Scheme, u.Host = mu.Scheme, mu.Host
		u.Path = strings.TrimRight(mu.Path, "/") + u.Path
		m.URL, m.Host = &u, ""
		out = append(out, m)
	}
	return out
}

// GNUMirrorRequest is the first request of GNUMirrorRequests; ok is false when
// there is none.
func GNUMirrorRequest(req *http.Request, getenv func(string) string) (*http.Request, bool) {
	if ms := GNUMirrorRequests(req, getenv); len(ms) > 0 {
		return ms[0], true
	}
	return nil, false
}
