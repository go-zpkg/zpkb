package fetch

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/httpretry"
)

// A plain-http mirror is refused, even for a pinned source: the refusal is the
// rule, the digest is not asked to make http safe. The log says so.
func TestPlainHTTPMirrorIsRefusedEvenWhenPinned(t *testing.T) {
	body := gzMagic + "x"
	plain := httpPlainServer(t, body)
	logbuf := guardEnv(t, plain.URL)
	DeclarePin(gnuTarball, sumHex(body))
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, err := FetchFile(gnuTarball, t.TempDir()); err == nil {
		t.Fatal("a plain-http mirror served a source")
	}
	if !strings.Contains(logbuf.String(), "must be https://") || !strings.Contains(logbuf.String(), plain.URL) {
		t.Errorf("the refusal is not named: %q", logbuf.String())
	}
}

// ftp.gnu.org:443 and FTP.GNU.ORG are ftp.gnu.org: one circuit, one chain.
func TestGNUHostSpellingsShareOneCircuitAndTheChain(t *testing.T) {
	body := gzMagic + "spelling"
	srv, hits := mirrorServer(t, body)
	guardEnv(t, srv.URL)
	var dials int
	httpGet = func(string) (*http.Response, error) { dials++; return nil, dialTimeout() }
	for _, u := range []string{
		"https://FTP.GNU.ORG/gnu/grep/grep-3.12.tar.gz",
		"https://ftp.gnu.org:443/gnu/grep/grep-3.12.tar.gz",
	} {
		DeclarePin(u, sumHex(body))
		t.Cleanup(func() { DeclarePin(u, "") })
		resp, err := httpGetGuarded(u, 0)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		resp.Body.Close()
	}
	if dials != 1 {
		t.Errorf("ftp.gnu.org dialled %d times, want 1: its spellings must share one circuit", dials)
	}
	if hits.Load() != 2 {
		t.Errorf("mirror hits=%d, want 2", hits.Load())
	}
	if httpretry.Hosts.Open("ftp.gnu.org") == nil {
		t.Error("the circuit is not keyed on the normalised host")
	}
}
