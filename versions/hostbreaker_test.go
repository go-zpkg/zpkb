package versions

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-zpkg/zpkb/httpretry"
)

// breakerEnv isolates one test: no sleeping, closed circuits, a captured log,
// and the real httpDo restored afterwards.
func breakerEnv(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldSleep, oldDo, oldLog, oldEnv := sleepFn, httpDo, logw, osGetenv
	sleepFn = func(time.Duration) {}
	var buf bytes.Buffer
	logw = &buf
	resetHostBreaker()
	httpretry.ForgetGNUMirrorRefusals()
	t.Cleanup(func() {
		sleepFn, httpDo, logw, osGetenv = oldSleep, oldDo, oldLog, oldEnv
		resetHostBreaker()
	})
	return &buf
}

// deadAddr is a loopback address nothing listens on: every dial is refused.
func deadAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// countingClient dials for real and counts every dial.
func countingClient(dials *int32) *http.Client {
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
			atomic.AddInt32(dials, 1)
			return d.DialContext(ctx, n, a)
		},
	}}
}

// The first lookup spends its attempts; the second to the same host returns at
// once, with no dial, naming the first failure.
func TestBrokenHostFailsAtOnceAfterTheFirstLookup(t *testing.T) {
	breakerEnv(t)
	var dials int32
	httpDo = countingClient(&dials).Do
	url := "http://" + deadAddr(t) + "/gnu/m4/"

	if _, err := httpGet(url); !IsTransient(err) {
		t.Fatalf("first lookup err=%v, want transient", err)
	}
	if int(dials) != httpretry.ResolveAttempts {
		t.Fatalf("first lookup dialled %d times, want %d", dials, httpretry.ResolveAttempts)
	}
	before := dials
	start := time.Now()
	for i := 0; i < 20; i++ {
		_, err := httpGet(url)
		var te *TransientError
		if !IsTransient(err) || !asTransient(err, &te) || !te.Skipped {
			t.Fatalf("lookup %d err=%v, want a skipped TransientError", i, err)
		}
		if !strings.Contains(err.Error(), "first failure") || !strings.Contains(err.Error(), "did not answer after 5 attempt(s)") {
			t.Fatalf("error does not name the first failure: %v", err)
		}
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("20 lookups to a broken host took %v, want at once", elapsed)
	}
	if dials != before {
		t.Errorf("later lookups dialled %d more times, want 0", dials-before)
	}
}

// A different host is not affected by the first host's circuit.
func TestBreakerIsPerHost(t *testing.T) {
	breakerEnv(t)
	var dials int32
	httpDo = countingClient(&dials).Do
	_, _ = httpGet("http://" + deadAddr(t) + "/")
	srv, calls := flakyServer(t, 0, 200)
	if body, err := httpGet(srv.URL); err != nil || body != "ok" || *calls != 1 {
		t.Fatalf("healthy host: body=%q err=%v calls=%d", body, err, *calls)
	}
}

// An answer (404) never opens a circuit.
func TestBreakerIgnoresAnswers(t *testing.T) {
	breakerEnv(t)
	srv, calls := flakyServer(t, 100, 404)
	for i := 0; i < 3; i++ {
		_, _ = httpGet(srv.URL)
	}
	if *calls != 3 {
		t.Errorf("%d requests, want 3 (a 404 is an answer, not a broken host)", *calls)
	}
}

func asTransient(err error, te **TransientError) bool {
	for err != nil {
		if t, ok := err.(*TransientError); ok {
			*te = t
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// tlsMirrors holds the certificate of every TLS mirror a test started: a GNU
// mirror must be https, so the test mirrors are TLS servers and tlsDo trusts
// exactly those certificates.
var tlsMirrors = x509.NewCertPool()

func tlsDo(req *http.Request) (*http.Response, error) {
	return (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: tlsMirrors}}}).Do(req)
}

func tlsMirror(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	tlsMirrors.AddCert(srv.Certificate())
	t.Cleanup(srv.Close)
	return srv
}

// gnuFixture routes ftp.gnu.org to a timeout and everything else to the real
// network (the mirror is a local httptest server).
func gnuFixture(t *testing.T, mirrorURL string) *int32 {
	t.Helper()
	var gnuDials int32
	httpDo = func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == gnuHost {
			atomic.AddInt32(&gnuDials, 1)
			return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
		}
		return tlsDo(req)
	}
	osGetenv = func(k string) string {
		if k == GNUMirrorEnv {
			return mirrorURL
		}
		return ""
	}
	return &gnuDials
}

// An unreachable ftp.gnu.org listing is read from the mirror, and says so.
func TestGNUListingFallsBackToTheMirrorAndLogsIt(t *testing.T) {
	logbuf := breakerEnv(t)
	var path atomic.Value
	mirror := tlsMirror(t, func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		_, _ = w.Write([]byte("m4-1.4.19.tar.xz"))
	})
	gnuFixture(t, mirror.URL)

	body, err := httpGet("https://ftp.gnu.org/gnu/m4/")
	if err != nil || body != "m4-1.4.19.tar.xz" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if p, _ := path.Load().(string); p != "/gnu/m4/" {
		t.Errorf("mirror asked for %q, want /gnu/m4/", p)
	}
	if l := logbuf.String(); !strings.Contains(l, "listing read from mirror") || !strings.Contains(l, "127.0.0.1") {
		t.Errorf("fallback not logged: %q", l)
	}
}

