package fetch

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// countingServer counts the requests it gets: an offline run must make none.
func countingServer(t *testing.T, body []byte) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&n, 1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

// storeWith puts data into a fresh store under its own digest and returns the
// store directory and the digest.
func storeWith(t *testing.T, data []byte) (string, string) {
	t.Helper()
	dir := t.TempDir()
	sha := hexOf(data)
	if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SourcePath(dir, sha), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, sha
}

func withLocal(t *testing.T, l *LocalSources) {
	t.Helper()
	Local = l
	t.Cleanup(func() { Local = nil; osCreateTemp = os.CreateTemp })
}

func TestOfflineFetchReadsTheStoreAndNeverTheNetwork(t *testing.T) {
	restoreSeams(t)
	data := gzWrap(t, sampleTar(t))
	srv, hits := countingServer(t, data)
	url := srv.URL + "/x.tar.gz"
	dir, sha := storeWith(t, data)
	withLocal(t, &LocalSources{Dir: dir, Expect: map[string]string{url: sha}, Offline: true})

	dest := t.TempDir()
	got, err := Fetch(url, dest, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != sha {
		t.Errorf("digest %s, want %s", got, sha)
	}
	checkSampleTree(t, dest)
	if *hits != 0 {
		t.Errorf("an offline fetch reached the network %d time(s)", *hits)
	}
}

func TestOfflineRefusals(t *testing.T) {
	restoreSeams(t)
	data := gzWrap(t, sampleTar(t))
	srv, hits := countingServer(t, data)
	url := srv.URL + "/x.tar.gz"
	emptyDir := t.TempDir()

	t.Run("a url the lock does not know", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: emptyDir, Expect: map[string]string{}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, ErrOfflineSourceMissing) || !strings.Contains(err.Error(), "OFFLINE-SOURCE-MISSING") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a source the store does not hold", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: emptyDir, Expect: map[string]string{url: hexOf(data)}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, ErrOfflineSourceMissing) {
			t.Fatalf("got %v", err)
		}
	})
	if *hits != 0 {
		t.Errorf("a refusal reached the network %d time(s)", *hits)
	}
}

func TestOnlineMissFallsBackToTheNetworkAndIsChecked(t *testing.T) {
	restoreSeams(t)
	data := gzWrap(t, sampleTar(t))
	srv, hits := countingServer(t, data)
	url := srv.URL + "/x.tar.gz"

	t.Run("a url the lock does not know is downloaded as before", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: t.TempDir(), Expect: map[string]string{}})
		if _, err := Fetch(url, t.TempDir(), 1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a missing file is downloaded and must match", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: t.TempDir(), Expect: map[string]string{url: hexOf(data)}})
		if _, err := Fetch(url, t.TempDir(), 1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a download that differs from the lock is refused", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: t.TempDir(), Expect: map[string]string{url: strings.Repeat("0", 64)}})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, ErrSourceDigestMismatch) || !strings.Contains(err.Error(), "SOURCE-DIGEST-MISMATCH") {
			t.Fatalf("got %v", err)
		}
	})
	if *hits != 3 {
		t.Errorf("%d downloads, want 3", *hits)
	}
}

