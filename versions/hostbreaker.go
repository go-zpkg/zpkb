package versions

import (
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/go-zpkg/zpkb/httpretry"
)

// The breaker and the GNU mirror rule live in package httpretry, shared with
// package fetch (source downloads): one implementation. See
// httpretry/hostbreaker.go for the why. Only the LISTING is read from the
// mirror here; the sources a build downloads stay digest-pinned in the recipe.

// GNUMirrorEnv names the environment variable that overrides the GNU mirror
// used for ftp.gnu.org requests. "off" (or "none") disables the fallback.
const GNUMirrorEnv = httpretry.GNUMirrorEnv

const gnuHost = httpretry.GNUHost

// logw receives the one-line notices (fallback used); a test swaps it.
var logw io.Writer = os.Stderr

// resetHostBreaker closes every circuit (tests).
func resetHostBreaker() { httpretry.Hosts.Reset() }

// gnuMirrorBase is the mirror to ask for a GNU listing, "" when disabled.
func gnuMirrorBase() string { return httpretry.GNUMirrorBase(osGetenv) }

// gnuMirrorRequest rewrites a request for https://ftp.gnu.org/gnu/... onto the
// mirror; ok is false for any other request or when the fallback is off.
func gnuMirrorRequest(req *http.Request) (*http.Request, bool) {
	return httpretry.GNUMirrorRequest(req, osGetenv)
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
