package versions

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// The two defences against ONE unreachable host eating a whole run.
//
// Seed pass 1e (go-zpkg/packages run 46121199899) spent 07:47-09:18 UTC on
// `ftp.gnu.org ... dial tcp 209.51.188.20:443: i/o timeout`: 26 projects, five
// attempts and about three minutes EACH, one after another, and the job timeout
// killed the run before they were built. From that runner ftp.gnu.org timed
// out while ftpmirror.gnu.org answered, so the path was broken, not the host.
//
//  1. A per-host circuit breaker: once a host exhausted its retries on a
//     transport failure, every later request to it in THIS PROCESS fails at
//     once, naming the first failure. It lives in memory and is never persisted:
//     the next run asks again.
//  2. A mirror for GNU listings: a failed https://ftp.gnu.org/gnu/... listing is
//     asked again of GNUMirrorEnv (default https://ftpmirror.gnu.org), and the
//     fallback is logged. Only the LISTING is read from the mirror. The sources
//     a build downloads stay digest-pinned in the recipe, so a mirror cannot
//     change what is built, only which version numbers are offered.

// GNUMirrorEnv names the environment variable that overrides the GNU mirror
// used for ftp.gnu.org version listings. "off" (or "none") disables the fallback.
const GNUMirrorEnv = "ZPKB_GNU_MIRROR"

const (
	gnuHost          = "ftp.gnu.org"
	defaultGNUMirror = "https://ftpmirror.gnu.org"
)

// logw receives the one-line notices (fallback used); a test swaps it.
var logw io.Writer = os.Stderr

// hostBreaker remembers, per host, the failure that opened its circuit.
type hostBreaker struct {
	mu     sync.Mutex
	opened map[string]*TransientError
}

var breaker = &hostBreaker{opened: map[string]*TransientError{}}

// resetHostBreaker closes every circuit (tests).
func resetHostBreaker() {
	breaker.mu.Lock()
	breaker.opened = map[string]*TransientError{}
	breaker.mu.Unlock()
}

func (b *hostBreaker) open(host string) *TransientError {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opened[host]
}

func (b *hostBreaker) trip(host string, e *TransientError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.opened[host]; !ok {
		b.opened[host] = e
	}
}

// gnuMirrorBase is the mirror to ask for a GNU listing, "" when disabled.
func gnuMirrorBase() string {
	m := strings.TrimRight(strings.TrimSpace(osGetenv(GNUMirrorEnv)), "/")
	switch strings.ToLower(m) {
	case "":
		return defaultGNUMirror
	case "off", "none":
		return ""
	}
	return m
}

// gnuMirrorRequest rewrites a request for https://ftp.gnu.org/gnu/... onto the
// mirror; ok is false for any other request or when the fallback is off.
func gnuMirrorRequest(req *http.Request) (*http.Request, bool) {
	if req.URL.Host != gnuHost || !strings.HasPrefix(req.URL.Path, "/gnu/") {
		return nil, false
	}
	// An empty base (fallback off) parses to an empty Host and is refused below.
	mu, err := url.Parse(gnuMirrorBase())
	if err != nil || mu.Host == "" || mu.Host == gnuHost {
		return nil, false
	}
	m := req.Clone(req.Context())
	u := *req.URL
	u.Scheme, u.Host = mu.Scheme, mu.Host
	u.Path = strings.TrimRight(mu.Path, "/") + u.Path
	m.URL, m.Host = &u, ""
	return m, true
}

// withGNUMirror asks the mirror when the request for ftp.gnu.org failed to be
// answered; the original error is kept when the mirror fails too.
func withGNUMirror(req *http.Request, resp *http.Response, err error) (*http.Response, error) {
	if !IsTransient(err) {
		return resp, err
	}
	m, ok := gnuMirrorRequest(req)
	if !ok {
		return resp, err
	}
	mresp, merr := httpDoRetryingHost(m)
	if merr != nil {
		fmt.Fprintf(logw, "versions: GNU mirror %s did not answer either: %v\n", m.URL.Host, merr)
		return resp, err
	}
	if mresp.StatusCode != http.StatusOK {
		mresp.Body.Close()
		fmt.Fprintf(logw, "versions: GNU mirror %s answered %s; keeping %v\n", m.URL.Host, mresp.Status, err)
		return resp, err
	}
	fmt.Fprintf(logw, "versions: %s unreachable (%v); listing read from mirror %s\n", req.URL.Host, err, m.URL.Host)
	return mresp, nil
}
