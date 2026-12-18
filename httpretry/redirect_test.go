package httpretry

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func hop(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{URL: u}
}

func TestRefuseDowngrade(t *testing.T) {
	cases := []struct {
		name, from, to string
		refused        bool
	}{
		{"https to http", "https://ftpmirror.gnu.org/x", "http://mirror.example/x", true},
		{"https to ftp", "HTTPS://ftpmirror.gnu.org/x", "ftp://mirror.example/x", true},
		{"https to https", "https://ftpmirror.gnu.org/x", "https://mirror.example/x", false},
		{"http to http", "http://a.example/x", "http://b.example/x", false},
		{"http to https", "http://a.example/x", "https://b.example/x", false},
	}
	for _, c := range cases {
		err := RefuseDowngrade(hop(t, c.to), []*http.Request{hop(t, c.from)})
		if c.refused != errors.Is(err, ErrDowngrade) {
			t.Errorf("%s: err = %v, refused want %v", c.name, err, c.refused)
		}
		if !c.refused && err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
		}
	}
}

// Only the hop that leaves https counts, wherever it falls in a chain.
func TestRefuseDowngradeJudgesTheLastHop(t *testing.T) {
	via := []*http.Request{hop(t, "https://a.example/"), hop(t, "http://b.example/")}
	if err := RefuseDowngrade(hop(t, "http://c.example/"), via); err != nil {
		t.Errorf("http to http after an earlier https hop: %v", err)
	}
}

func TestRefuseDowngradeStopsLongChains(t *testing.T) {
	via := make([]*http.Request, maxRedirects)
	for i := range via {
		via[i] = hop(t, "https://a.example/")
	}
	if err := RefuseDowngrade(hop(t, "https://a.example/"), via); err == nil || errors.Is(err, ErrDowngrade) {
		t.Errorf("err = %v, want the redirect limit", err)
	}
	if err := RefuseDowngrade(hop(t, "https://a.example/"), via[:maxRedirects-1]); err != nil {
		t.Errorf("one hop under the limit: %v", err)
	}
}

// End to end, with the real transport: an https server that redirects to http.
func TestClientRefusesAnHTTPSToHTTPRedirect(t *testing.T) {
	var plain atomic.Int32
	insecure := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { plain.Add(1) }))
	defer insecure.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, insecure.URL, http.StatusFound)
	}))
	defer secure.Close()
	pool := x509.NewCertPool()
	pool.AddCert(secure.Certificate())
	c := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: Client.CheckRedirect,
	}
	resp, err := c.Get(secure.URL)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrDowngrade) {
		t.Fatalf("err = %v, want ErrDowngrade", err)
	}
	if plain.Load() != 0 {
		t.Errorf("the plain-http server was reached %d times", plain.Load())
	}
}

func TestRefusalsAreReturnedOncePerProcess(t *testing.T) {
	env := func(string) string { return "http://insecure.example/gnu" }
	ForgetGNUMirrorRefusals()
	t.Cleanup(ForgetGNUMirrorRefusals)
	if got := NewGNUMirrorRefusals(env); len(got) != 1 {
		t.Fatalf("first call = %v, want one refusal", got)
	}
	if got := NewGNUMirrorRefusals(env); len(got) != 0 {
		t.Errorf("second call = %v, want none", got)
	}
	ForgetGNUMirrorRefusals()
	if got := NewGNUMirrorRefusals(env); len(got) != 1 {
		t.Errorf("after Forget = %v, want one refusal", got)
	}
}
