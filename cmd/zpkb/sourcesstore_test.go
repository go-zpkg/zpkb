package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// The source store on the LAN zot (go-zpkg/zpkb#127): `zpkb sources --from M
// --to M` reads a digest from the registry first, and a digest it had to
// download is pushed back, so the next runner finds it. These tests drive the
// REAL artifact client against an in-memory registry (miniOCI), not a stub: the
// tag layout, the create-only behaviour and the digest check are what they
// prove.

func storeRun(t *testing.T, lock, dir string, extra ...string) (int, string, string) {
	t.Helper()
	var so, se bytes.Buffer
	code := runSourcesFill(append([]string{"--lock", lock, "--out", dir}, extra...), &so, &se)
	return code, so.String(), se.String()
}

func TestSourcesStoreMissFillsThenHits(t *testing.T) {
	data := []byte("the tarball")
	sha := osrcSHA(data)
	m := newMiniOCI()
	defer m.close()
	lock := writeSidecar(t, oneSourceLock(data))

	// Miss: the store has nothing, the upstream is used, the store is filled.
	calls := stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
	dir1 := t.TempDir()
	code, out, errs := storeRun(t, lock, dir1, "--from", m.base(), "--to", m.base())
	if code != 0 || len(*calls) != 1 || !strings.Contains(out, "1 stored in") {
		t.Fatalf("miss: code %d out %q err %q calls %v", code, out, errs, *calls)
	}
	if ok, err := fetch.VerifyStored(dir1, sha); !ok || err != nil {
		t.Fatalf("miss: not in the local store: %v %v", ok, err)
	}
	if len(m.tags) != 1 || m.tags[0] != artifact.SourceTag(sha) {
		t.Fatalf("the store holds tags %v, want exactly [%s] (no url-<hash> pin: that tag is an UPDATE on a re-run, which the LAN ACL refuses)", m.tags, artifact.SourceTag(sha))
	}

	// Hit: a fresh runner, the upstream is gone, the store answers.
	calls = stubDownload(t, nil)
	dir2 := t.TempDir()
	code, out, errs = storeRun(t, lock, dir2, "--from", m.base(), "--to", m.base())
	if code != 0 || len(*calls) != 0 || !strings.Contains(out, "1 fetched") {
		t.Fatalf("hit: code %d out %q err %q upstream calls %v", code, out, errs, *calls)
	}
	if ok, err := fetch.VerifyStored(dir2, sha); !ok || err != nil {
		t.Fatalf("hit: not in the local store: %v %v", ok, err)
	}
	if len(m.tags) != 1 {
		t.Errorf("a hit wrote to the store: tags %v", m.tags)
	}
}

// Create-only: a second push of a digest the store holds writes nothing. A
// registry whose ACL grants create and not update refuses a re-tag.
func TestSourcesStorePushIsCreateOnly(t *testing.T) {
	data := []byte("once")
	sha := osrcSHA(data)
	m := newMiniOCI()
	defer m.close()
	for i := 0; i < 3; i++ {
		if err := sourcePusher(m.base(), sha, data); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.tags) != 1 {
		t.Fatalf("3 pushes of one digest wrote %d tags: %v", len(m.tags), m.tags)
	}
}

