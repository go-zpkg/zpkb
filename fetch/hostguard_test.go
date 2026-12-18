package fetch

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-zpkg/zpkb/httpretry"
)

const (
	gnuTarball     = "https://ftp.gnu.org/gnu/grep/grep-3.12.tar.gz"
	placeholderPin = "1111111111111111111111111111111111111111111111111111111111111111"
)

// guardEnv isolates one test: closed circuits, a captured log, the mirror
// pointed at base ("" leaves the default), everything restored afterwards.
func guardEnv(t *testing.T, mirror string) *strings.Builder {
	t.Helper()
	oldGet, oldDo, oldEnv, oldLog := httpGet, httpDo, osGetenv, logw
	var buf strings.Builder
	logw = &buf
	// A mirror must be https, so the test mirrors are TLS servers; trust exactly
	// the certificates mirrorServer minted, nothing else.
	httpDo = (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: tlsMirrors}}}).Do
	osGetenv = func(k string) string {
		if k == httpretry.GNUMirrorEnv {
			return mirror
		}
		return ""
	}
	httpretry.Hosts.Reset()
	httpretry.ForgetGNUMirrorRefusals()
	// gnuTarball is pinned by default (a mirror may serve only a pinned source);
	// a test about the unpinned case removes the pin.
	DeclarePin(gnuTarball, placeholderPin)
	t.Cleanup(func() {
		httpGet, httpDo, osGetenv, logw = oldGet, oldDo, oldEnv, oldLog
		httpretry.Hosts.Reset()
		DeclarePin(gnuTarball, "")
		takeViaMirror(gnuTarball)
	})
	return &buf
}

// tlsMirrors holds the certificate of every TLS server a test started.
var tlsMirrors = x509.NewCertPool()

// tlsServer starts a TLS server whose certificate guardEnv's client trusts.
func tlsServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	tlsMirrors.AddCert(srv.Certificate())
	t.Cleanup(srv.Close)
	return srv
}

// httpPlainServer serves body over plain http: the mirror that must be refused.
func httpPlainServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mirrorServer serves body for any path and counts its requests.
func mirrorServer(t *testing.T, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/gnu/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	return srv, &n
}

func dialTimeout() error { return &net.OpError{Op: "dial", Err: timeoutErr{}} }

// TestDownloadGNUFallsBackToTheMirrorAndTripsTheBreaker is pass 1f: ftp.gnu.org
// does not answer, ftpmirror does. The first download asks ftp.gnu.org once and
// is served by the mirror; the second never dials ftp.gnu.org at all.
func TestDownloadGNUFallsBackToTheMirrorAndTripsTheBreaker(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"from-mirror")
	logbuf := guardEnv(t, srv.URL)
	var gnuDials int
	httpGet = func(string) (*http.Response, error) {
		gnuDials++
		return nil, dialTimeout()
	}
	for i := 0; i < 2; i++ {
		path, err := download(gnuTarball)
		if err != nil {
			t.Fatalf("download #%d: %v", i, err)
		}
		b, _ := os.ReadFile(path)
		os.Remove(path)
		if string(b) != gzMagic+"from-mirror" {
			t.Errorf("download #%d body=%q", i, b)
		}
	}
	if gnuDials != 1 {
		t.Errorf("ftp.gnu.org dialled %d times, want 1 (the breaker must skip it afterwards)", gnuDials)
	}
	if hits.Load() != 2 {
		t.Errorf("mirror hits=%d, want 2", hits.Load())
	}
	if !strings.Contains(logbuf.String(), "from mirror") {
		t.Errorf("the fallback is not logged: %q", logbuf.String())
	}
}

// TestDownloadMirrorOffFailsFast: ZPKB_GNU_MIRROR=off disables the fallback; the
// first download spends its retries and trips the breaker, the second fails at
// once without a dial and without being retried.
func TestDownloadMirrorOffFailsFast(t *testing.T) {
	for _, off := range []string{"off", "none"} {
		t.Run(off, func(t *testing.T) {
			srv, hits := mirrorServer(t, gzMagic+"x")
			_ = srv
			guardEnv(t, off)
			var dials int
			httpGet = func(string) (*http.Response, error) {
				dials++
				return nil, dialTimeout()
			}
			if _, err := download(gnuTarball); err == nil {
				t.Fatal("first download succeeded with the host down and the mirror off")
			}
			first := dials
			if first != downloadAttempts {
				t.Errorf("first download dialled %d times, want %d", first, downloadAttempts)
			}
			_, err := download(gnuTarball)
			if err == nil || !strings.Contains(err.Error(), "skipped") {
				t.Fatalf("second download err=%v, want a skipped-host failure", err)
			}
			if dials != first {
				t.Errorf("second download dialled again (%d -> %d)", first, dials)
			}
			if hits.Load() != 0 {
				t.Errorf("mirror asked %d times although it is off", hits.Load())
			}
		})
	}
}

