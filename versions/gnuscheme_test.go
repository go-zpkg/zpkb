package versions

import (
	"net"
	"net/http"
	"strings"
	"testing"
)

// A plain-http mirror is never asked, and the listing says why.
func TestGNUListingRefusesAPlainHTTPMirror(t *testing.T) {
	logbuf := breakerEnv(t)
	osGetenv = func(k string) string {
		if k == GNUMirrorEnv {
			return "http://plain.example,https://ok.example"
		}
		return ""
	}
	var asked []string
	httpDo = func(req *http.Request) (*http.Response, error) {
		asked = append(asked, req.URL.Scheme+"://"+req.URL.Host)
		if req.URL.Host == "ok.example" {
			return okResponse(req, "ok"), nil
		}
		return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
	}
	if _, err := httpGet("https://ftp.gnu.org/gnu/m4/"); err != nil {
		t.Fatal(err)
	}
	for _, a := range asked {
		if strings.HasPrefix(a, "http://") {
			t.Errorf("a plain-http mirror was dialled: %v", asked)
		}
	}
	if !strings.Contains(logbuf.String(), "http://plain.example") || !strings.Contains(logbuf.String(), "must be https://") {
		t.Errorf("the refusal is not named: %q", logbuf.String())
	}
}

// FTP.GNU.ORG and ftp.gnu.org:443 are ftp.gnu.org: one circuit, so the second
// spelling does not dial the dead host again, and both reach the chain.
func TestGNUListingHostSpellingsShareOneCircuit(t *testing.T) {
	breakerEnv(t)
	osGetenv = func(k string) string {
		if k == GNUMirrorEnv {
			return "https://ok.example"
		}
		return ""
	}
	var gnuDials int
	httpDo = func(req *http.Request) (*http.Response, error) {
		if strings.EqualFold(req.URL.Hostname(), "ftp.gnu.org") {
			gnuDials++
			return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
		}
		return okResponse(req, "ok"), nil
	}
	for _, u := range []string{"https://FTP.GNU.ORG/gnu/m4/", "https://ftp.gnu.org:443/gnu/sed/"} {
		if body, err := httpGet(u); err != nil || body != "ok" {
			t.Fatalf("%s: body=%q err=%v", u, body, err)
		}
	}
	if gnuDials != 5 { // the first spelling spends its attempts; the second is skipped
		t.Errorf("ftp.gnu.org dialled %d times, want 5 (one circuit for every spelling)", gnuDials)
	}
}