// A digest mismatch is a refusal. Nothing is stored locally, nothing is pushed.
func TestSourcesStoreMismatchRefusedNothingPushed(t *testing.T) {
	data := []byte("the tarball")
	m := newMiniOCI()
	defer m.close()
	lock := writeSidecar(t, oneSourceLock(data))

	t.Run("an upstream that now serves other bytes", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": []byte("changed")})
		code, _, errs := storeRun(t, lock, t.TempDir(), "--from", m.base(), "--to", m.base())
		if code != 1 || !strings.Contains(errs, "SOURCE-DIGEST-MISMATCH") || len(m.tags) != 0 {
			t.Fatalf("code %d err %q tags %v", code, errs, m.tags)
		}
	})
	// The guard that keeps a wrong byte out of the store even if a caller hands
	// the pusher the wrong thing: it is the last line, and the mutation guard
	// below removes it.
	t.Run("the pusher refuses bytes that are not the digest", func(t *testing.T) {
		err := sourcePusher(m.base(), osrcSHA(data), []byte("poisoned"))
		if !errors.Is(err, fetch.ErrSourceDigestMismatch) || len(m.tags) != 0 {
			t.Fatalf("err %v tags %v", err, m.tags)
		}
	})
	t.Run("a store that serves other bytes than its tag", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		stubPuller(t, func(string, string) ([]byte, error) {
			return nil, errors.New("source x: mirror returned bytes hashing to y")
		})
		var pushed atomic.Int32
		prev := sourcePusher
		t.Cleanup(func() { sourcePusher = prev })
		sourcePusher = func(string, string, []byte) error { pushed.Add(1); return nil }
		code, _, errs := storeRun(t, lock, t.TempDir(), "--from", "oci://m/x", "--to", "oci://m/x")
		if code != 1 || !strings.Contains(errs, "SOURCE-DIGEST-MISMATCH") || pushed.Load() != 0 {
			t.Fatalf("code %d err %q pushed %d", code, errs, pushed.Load())
		}
	})
}

// An unreachable store never fails the pass: the upstream serves, the failure
// is loud, and the dead side is tried ONCE, not once per source.
func TestSourcesStoreUnreachableDoesNotFail(t *testing.T) {
	a, b, c := []byte("aaa"), []byte("bbb"), []byte("ccc")
	lk := sourcelock.Lock{Sources: []sourcelock.Source{
		{Project: "a.org", SHA256: osrcSHA(a), URL: "https://x/a.tgz"},
		{Project: "b.org", SHA256: osrcSHA(b), URL: "https://x/b.tgz"},
		{Project: "c.org", SHA256: osrcSHA(c), URL: "https://x/c.tgz"},
	}}
	lock := writeSidecar(t, lk)
	stubDownload(t, map[string][]byte{"https://x/a.tgz": a, "https://x/b.tgz": b, "https://x/c.tgz": c})

	// A real client against a closed port: the actual transport error.
	m := newMiniOCI()
	dead := m.base()
	m.close()

	var reads, writes atomic.Int32
	pull, push := sourcePuller, sourcePusher
	t.Cleanup(func() { sourcePuller, sourcePusher = pull, push })
	sourcePuller = func(mirror, sha string) ([]byte, error) { reads.Add(1); return pull(mirror, sha) }
	sourcePusher = func(mirror, sha string, d []byte) error { writes.Add(1); return push(mirror, sha, d) }

	dir := t.TempDir()
	code, out, errs := storeRun(t, lock, dir, "--from", dead, "--to", dead)
	if code != 0 || !strings.Contains(out, "3 fetched") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	for _, s := range lk.Sources {
		if ok, err := fetch.VerifyStored(dir, s.SHA256); !ok || err != nil {
			t.Errorf("%s not stored locally: %v %v", s.Project, ok, err)
		}
	}
	if reads.Load() != 1 || writes.Load() != 1 {
		t.Errorf("the dead store was tried %d times to read and %d to write, want once each", reads.Load(), writes.Load())
	}
	for _, want := range []string{"WARNING source mirror", "WARNING cannot fill the source store", "unreadable this run"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q (a silent failure looks like an empty store):\n%s", want, errs)
		}
	}
}

// An archive over the bound PullSource would refuse is not pushed (it could
// never be read back), and the run still succeeds.
func TestSourcesStoreOversizeNotPushed(t *testing.T) {
	// Both sides of the bound, and a failed stat is not "oversize".
	for _, c := range []struct {
		size int64
		err  error
		want bool
	}{
		{artifact.MaxSourceBytes, nil, false},
		{artifact.MaxSourceBytes + 1, nil, true},
		{artifact.MaxSourceBytes + 1, os.ErrNotExist, false},
		{0, nil, false},
	} {
		var fi os.FileInfo
		if c.err == nil {
			fi = storeSizedInfo{c.size}
		}
		if got := overStoreBound(fi, c.err); got != c.want {
			t.Errorf("overStoreBound(%d, %v) = %v, want %v", c.size, c.err, got, c.want)
		}
	}
}

// storeSizedInfo is a FileInfo of a chosen size, for bounds too big to write.
type storeSizedInfo struct{ n int64 }

