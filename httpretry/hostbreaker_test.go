package httpretry

import (
	"errors"
	"net/http"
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
		"":                       defaultGNUMirror,
		"  ":                     defaultGNUMirror,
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
