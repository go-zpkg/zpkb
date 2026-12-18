package fetch

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A detached signature is read from the GNU chain when ftp.gnu.org does not
// answer, with no recipe pin: the keyring, not a digest, is what judges it.
func TestSignatureFallsBackToTheChainWithoutAPin(t *testing.T) {
	srv, hits := mirrorServer(t, "SIG-BYTES")
	guardEnv(t, srv.URL)
	DeclarePin(gnuTarball, "") // nothing pinned: a source would be refused here
	var gnuDials int
	httpGet = func(string) (*http.Response, error) {
		gnuDials++
		return nil, dialTimeout()
	}
	u, body, err := firstSignature([]string{gnuTarball + ".sig"})
	if err != nil {
		t.Fatalf("firstSignature: %v", err)
	}
	if string(body) != "SIG-BYTES" || !strings.HasSuffix(u, ".sig") {
		t.Errorf("got %q from %q", body, u)
	}
	if gnuDials != 1 || hits.Load() != 1 {
		t.Errorf("ftp.gnu.org dials=%d mirror hits=%d, want 1 and 1", gnuDials, hits.Load())
	}
}

// An HTTP answer from ftp.gnu.org is an answer, not an outage: a 404 must keep
// meaning "no signature published", and the mirror is not asked.
func TestSignature404IsNotAnOutage(t *testing.T) {
	srv, hits := mirrorServer(t, "SIG-BYTES")
	guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	if _, _, err := firstSignature([]string{gnuTarball + ".sig"}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want the 404 reported", err)
	}
	if hits.Load() != 0 {
		t.Errorf("the mirror was asked %d times after a 404", hits.Load())
	}
}

// A signature URL that does not parse cannot be asked of a mirror: the caller
// keeps the failure it had, and nothing panics on the missing request.
func TestSignatureUnparsableURLKeepsItsFailure(t *testing.T) {
	srv, hits := mirrorServer(t, "SIG-BYTES")
	guardEnv(t, srv.URL)
	want := dialTimeout()
	httpGet = func(string) (*http.Response, error) { return nil, want }
	resp, err := getSignature("http://[::1")
	if resp != nil || err != want {
		t.Errorf("resp=%v err=%v, want the original failure", resp, err)
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times for an unparsable URL", hits.Load())
	}
}

// Off means off, and a host that is not ftp.gnu.org is never sent to a GNU mirror.
func TestSignatureChainOffAndForeignHosts(t *testing.T) {
	srv, hits := mirrorServer(t, "SIG-BYTES")
	guardEnv(t, "off")
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, _, err := firstSignature([]string{gnuTarball + ".sig"}); err == nil {
		t.Error("with the chain off, a dead ftp.gnu.org must be an error")
	}
	guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, _, err := firstSignature([]string{"https://example.org/gnu/x.tar.gz.sig"}); err == nil {
		t.Error("a non-GNU signature must not be read from a GNU mirror")
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times", hits.Load())
	}
}
