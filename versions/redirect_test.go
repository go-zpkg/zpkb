package versions

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-zpkg/zpkb/httpretry"
)

// The production listing client must refuse a hop from https to plain http: a
// GNU listing redirected to a third-party mirror is otherwise unprotected.
func TestListingClientRefusesAnHTTPSToHTTPRedirect(t *testing.T) {
	var plain atomic.Int32
	insecure := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { plain.Add(1) }))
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

	req, err := http.NewRequest(http.MethodGet, secure.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := httpDo(req)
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