func (s storeSizedInfo) Name() string       { return "big" }
func (s storeSizedInfo) Size() int64        { return s.n }
func (s storeSizedInfo) Mode() os.FileMode  { return 0o644 }
func (s storeSizedInfo) ModTime() time.Time { return time.Time{} }
func (s storeSizedInfo) IsDir() bool        { return false }
func (s storeSizedInfo) Sys() any           { return nil }

// A local store that cannot be written is an error of the run, not a warning,
// and nothing is pushed for bytes that were not kept.
func TestSourcesStoreLocalWriteFailureFailsTheRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	data := []byte("not kept")
	m := newMiniOCI()
	defer m.close()
	lock := writeSidecar(t, oneSourceLock(data))
	stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "sha256"), 0o700)
	code, _, errs := storeRun(t, lock, dir, "--to", m.base())
	if code == 0 || len(m.tags) != 0 {
		t.Fatalf("code %d tags %v err %q: a store that cannot keep the bytes must fail the run", code, m.tags, errs)
	}
}

// The pusher's own failures: a ref that is not oci://, and a registry whose
// existence check errors (it must not push blind).
func TestSourcesStorePusherFailures(t *testing.T) {
	data := []byte("x")
	sha := osrcSHA(data)
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("a non-oci ref crashed the pusher instead of returning an error: %v", r)
			}
		}()
		if err := sourcePusher("https://not-oci/x", sha, data); err == nil {
			t.Error("a non-oci ref was accepted")
		}
	}()
	m := newMiniOCI()
	defer m.close()
	target, _ := url.Parse(m.srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/") && r.Method != "PUT" {
			w.WriteHeader(500)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	if err := sourcePusher("oci://"+strings.TrimPrefix(front.URL, "http://")+"/go-zpkg/artifacts", sha, data); err == nil || len(m.tags) != 0 {
		t.Errorf("an existence check that failed still pushed: err %v tags %v", err, m.tags)
	}
}

// fillMirror itself (not only its helper) refuses an oversize file: nothing is
// pushed and the skip is said.
func TestFillMirrorOversizeNotPushed(t *testing.T) {
	data := []byte("small on disk, big by stat")
	sha := osrcSHA(data)
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	oldStat, oldPush := statFile, sourcePusher
	defer func() { statFile, sourcePusher = oldStat, oldPush }()
	pushes := 0
	sourcePusher = func(string, string, []byte) error { pushes++; return nil }

	for _, c := range []struct {
		size       int64
		wantPushes int
	}{{artifact.MaxSourceBytes + 1, 0}, {artifact.MaxSourceBytes, 1}} {
		pushes = 0
		statFile = func(string) (os.FileInfo, error) { return storeSizedInfo{c.size}, nil }
		var st mirrorHealth
		var log bytes.Buffer
		fillMirror("oci://x", sha, path, &st, &log)
		if pushes != c.wantPushes {
			t.Errorf("size %d: %d pushes, want %d (log %q)", c.size, pushes, c.wantPushes, log.String())
		}
		if c.wantPushes == 0 && (st.pushSkipped != 1 || !strings.Contains(log.String(), "not stored")) {
			t.Errorf("oversize skip not recorded: %+v %q", st, log.String())
		}
	}
}

// The pusher's two early failures, as values: a bad ref is an error (not a nil
// client), and a failed existence check pushes NOTHING (no PUT, no POST).
func TestSourcePusherEarlyFailuresPushNothing(t *testing.T) {
	data := []byte("y")
	sha := osrcSHA(data)
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("a bad ref crashed the pusher instead of returning an error: %v", r)
			}
		}()
		if err := sourcePusher("https://not-oci/x", sha, data); err == nil || !strings.Contains(err.Error(), "oci") {
			t.Errorf("bad ref: err %v", err)
		}
	}()

	var writes atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writes.Add(1)
		}
		w.WriteHeader(500)
	}))
	defer front.Close()
	err := sourcePusher("oci://"+strings.TrimPrefix(front.URL, "http://")+"/go-zpkg/artifacts", sha, data)
	if err == nil || writes.Load() != 0 {
		t.Errorf("existence check failed: err %v, %d write requests", err, writes.Load())
	}
}
