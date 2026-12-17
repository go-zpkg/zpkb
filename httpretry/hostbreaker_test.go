package httpretry

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func env(v string) func(string) string {
	return func(k string) string {
		if k != GNUMirrorEnv {
			return "wrong variable " + k
		}
		return v
	}
}

func TestBreakerKeepsTheFirstFailureAndResets(t *testing.T) {
	var b Breaker
	if b.Open("h") != nil {
		t.Fatal("a fresh breaker is open")
	}
	first, second := errors.New("first"), errors.New("second")
	b.Trip("h", first)
	b.Trip("h", second)
	if got := b.Open("h"); got != first {
		t.Errorf("Open=%v, want the FIRST failure", got)
	}
	if b.Open("other") != nil {
		t.Error("another host's circuit is open")
	}
	b.Reset()
	if b.Open("h") != nil {
		t.Error("Reset left a circuit open")
	}
}

func TestGNUMirrorBase(t *testing.T) {
	for in, want := range map[string]string{
		"":                       DefaultGNUMirrors[0],
		"  ":                     DefaultGNUMirrors[0],
		"off":                    "",
		"NONE":                   "",
		"https://m.example/pub/": "https://m.example/pub",
	} {
		if got := GNUMirrorBase(env(in)); got != want {
			t.Errorf("GNUMirrorBase(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestGNUMirrorRequest(t *testing.T) {
	get := func(u string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const gnu = "https://ftp.gnu.org/gnu/grep/grep-3.12.tar.gz"

	m, ok := GNUMirrorRequest(get(gnu), env(""))
	if !ok || m.URL.String() != "https://ftpmirror.gnu.org/gnu/grep/grep-3.12.tar.gz" {
		t.Fatalf("default mirror: ok=%v url=%v", ok, m.URL)
	}
	m, ok = GNUMirrorRequest(get(gnu), env("https://m.example/pub"))
	if !ok || m.URL.String() != "https://m.example/pub/gnu/grep/grep-3.12.tar.gz" {
		t.Fatalf("mirror with a path: ok=%v url=%v", ok, m.URL)
	}
	if orig := get(gnu); func() bool { GNUMirrorRequest(orig, env("")); return orig.URL.Host != GNUHost }() {
		t.Error("the original request was modified")
	}

	for name, c := range map[string]struct {
		url, mirror string
	}{
		"other host":          {"https://example.org/gnu/x.tar.gz", ""},
		"not under /gnu/":     {"https://ftp.gnu.org/other/x.tar.gz", ""},
		"mirror off":          {gnu, "off"},
		"mirror unparseable":  {gnu, "http://[::1"},
		"mirror is gnu":       {gnu, "https://ftp.gnu.org"},
		"mirror without host": {gnu, "/just/a/path"},
	} {
		if m, ok := GNUMirrorRequest(get(c.url), env(c.mirror)); ok || m != nil {
			t.Errorf("%s: got a mirror request %v", name, m)
		}
	}
}

// The default chain leaves the FSF network: seed pass 1f lost ftp.gnu.org AND
// ftpmirror.gnu.org together (one /24), so at least one entry must be elsewhere.
func TestDefaultGNUMirrorChainLeavesTheFSFNetwork(t *testing.T) {
	got := GNUMirrorBases(env(""))
	if len(got) < 2 || got[0] != "https://ftpmirror.gnu.org" {
		t.Fatalf("default chain = %v, want ftpmirror.gnu.org then at least one more", got)
	}
	outside := 0
	for _, b := range got {
		if !strings.HasSuffix(b, ".gnu.org") {
			outside++
		}
	}
	if outside == 0 {
		t.Errorf("every default mirror is under gnu.org: %v", got)
	}
}

func TestGNUMirrorBasesListForms(t *testing.T) {
	for in, want := range map[string]string{
		"off":                "",
		" None ":             "",
		"https://a.example/": "https://a.example",
		"https://a.example,https://b.example/pub": "https://a.example https://b.example/pub",
		"https://a.example  https://b.example\n,": "https://a.example https://b.example",
	} {
		if got := strings.Join(GNUMirrorBases(env(in)), " "); got != want {
			t.Errorf("GNUMirrorBases(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestGNUMirrorRequestsKeepsOrderAndSkipsBadEntries(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "https://ftp.gnu.org/gnu/bison/?C=M", nil)
	ms := GNUMirrorRequests(r, env("https://ftp.gnu.org,nohost,https://a.example,https://b.example/pub"))
	var got []string
	for _, m := range ms {
		got = append(got, m.URL.String())
	}
	want := "https://a.example/gnu/bison/?C=M https://b.example/pub/gnu/bison/?C=M"
	if strings.Join(got, " ") != want {
		t.Errorf("requests = %v, want %s", got, want)
	}
}
