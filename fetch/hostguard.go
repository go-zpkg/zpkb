package fetch

import (
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"

	"github.com/go-zpkg/zpkb/httpretry"
)

// Source downloads share the per-host circuit breaker and the GNU mirror rule
// with version resolution (httpretry.Hosts, httpretry.GNUMirrorRequest): one
// implementation. Seed pass 1f lost ~64 minutes to 24 GNU tarball GETs that
// timed out on ftp.gnu.org one after another while ftpmirror.gnu.org answered.
//
// A mirror changes WHERE the bytes come from, never whether they are accepted:
// Pin is consulted by fetchToTemp with the ORIGINAL url and the digest of what
// arrived, so a mirror serving other bytes is refused there.

// osGetenv and logw are seams: the mirror variable and the notices.
var (
	osGetenv           = os.Getenv
	logw     io.Writer = os.Stderr
)

// httpGetGuarded is httpGetRange behind the host breaker and the GNU mirror.
//
//   - A host whose circuit is open is not dialled again: its GNU requests go to
//     the mirror, anything else fails at once with an error that is NOT
//     transient, so download() does not spend its retries on it.
//   - A GNU request that fails to be answered is asked again of the mirror at
//     once, and on success the circuit of ftp.gnu.org opens so the following
//     downloads skip the dial timeout.
func httpGetGuarded(url string, offset int64) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	host := req.URL.Host
	if first := httpretry.Hosts.Open(host); first != nil {
		if m, ok := httpretry.GNUMirrorRequest(req, osGetenv); ok {
			return fromMirror(m, first)
		}
		return nil, skipped(host, first)
	}
	resp, err := httpGetRange(url, offset)
	if err != nil && httpretry.Transient(err, 0) {
		if m, ok := httpretry.GNUMirrorRequest(req, osGetenv); ok {
			if mresp, merr := fromMirror(m, err); merr == nil {
				httpretry.Hosts.Trip(host, err)
				return mresp, nil
			}
		}
	}
	return resp, err
}

// hostOf is the host of a download URL, "" when it does not parse.
func hostOf(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// skipped is the failure of a request not made because the host's circuit is
// open. %v, not %w: wrapping the first failure would make it look transient
// again and send download() back into its retry loop.
func skipped(host string, first error) error {
	return fmt.Errorf("%s skipped, it did not answer earlier in this run (first failure: %v)", host, first)
}

// fromMirror asks the mirror; cause is why the original host is not asked.
func fromMirror(m *http.Request, cause error) (*http.Response, error) {
	mhost := m.URL.Host
	if first := httpretry.Hosts.Open(mhost); first != nil {
		return nil, skipped(mhost, first)
	}
	resp, err := httpDo(m)
	if err != nil {
		if httpretry.Transient(err, 0) {
			httpretry.Hosts.Trip(mhost, err)
		}
		fmt.Fprintf(logw, "fetch: GNU mirror %s did not answer either: %v\n", mhost, err)
		return nil, fmt.Errorf("%v; mirror %s: %v", cause, mhost, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		fmt.Fprintf(logw, "fetch: GNU mirror %s answered %s; keeping %v\n", mhost, resp.Status, cause)
		return nil, fmt.Errorf("%v; mirror %s answered %s", cause, mhost, resp.Status)
	}
	fmt.Fprintf(logw, "fetch: %s unreachable (%v); reading %s from mirror %s\n", httpretry.GNUHost, cause, m.URL.Path, mhost)
	return resp, nil
}
