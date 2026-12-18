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
	host := httpretry.HostKey(req.URL)
	if first := httpretry.Hosts.Open(host); first != nil {
		if mresp, ok, merr := fromChain(url, req, first); ok {
			return mresp, merr
		}
		return nil, skipped(host, first)
	}
	resp, err := httpGetRange(url, offset)
	if err != nil && httpretry.Transient(err, 0) {
		if mresp, ok, merr := fromChain(url, req, err); ok && merr == nil {
			httpretry.Hosts.Trip(host, err)
			return mresp, nil
		}
	}
	return resp, err
}

// fromChain asks each GNU mirror in order for the same path, and only when url
// is pinned to a sha256: the digest, checked by fetchToTemp, is what makes a
// host we did not choose safe. ok is false when there is no chain to ask (not a
// GNU URL, the chain is off, or no pin), so the caller keeps its own failure.
// Every mirror has its own breaker entry; the first answer wins.
func fromChain(url string, req *http.Request, cause error) (resp *http.Response, ok bool, err error) {
	if httpretry.IsGNURequest(req) {
		for _, r := range httpretry.NewGNUMirrorRefusals(osGetenv) {
			fmt.Fprintf(logw, "fetch: %s\n", r)
		}
	}
	reqs := httpretry.GNUMirrorRequests(req, osGetenv)
	if len(reqs) == 0 {
		return nil, false, nil
	}
	if _, pinned := pinFor(url); !pinned && !isDiscovering(url) {
		fmt.Fprintf(logw, "fetch: %s unreachable (%v); no sha256 is pinned for %s, so it is not read from a GNU mirror\n", httpretry.GNUHost, cause, url)
		return nil, false, nil
	}
	var last error
	for _, m := range reqs {
		mresp, merr := fromMirror(m, cause)
		if merr == nil {
			markViaMirror(url, httpretry.HostKey(m.URL))
			return mresp, true, nil
		}
		last = merr
	}
	return nil, true, last
}

// getSignature is httpGet for a detached signature. Unlike a source archive it
// needs no recipe pin to be read from a GNU mirror: the signature is verified
// against the keyring the caller supplied, so a mirror serving other bytes
// fails verification rather than being trusted. Only a transport failure of
// ftp.gnu.org (never an HTTP status) sends it to the chain.
func getSignature(u string) (*http.Response, error) {
	resp, err := httpGet(u)
	if err == nil || !httpretry.Transient(err, 0) {
		return resp, err
	}
	// A URL that does not parse gives a nil request, which has no mirrors.
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for _, m := range httpretry.GNUMirrorRequests(req, osGetenv) {
		if mresp, merr := fromMirror(m, err); merr == nil {
			return mresp, nil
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
	return httpretry.HostKey(u)
}

// skipped is the failure of a request not made because the host's circuit is
// open. %v, not %w: wrapping the first failure would make it look transient
// again and send download() back into its retry loop.
func skipped(host string, first error) error {
	return fmt.Errorf("%s skipped, it did not answer earlier in this run (first failure: %v)", host, first)
}

// fromMirror asks the mirror; cause is why the original host is not asked.
func fromMirror(m *http.Request, cause error) (*http.Response, error) {
	mhost := httpretry.HostKey(m.URL)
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