func TestLocalSourceRefusals(t *testing.T) {
	restoreSeams(t)
	data := gzWrap(t, sampleTar(t))
	url := "http://example.invalid/x.tar.gz"

	t.Run("a store file that does not hash to its name", func(t *testing.T) {
		dir, sha := storeWith(t, data)
		if err := os.WriteFile(SourcePath(dir, sha), []byte("tampered"), 0o644); err != nil {
			t.Fatal(err)
		}
		withLocal(t, &LocalSources{Dir: dir, Expect: map[string]string{url: sha}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, ErrSourceDigestMismatch) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a digest that is not lowercase hex", func(t *testing.T) {
		withLocal(t, &LocalSources{Dir: t.TempDir(), Expect: map[string]string{url: "../../etc/passwd"}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, errSourceDigestNotHex256) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("a store that cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		// sha256 is a FILE, so opening below it is ENOTDIR, not "absent".
		if err := os.WriteFile(filepath.Join(dir, "sha256"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		withLocal(t, &LocalSources{Dir: dir, Expect: map[string]string{url: hexOf(data)}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if !errors.Is(err, errSourceDirUnreadable) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("an entry that is a directory fails to read", func(t *testing.T) {
		dir := t.TempDir()
		sha := hexOf(data)
		if err := os.MkdirAll(SourcePath(dir, sha), 0o755); err != nil {
			t.Fatal(err)
		}
		withLocal(t, &LocalSources{Dir: dir, Expect: map[string]string{url: sha}, Offline: true})
		_, err := Fetch(url, t.TempDir(), 1)
		if err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("no temp file", func(t *testing.T) {
		dir, sha := storeWith(t, data)
		withLocal(t, &LocalSources{Dir: dir, Expect: map[string]string{url: sha}, Offline: true})
		// A usable-looking (closed) file beside the error, so code that ignored
		// the error fails by assertion below rather than by a nil dereference.
		osCreateTemp = func(d, p string) (*os.File, error) {
			f, err := os.CreateTemp(t.TempDir(), p)
			if err != nil {
				return nil, err
			}
			f.Close()
			return f, errors.New("no temp")
		}
		_, err := Fetch(url, t.TempDir(), 1)
		if err == nil || !strings.Contains(err.Error(), "temp file") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVerifyStored(t *testing.T) {
	restoreSeams(t)
	data := []byte("payload")
	dir, sha := storeWith(t, data)

	if ok, err := VerifyStored(dir, sha); !ok || err != nil {
		t.Errorf("present and right: %v %v", ok, err)
	}
	if ok, err := VerifyStored(dir, hexOf([]byte("absent"))); ok || err != nil {
		t.Errorf("absent: %v %v", ok, err)
	}
	if _, err := VerifyStored(dir, "nothex"); !errors.Is(err, errSourceDigestNotHex256) {
		t.Errorf("not hex: %v", err)
	}
	if err := os.WriteFile(SourcePath(dir, sha), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := VerifyStored(dir, sha); ok || !errors.Is(err, ErrSourceDigestMismatch) {
		t.Errorf("tampered: %v %v", ok, err)
	}
	file := t.TempDir()
	if err := os.WriteFile(filepath.Join(file, "sha256"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyStored(file, sha); !errors.Is(err, errSourceDirUnreadable) {
		t.Errorf("unreadable: %v", err)
	}
}

func TestValidSHA256(t *testing.T) {
	good := strings.Repeat("ab09", 16)
	for s, want := range map[string]bool{
		good:                          true,
		good[:63]:                     false,
		good + "0":                    false,
		strings.ToUpper(good):         false,
		strings.Repeat("g", 64):       false,
		strings.Repeat("/", 64):       false,
		"":                            false,
		strings.Repeat("a", 63) + "`": false,
	} {
		if ValidSHA256(s) != want {
			t.Errorf("ValidSHA256(%q) = %v", s, !want)
		}
	}
}

func TestDownloadExported(t *testing.T) {
	restoreSeams(t)
	srv, _ := countingServer(t, gzWrap(t, sampleTar(t)))
	path, digest, err := Download(srv.URL + "/x.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	if got, _ := sha256File(path); got != digest {
		t.Errorf("digest %s, file hashes to %s", digest, got)
	}

	httpGet = func(string) (*http.Response, error) { return nil, errors.New("boom") }
	if _, _, err := Download("http://example.invalid/x.tar.gz"); err == nil {
		t.Error("a failed download must fail")
	}

	httpGet = getWithAgent
	osOpenHash = func(string) (*os.File, error) { return nil, errors.New("cannot hash") }
	if _, _, err := Download(srv.URL + "/x.tar.gz"); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("an unhashable download must fail: %v", err)
	}
}
