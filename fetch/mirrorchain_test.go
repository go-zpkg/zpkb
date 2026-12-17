package fetch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/httpretry"
)

func sumHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// TestPinnedSourceFallsThroughTheChainPastADeadMirror is the 2026-12-17 outage:
// ftp.gnu.org does not answer and neither does the first mirror (same network);
// the second, outside the FSF's network, does. The pinned digest accepts it.
func TestPinnedSourceFallsThroughTheChainPastADeadMirror(t *testing.T) {
	body := gzMagic + "from-the-third-mirror"
	dead, _ := mirrorServer(t, "unused")
	live, hits := mirrorServer(t, body)
	deadHost := hostOf(dead.URL)
	dead.Close()
	logbuf := guardEnv(t, dead.URL+","+live.URL)
	DeclarePin(gnuTarball, sumHex(body))
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }

	digest, err := FetchFile(gnuTarball, t.TempDir())
	if err != nil {
		t.Fatalf("FetchFile: %v", err)
	}
	if digest != sumHex(body) {
		t.Errorf("digest %s", digest)
	}
	if hits.Load() != 1 {
		t.Errorf("live mirror hits=%d, want 1", hits.Load())
	}
	if httpretry.Hosts.Open(deadHost) == nil {
		t.Error("the dead mirror has no breaker entry of its own")
	}
	if httpretry.Hosts.Open(hostOf(live.URL)) != nil {
		t.Error("the live mirror's circuit is open")
	}
	if !strings.Contains(logbuf.String(), "from mirror "+hostOf(live.URL)) {
		t.Errorf("the mirror that served is not named on stderr: %q", logbuf.String())
	}
}

// TestUnpinnedSourceDoesNotFallBack: no pinned sha256, no mirror, and the log
// says why.
func TestUnpinnedSourceDoesNotFallBack(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	logbuf := guardEnv(t, srv.URL)
	DeclarePin(gnuTarball, "")
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, err := FetchFile(gnuTarball, t.TempDir()); err == nil {
		t.Fatal("an unpinned source was read from a mirror")
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times for an unpinned source", hits.Load())
	}
	if !strings.Contains(logbuf.String(), "no sha256 is pinned") {
		t.Errorf("the refusal is not logged: %q", logbuf.String())
	}
}

// TestLockedSourceCountsAsPinned: a digest from the source lock is a pin too.
func TestLockedSourceCountsAsPinned(t *testing.T) {
	body := gzMagic + "locked"
	srv, hits := mirrorServer(t, body)
	guardEnv(t, srv.URL)
	DeclarePin(gnuTarball, "")
	old := Local
	Local = &LocalSources{Expect: map[string]string{gnuTarball: sumHex(body)}}
	t.Cleanup(func() { Local = old })
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, err := FetchFile(gnuTarball, t.TempDir()); err != nil {
		t.Fatalf("FetchFile: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("mirror hits=%d, want 1", hits.Load())
	}
}

// TestWrongDigestFromTheMirrorIsRefused: the second mirror serves other bytes.
func TestWrongDigestFromTheMirrorIsRefused(t *testing.T) {
	srv, _ := mirrorServer(t, gzMagic+"EVIL")
	guardEnv(t, srv.URL)
	DeclarePin(gnuTarball, sumHex(gzMagic+"good"))
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	dest := t.TempDir()
	_, err := FetchFile(gnuTarball, dest)
	if !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Fatalf("err=%v, want ErrMirrorDigestMismatch", err)
	}
}

// TestHTTP404FromFSFDoesNotTouchTheChain: only a transport failure falls back.
func TestHTTP404FromFSFDoesNotTouchTheChain(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	guardEnv(t, srv.URL)
	httpGet = func(string) (*http.Response, error) {
		r := okBody("not here")
		r.StatusCode, r.Status = http.StatusNotFound, "404 Not Found"
		return r, nil
	}
	if _, err := FetchFile(gnuTarball, t.TempDir()); err == nil {
		t.Fatal("a 404 was accepted")
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times after a 404", hits.Load())
	}
}

