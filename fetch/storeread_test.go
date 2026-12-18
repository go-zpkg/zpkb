package fetch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// storeFixture serves an upstream that counts its hits, pins its URL to the
// digest of body, and installs a Store answering with answer.
func storeFixture(t *testing.T, body []byte, answer func(sha string) ([]byte, error)) (url, sha string, upstream *atomic.Int32, asked *[]string) {
	t.Helper()
	upstream = new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstream.Add(1)
		w.Write(body)
	}))
	t.Cleanup(s.Close)
	url = s.URL + "/x.tar.gz"
	sum := sha256.Sum256(body)
	sha = hex.EncodeToString(sum[:])
	DeclarePin(url, sha)
	asked = new([]string)
	Store = func(d string) (string, error) {
		*asked = append(*asked, d)
		data, err := answer(d)
		if err != nil || data == nil {
			return "", err
		}
		f, err := os.CreateTemp(t.TempDir(), "store-*")
		if err != nil {
			t.Fatal(err)
		}
		f.Write(data)
		f.Close()
		return f.Name(), nil
	}
	t.Cleanup(func() { DeclarePin(url, ""); Store = nil; Mirror = nil })
	return url, sha, upstream, asked
}

// A pinned source the store holds is read from the store: the upstream is not
// contacted at all.
func TestStoreHitSkipsTheUpstream(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, sha, upstream, asked := storeFixture(t, body, func(string) ([]byte, error) { return body, nil })

	digest, err := Fetch(url, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if digest != sha {
		t.Errorf("digest = %s, want %s", digest, sha)
	}
	if upstream.Load() != 0 {
		t.Errorf("upstream contacted %d times on a store hit", upstream.Load())
	}
	if len(*asked) != 1 || (*asked)[0] != sha {
		t.Errorf("store asked %v, want [%s]", *asked, sha)
	}
}

// A miss downloads from the upstream and then tells the Mirror hook, which is
// what fills the store.
func TestStoreMissDownloadsThenFills(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, sha, upstream, _ := storeFixture(t, body, func(string) ([]byte, error) { return nil, nil })
	var filled string
	Mirror = func(_, d, _ string) { filled = d }

	if _, err := Fetch(url, t.TempDir(), 1); err != nil {
		t.Fatal(err)
	}
	if upstream.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", upstream.Load())
	}
	if filled != sha {
		t.Errorf("mirror filled %q, want %q", filled, sha)
	}
}

// ⛔ A store answering other bytes than the pinned digest is a refusal: the
// upstream is NOT tried instead, and the wrong bytes are not extracted.
func TestStoreWrongBytesAreRefusedNotReplaced(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, _, upstream, _ := storeFixture(t, body, func(string) ([]byte, error) { return []byte("poisoned"), nil })

	dir := t.TempDir()
	_, err := Fetch(url, dir, 1)
	if !errors.Is(err, ErrSourceDigestMismatch) {
		t.Fatalf("err = %v, want ErrSourceDigestMismatch", err)
	}
	if upstream.Load() != 0 {
		t.Errorf("upstream contacted %d times after a store mismatch: a silent re-download", upstream.Load())
	}
	// The failure names the poisoned tag and the way out.
	if !strings.Contains(err.Error(), " its tag sha256-") || !strings.Contains(err.Error(), "delete that tag") {
		t.Errorf("the refusal does not name the tag and the recovery: %v", err)
	}
}

// A store that fails is the implementation's to report: fetch takes the error
// as a refusal only when Store returns one, so a nil path falls through.
func TestStoreErrorIsARefusal(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, _, _, _ := storeFixture(t, body, func(string) ([]byte, error) { return nil, errors.New("disk full") })
	if _, err := Fetch(url, t.TempDir(), 1); err == nil {
		t.Fatal("a Store error was swallowed")
	}
}

// Only a pinned URL has an address: an unpinned one never reaches the store.
func TestStoreIsNotAskedForAnUnpinnedURL(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, _, upstream, asked := storeFixture(t, body, func(string) ([]byte, error) { return body, nil })
	DeclarePin(url, "")

	if _, err := Fetch(url, t.TempDir(), 1); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 0 {
		t.Errorf("store asked %v for an unpinned URL", *asked)
	}
	if upstream.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", upstream.Load())
	}
}

// A path the store hands back that cannot be hashed is a refusal, not a silent
// fall-through to the upstream.
func TestStoreUnhashableAnswerIsARefusal(t *testing.T) {
	body := gzWrap(t, sampleTar(t))
	url, _, upstream, _ := storeFixture(t, body, func(string) ([]byte, error) { return body, nil })
	dir := t.TempDir()
	Store = func(string) (string, error) { return dir, nil } // a directory: opens, cannot be read
	_, err := Fetch(url, t.TempDir(), 1)
	if err == nil {
		t.Fatal("an unhashable store answer was accepted")
	}
	if errors.Is(err, ErrSourceDigestMismatch) || !strings.Contains(err.Error(), "hash the source store's bytes") {
		t.Errorf("err = %v: an I/O failure must not be reported as a digest mismatch", err)
	}
	if upstream.Load() != 0 {
		t.Errorf("upstream contacted %d times", upstream.Load())
	}
}