// TestDownloadNonGNUHostIsNotMirrored: a host that is not ftp.gnu.org never goes
// to the GNU mirror; its circuit opens and the next download fails at once.
func TestDownloadNonGNUHostIsNotMirrored(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	guardEnv(t, srv.URL)
	var dials int
	httpGet = func(string) (*http.Response, error) {
		dials++
		return nil, dialTimeout()
	}
	const u = "https://example.org/gnu/grep/grep-3.12.tar.gz"
	if _, err := download(u); err == nil {
		t.Fatal("download succeeded")
	}
	first := dials
	if _, err := download(u); err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Fatalf("second err=%v, want skipped", err)
	}
	if dials != first || hits.Load() != 0 {
		t.Errorf("dials %d->%d, mirror hits %d; want no further dial and no mirror", first, dials, hits.Load())
	}
	// A different host is unaffected by example.org's circuit.
	httpGet = func(string) (*http.Response, error) { return okBody(gzMagic + "ok"), nil }
	path, err := download("https://other.example/x.tar.gz")
	if err != nil {
		t.Fatalf("other host: %v", err)
	}
	os.Remove(path)
}

// TestDownloadMirror404KeepsTheOriginalFailure: a mirror that does not have the
// file is not a source; the original failure is kept, the 404 logged.
func TestDownloadMirror404KeepsTheOriginalFailure(t *testing.T) {
	srv := tlsServer(t, http.NotFoundHandler())
	logbuf := guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	_, err := download(gnuTarball)
	if err == nil || !strings.Contains(err.Error(), "i/o timeout") {
		t.Fatalf("err=%v, want the original timeout kept", err)
	}
	if !strings.Contains(logbuf.String(), "404") {
		t.Errorf("the mirror's 404 is not logged: %q", logbuf.String())
	}
}

// TestFetchFileMirrorWrongBytesAreRefused: the mirror changes where bytes come
// from, never whether they are accepted. The URL once served A; the mirror now
// serves B. Pin is asked with the ORIGINAL url and refuses; the digest FetchFile
// returns is that of what arrived, so a caller comparing it to the recipe's
// digest sees the difference too.
func TestFetchFileMirrorWrongBytesAreRefused(t *testing.T) {
	srv, _ := mirrorServer(t, gzMagic+"EVIL")
	guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	oldPin := Pin
	t.Cleanup(func() { Pin = oldPin })
	const goodDigest = "0000000000000000000000000000000000000000000000000000000000000000"
	DeclarePin(gnuTarball, goodDigest)
	var pinnedURL string
	Pin = func(url, sha string) error {
		pinnedURL = url
		if sha != goodDigest {
			return ErrSourcePinMismatch
		}
		return nil
	}
	dest := t.TempDir()
	digest, err := FetchFile(gnuTarball, dest)
	// The recipe's pin refuses first, before the registry Pin is even asked.
	if !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Fatalf("err=%v, want ErrMirrorDigestMismatch", err)
	}
	if pinnedURL != "" {
		t.Errorf("Pin asked about %q, the mirror's bytes must be refused before", pinnedURL)
	}
	if digest != "" && digest == goodDigest {
		t.Errorf("digest %s must be that of the mirror's bytes", digest)
	}
}

// TestHTTPGetGuardedRefusesAMalformedURL: a URL that does not parse is an
// error before any dial, not a nil request.
func TestHTTPGetGuardedRefusesAMalformedURL(t *testing.T) {
	guardEnv(t, "")
	httpGet = func(string) (*http.Response, error) {
		t.Fatal("dialled a malformed URL")
		return nil, nil
	}
	if resp, err := httpGetGuarded("http://[::1", 0); err == nil {
		resp.Body.Close()
		t.Fatal("a malformed URL was accepted")
	}
}

func TestHostOf(t *testing.T) {
	if got := hostOf("https://ftp.gnu.org/gnu/x.tar.gz"); got != "ftp.gnu.org" {
		t.Errorf("hostOf=%q", got)
	}
	if got := hostOf("http://[::1"); got != "" {
		t.Errorf("hostOf of a malformed URL=%q, want empty", got)
	}
}

// TestGNUMirrorDownToo: ftp.gnu.org and the mirror both fail to answer. The
// error names both, and the mirror's circuit opens so the next request does not
// wait out its dial timeout either.
func TestGNUMirrorDownToo(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	logbuf := guardEnv(t, srv.URL)
	mhost := hostOf(srv.URL)
	srv.Close()
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	_, err := httpGetGuarded(gnuTarball, 0)
	if err == nil {
		t.Fatal("both hosts down, no error")
	}
	if !strings.Contains(err.Error(), "i/o timeout") {
		t.Errorf("err=%v, want the original failure kept", err)
	}
	if !strings.Contains(logbuf.String(), mhost) {
		t.Errorf("the mirror host is not named in the log: %q", logbuf.String())
	}
	if !strings.Contains(logbuf.String(), "did not answer either") {
		t.Errorf("mirror failure not logged: %q", logbuf.String())
	}
	if httpretry.Hosts.Open(mhost) == nil {
		t.Errorf("the mirror's circuit did not open after a transport failure")
	}
	_ = hits
}

// TestGNUAndMirrorCircuitsBothOpenSkipsEverything: with both circuits open
// nothing is dialled and the failure says the mirror was skipped.
func TestGNUAndMirrorCircuitsBothOpenSkipsEverything(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) {
		t.Fatal("dialled a host whose circuit is open")
		return nil, nil
	}
	httpretry.Hosts.Trip(httpretry.GNUHost, dialTimeout())
	httpretry.Hosts.Trip(hostOf(srv.URL), dialTimeout())
	_, err := httpGetGuarded(gnuTarball, 0)
	if err == nil || !strings.Contains(err.Error(), hostOf(srv.URL)+" skipped") {
		t.Fatalf("err=%v, want the mirror skipped", err)
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times with its circuit open", hits.Load())
	}
}
