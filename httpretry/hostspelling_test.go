package httpretry

import (
	"net/http"
	"strings"
	"testing"
)

// The same host is the same host however it is spelled: a port, an upper-case
// name. Compared raw, "FTP.GNU.ORG" escaped the GNU rule and "ftp.gnu.org:443"
// was offered as a mirror of itself.
func TestIsGNURequestMatchesTheHostNotItsSpelling(t *testing.T) {
	for _, u := range []string{
		"https://ftp.gnu.org/gnu/grep/x.tar.gz",
		"https://ftp.gnu.org:443/gnu/grep/x.tar.gz",
		"https://FTP.GNU.ORG/gnu/grep/x.tar.gz",
		"https://Ftp.Gnu.Org:443/gnu/grep/x.tar.gz",
	} {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !IsGNURequest(r) {
			t.Errorf("IsGNURequest(%s)=false", u)
		}
		if len(GNUMirrorRequests(r, env("https://a.example"))) != 1 {
			t.Errorf("%s: want one mirror request", u)
		}
	}
	r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org.evil.example/gnu/x", nil)
	if IsGNURequest(r) {
		t.Error("a look-alike host counts as ftp.gnu.org")
	}
}

// A request that failed to build (nil, or without a URL) has no mirrors.
func TestIsGNURequestOfNoRequestIsFalse(t *testing.T) {
	if IsGNURequest(nil) {
		t.Error("nil request taken for a GNU request")
	}
	if IsGNURequest(&http.Request{}) {
		t.Error("request without a URL taken for a GNU request")
	}
	if got := GNUMirrorRequests(nil, func(string) string { return "" }); got != nil {
		t.Errorf("mirrors for a nil request: %v", got)
	}
}

// A breaker key is the host plus any port that is not the scheme's default.
func TestHostKeyDropsOnlyTheDefaultPort(t *testing.T) {
	for u, want := range map[string]string{
		"https://FTP.GNU.ORG/x":     "ftp.gnu.org",
		"https://ftp.gnu.org:443/x": "ftp.gnu.org",
		"http://ftp.gnu.org:80/x":   "ftp.gnu.org",
		"https://127.0.0.1:8443/x":  "127.0.0.1:8443",
		"http://127.0.0.1:443/x":    "127.0.0.1:443",
		"https://127.0.0.1:80/x":    "127.0.0.1:80",
		"https://a.example:8443/x":  "a.example:8443",
	} {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := HostKey(r.URL); got != want {
			t.Errorf("HostKey(%s)=%q, want %q", u, got, want)
		}
	}
}

// An entry that is not an absolute URL is said, not silently dropped.
func TestGNUMirrorRefusalsNamesAnEntryWithoutAHost(t *testing.T) {
	ref := GNUMirrorRefusals(env("mirror.example/gnu,https://ok.example"))
	if len(ref) != 1 || !strings.Contains(ref[0], "not an absolute URL") {
		t.Errorf("refusals = %v, want one 'not an absolute URL'", ref)
	}
}

func TestGNUMirrorChainSkipsFTPGNUOrgInAnySpelling(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org/gnu/bison/", nil)
	ms := GNUMirrorRequests(r, env("https://ftp.gnu.org:443,https://FTP.GNU.ORG/,https://a.example"))
	if len(ms) != 1 || ms[0].URL.Host != "a.example" {
		t.Errorf("got %v, want only a.example", ms)
	}
}

// A plain-http mirror is refused: a listing has no digest, so nothing would
// notice a rewritten one. The refusal is named, never silent.
func TestGNUMirrorChainRefusesPlainHTTP(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org/gnu/bison/", nil)
	e := env("http://plain.example,HTTP://UP.example,https://ok.example")
	ms := GNUMirrorRequests(r, e)
	if len(ms) != 1 || ms[0].URL.Host != "ok.example" {
		t.Fatalf("requests = %v, want only ok.example", ms)
	}
	ref := GNUMirrorRefusals(e)
	if len(ref) != 2 {
		t.Fatalf("refusals = %v, want 2", ref)
	}
	for _, m := range ref {
		if !strings.Contains(m, GNUMirrorEnv) || !strings.Contains(m, "must be https://") {
			t.Errorf("unclear refusal: %q", m)
		}
	}
	if got := GNUMirrorRefusals(env("")); len(got) != 0 {
		t.Errorf("the default chain is refused: %v", got)
	}
	if got := GNUMirrorRefusals(env("off")); len(got) != 0 {
		t.Errorf("off is refused: %v", got)
	}
}
