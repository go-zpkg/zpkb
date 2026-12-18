package fetch

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-zpkg/zpkb/httpretry"
)

// A GNU URL redirects to third-party mirrors, so "https only" must hold for
// where the bytes come from, not just for the URL we configured: the shared
// client refuses a hop from https to plain http.
func TestDoWithAgentRefusesAnHTTPSToHTTPRedirect(t *testing.T) {
	var plain atomic.Int32
	insecure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plain.Add(1)
		_, _ = w.Write([]byte("BYTES"))
	}))
	defer insecure.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, insecure.URL, http.StatusFound)
	}))
	defer secure.Close()
	pool := x509.NewCertPool()
	pool.AddCert(secure.Certificate())
	old := httpretry.Client.Transport
	httpretry.Client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	defer func() { httpretry.Client.Transport = old }()

	resp, err := getWithAgent(secure.URL)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, httpretry.ErrDowngrade) {
		t.Fatalf("err = %v, want ErrDowngrade", err)
	}
	if plain.Load() != 0 {
		t.Errorf("the plain-http server was reached %d times", plain.Load())
	}
}

// A non-transient failure of ftp.gnu.org (anything but a transport outage) is
// the answer: the signature is not looked for on a mirror.
func TestSignatureNonTransientFailureIsNotSentToTheChain(t *testing.T) {
	srv, hits := mirrorServer(t, "SIG-BYTES")
	guardEnv(t, srv.URL)
	want := errors.New("certificate rejected")
	httpGet = func(string) (*http.Response, error) { return nil, want }
	resp, err := getSignature(gnuTarball + ".sig")
	if resp != nil || err != want {
		t.Errorf("resp=%v err=%v, want the original failure", resp, err)
	}
	if hits.Load() != 0 {
		t.Errorf("the mirror was asked %d times after a non-transient failure", hits.Load())
	}
}

// The refusal to use a mirror is said once per entry, not once per fallback.
func TestMirrorRefusalIsLoggedOncePerEntry(t *testing.T) {
	buf := guardEnv(t, "http://insecure.example/gnu")
	req, _ := http.NewRequest(http.MethodGet, gnuTarball, nil)
	for i := 0; i < 3; i++ {
		_, _, _ = fromChain(gnuTarball, req, dialTimeout())
	}
	if n := strings.Count(buf.String(), "http://insecure.example"); n != 1 {
		t.Errorf("refusal logged %d times, want 1:\n%s", n, buf.String())
	}
}