// TestMirrorOffDisablesTheSourceChain.
func TestMirrorOffDisablesTheSourceChain(t *testing.T) {
	srv, hits := mirrorServer(t, gzMagic+"x")
	_ = srv
	guardEnv(t, "off")
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	if _, err := FetchFile(gnuTarball, t.TempDir()); err == nil {
		t.Fatal("a source was fetched with the chain off")
	}
	if hits.Load() != 0 {
		t.Errorf("mirror asked %d times with the chain off", hits.Load())
	}
}

func TestDeclarePinNormalisesAndClears(t *testing.T) {
	const u = "https://ftp.gnu.org/gnu/x/x-1.tar.gz"
	t.Cleanup(func() { DeclarePin(u, "") })
	DeclarePin(u, "  ABCDEF ")
	if d, ok := pinFor(u); !ok || d != "abcdef" {
		t.Errorf("pinFor=%q,%v", d, ok)
	}
	DeclarePin(u, "")
	if _, ok := pinFor(u); ok {
		t.Error("an empty digest did not clear the pin")
	}
}

// checkMirrorBytes holds both sides: bytes that did not come from a mirror pass,
// mirror bytes with no pin are refused, mirror bytes with a pin pass only when
// they match.
func TestCheckMirrorBytesBothSides(t *testing.T) {
	const u = "https://ftp.gnu.org/gnu/x/x-1.tar.gz"
	t.Cleanup(func() { DeclarePin(u, ""); takeViaMirror(u) })
	if err := checkMirrorBytes(u, "aa"); err != nil {
		t.Errorf("bytes not from a mirror refused: %v", err)
	}
	markViaMirror(u, "m")
	if err := checkMirrorBytes(u, "aa"); !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Errorf("unpinned mirror bytes: err=%v, want ErrMirrorDigestMismatch", err)
	}
	DeclarePin(u, "aa")
	markViaMirror(u, "m")
	if err := checkMirrorBytes(u, "aa"); err != nil {
		t.Errorf("matching mirror bytes refused: %v", err)
	}
	markViaMirror(u, "m")
	if err := checkMirrorBytes(u, "bb"); !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Errorf("wrong mirror bytes: err=%v", err)
	}
}

// fromChain reports ok=false when there is nothing to ask, and ok=true with an
// error and no response when every mirror failed.
func TestFromChainResults(t *testing.T) {
	srv, _ := mirrorServer(t, gzMagic+"x")
	guardEnv(t, srv.URL)
	other, _ := http.NewRequest(http.MethodGet, "https://example.org/gnu/x.tar.gz", nil)
	if resp, ok, err := fromChain("https://example.org/gnu/x.tar.gz", other, dialTimeout()); resp != nil || ok || err != nil {
		t.Errorf("non-GNU URL: resp=%v ok=%v err=%v, want nothing to ask", resp, ok, err)
	}
	gnu, _ := http.NewRequest(http.MethodGet, gnuTarball, nil)
	srv.Close()
	resp, ok, err := fromChain(gnuTarball, gnu, dialTimeout())
	if resp != nil || !ok || err == nil {
		t.Errorf("dead chain: resp=%v ok=%v err=%v, want ok with an error", resp, ok, err)
	}
}

// An unpinned URL has want == "" in pinFor; an empty digest must not match it.
func TestCheckMirrorBytesUnpinnedEmptyDigestIsRefused(t *testing.T) {
	const u = "https://ftp.gnu.org/gnu/x/x-2.tar.gz"
	t.Cleanup(func() { takeViaMirror(u) })
	markViaMirror(u, "m")
	if err := checkMirrorBytes(u, ""); !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Errorf("unpinned mirror bytes with empty digest: err=%v, want ErrMirrorDigestMismatch", err)
	}
}