// With the circuit open, later GNU listings go straight to the mirror: no dial
// to ftp.gnu.org at all.
func TestGNUMirrorSkipsTheBrokenHostOnLaterLookups(t *testing.T) {
	breakerEnv(t)
	mirror := tlsMirror(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	dials := gnuFixture(t, mirror.URL)

	if _, err := httpGet("https://ftp.gnu.org/gnu/m4/"); err != nil {
		t.Fatal(err)
	}
	first := atomic.LoadInt32(dials)
	if int(first) != httpretry.ResolveAttempts {
		t.Fatalf("first lookup dialled %d, want %d", first, httpretry.ResolveAttempts)
	}
	for _, p := range []string{"gmp", "sed", "tar"} {
		if _, err := httpGet("https://ftp.gnu.org/gnu/" + p + "/"); err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(dials); got != first {
		t.Errorf("later lookups dialled ftp.gnu.org %d more times, want 0", got-first)
	}
}

// Only /gnu/ listings of ftp.gnu.org fall back; the mirror can be switched off;
// a failing mirror leaves the original error.
func TestGNUMirrorScopeOffAndFailure(t *testing.T) {
	logbuf := breakerEnv(t)
	hit := int32(0)
	mirror := tlsMirror(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hit, 1)
		_, _ = w.Write([]byte("ok"))
	})

	gnuFixture(t, mirror.URL)
	if _, err := httpGet("https://ftp.gnu.org/other/x/"); !IsTransient(err) {
		t.Errorf("non-/gnu/ path: err=%v, want the original failure", err)
	}
	resetHostBreaker()
	gnuFixture(t, "off")
	if _, err := httpGet("https://ftp.gnu.org/gnu/m4/"); !IsTransient(err) {
		t.Errorf("mirror off: err=%v, want the original failure", err)
	}
	if hit != 0 {
		t.Errorf("mirror was asked %d times, want 0", hit)
	}
	resetHostBreaker()
	gnuFixture(t, "https://"+deadAddr(t))
	_, err := httpGet("https://ftp.gnu.org/gnu/m4/")
	if !IsTransient(err) || !strings.Contains(err.Error(), "ftp.gnu.org") {
		t.Errorf("dead mirror: err=%v, want the ftp.gnu.org failure", err)
	}
	if !strings.Contains(logbuf.String(), "did not answer either") {
		t.Errorf("dead mirror not logged: %q", logbuf.String())
	}
}

// The guards of the fallback, one request each: no mirror for a success, for a
// failure that is not "did not answer", for a mirror that is ftp.gnu.org itself
// or not a URL, and a mirror that answers with a non-200 keeps the original error.
func TestGNUMirrorIsAskedOnlyWhenItCanHelp(t *testing.T) {
	logbuf := breakerEnv(t)
	hit := int32(0)
	mirror := tlsMirror(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hit, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	setMirror := func(m string) {
		osGetenv = func(k string) string {
			if k == GNUMirrorEnv {
				return m
			}
			return ""
		}
		resetHostBreaker()
	}
	req := func() *http.Request {
		r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org/gnu/m4/", nil)
		return r
	}

	// A success on ftp.gnu.org never touches the mirror.
	setMirror(mirror.URL)
	httpDo = func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != gnuHost {
			atomic.AddInt32(&hit, 1)
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}
	if resp, err := httpDoRetrying(req()); err != nil || resp.StatusCode != 200 || hit != 0 {
		t.Errorf("success: err=%v hit=%d", err, hit)
	}

	// A non-transient failure (our own side) is not worth a mirror.
	setMirror(mirror.URL)
	httpDo = func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != gnuHost {
			atomic.AddInt32(&hit, 1)
		}
		return nil, errors.New("x509: bad certificate")
	}
	if _, err := httpDoRetrying(req()); err == nil || IsTransient(err) || hit != 0 {
		t.Errorf("non-transient: err=%v hit=%d", err, hit)
	}

	// A mirror that is ftp.gnu.org itself, or not a URL, is no mirror.
	for _, m := range []string{"https://ftp.gnu.org", "://bad", "no-scheme-no-host"} {
		setMirror(m)
		httpDo = func(*http.Request) (*http.Response, error) { return nil, &net.OpError{Op: "dial", Err: timeoutErr{}} }
		if _, err := httpDoRetrying(req()); !IsTransient(err) || hit != 0 {
			t.Errorf("mirror %q: err=%v hit=%d", m, err, hit)
		}
	}

	// A mirror that answers 503 keeps the original failure, and says so.
	setMirror(mirror.URL)
	httpDo = func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == gnuHost {
			return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
		}
		return tlsDo(r)
	}
	logbuf.Reset()
	_, err := httpDoRetrying(req())
	if !IsTransient(err) || !strings.Contains(err.Error(), "ftp.gnu.org") || !strings.Contains(logbuf.String(), "503") {
		t.Errorf("503 mirror: err=%v log=%q", err, logbuf.String())
	}
}

// With the variable unset the mirror is ftpmirror.gnu.org, path and query kept;
// "none" switches it off like "off".
func TestGNUMirrorDefaultsToFtpmirror(t *testing.T) {
	breakerEnv(t)
	osGetenv = func(string) string { return "" }
	r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org/gnu/m4/?C=M", nil)
	m, ok := gnuMirrorRequest(r)
	if !ok || m.URL.String() != "https://ftpmirror.gnu.org/gnu/m4/?C=M" {
		t.Fatalf("default mirror request = %v ok=%v", m, ok)
	}
	osGetenv = func(string) string { return " None/ " }
	if _, ok := gnuMirrorRequest(r); ok {
		t.Error("none did not switch the mirror off")
	}
}
