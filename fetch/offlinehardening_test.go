package fetch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An offline run never clones: a git candidate answers OFFLINE-SOURCE-MISSING so
// the runner falls through to the archive candidate instead of reaching out.
func TestFetchGitIsRefusedOffline(t *testing.T) {
	restoreSeams(t)
	withLocal(t, &LocalSources{Dir: t.TempDir(), Offline: true})
	_, err := FetchGit("https://example.invalid/r.git", "v1", t.TempDir())
	if !errors.Is(err, ErrOfflineSourceMissing) {
		t.Fatalf("err = %v, want OFFLINE-SOURCE-MISSING", err)
	}
}

func TestOfflineActive(t *testing.T) {
	t.Cleanup(func() { Local = nil })
	Local = nil
	if OfflineActive() {
		t.Error("active with no store")
	}
	Local = &LocalSources{Dir: t.TempDir()}
	if OfflineActive() {
		t.Error("active for a store that is not offline")
	}
	Local = &LocalSources{Dir: t.TempDir(), Offline: true}
	if !OfflineActive() {
		t.Error("not active for an offline store")
	}
}

// A store is shared with the sandbox: an entry that is a link, or larger than
// the bound, is refused rather than followed or read to the end.
func TestStoredEntriesAreRegularAndBounded(t *testing.T) {
	data := []byte("payload")
	sha := hexOf(data)
	prep := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir, SourcePath(dir, sha)
	}
	t.Run("a symlink is refused", func(t *testing.T) {
		dir, p := prep(t)
		target := filepath.Join(t.TempDir(), "elsewhere")
		os.WriteFile(target, data, 0o644)
		if err := os.Symlink(target, p); err != nil {
			t.Skip("no symlinks here")
		}
		if _, err := VerifyStored(dir, sha); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("VerifyStored followed a link: %v", err)
		}
	})
	t.Run("a directory is refused", func(t *testing.T) {
		dir, p := prep(t)
		os.MkdirAll(p, 0o755)
		if _, err := VerifyStored(dir, sha); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a file over the bound is refused", func(t *testing.T) {
		dir, p := prep(t)
		os.WriteFile(p, data, 0o644)
		prev := MaxStoredSource
		MaxStoredSource = int64(len(data)) - 1
		t.Cleanup(func() { MaxStoredSource = prev })
		if _, err := VerifyStored(dir, sha); err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Errorf("VerifyStored read past the bound: %v", err)
		}
	})
	t.Run("a file at the bound is accepted", func(t *testing.T) {
		dir, p := prep(t)
		os.WriteFile(p, data, 0o644)
		prev := MaxStoredSource
		MaxStoredSource = int64(len(data))
		t.Cleanup(func() { MaxStoredSource = prev })
		if ok, err := VerifyStored(dir, sha); !ok || err != nil {
			t.Errorf("ok=%v err=%v", ok, err)
		}
	})
}

func TestCopyBoundedReportsTheBound(t *testing.T) {
	prev := MaxStoredSource
	MaxStoredSource = 3
	t.Cleanup(func() { MaxStoredSource = prev })
	var b bytes.Buffer
	if err := copyBounded(&b, strings.NewReader("abcd"), "x"); err == nil {
		t.Error("4 bytes accepted under a bound of 3")
	}
}

// DownloadChecked is what `zpkb lock` and `zpkb sources` use: a page served
// with 200 is refused, not recorded as the source's digest.
func TestDownloadCheckedRefusesAPageServedAsAnArchive(t *testing.T) {
	restoreSeams(t)
	s := serve(t, []byte("<!DOCTYPE html><html><body>captcha</body></html>"))
	path, digest, err := DownloadChecked(s.URL + "/x-1.0.tar.gz")
	if err == nil {
		os.Remove(path)
		t.Fatalf("a page was digested as %s", digest)
	}
	if !strings.Contains(err.Error(), "not the archive its name claims") {
		t.Errorf("err = %v", err)
	}
}
