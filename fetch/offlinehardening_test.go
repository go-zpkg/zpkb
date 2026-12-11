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

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }

func TestCopyBoundedReportsAReadError(t *testing.T) {
	var b bytes.Buffer
	if err := copyBounded(&b, failingReader{}, "x"); err == nil || !strings.Contains(err.Error(), "read boom") {
		t.Fatalf("err = %v, want the read error", err)
	}
}

// Every failure between the Lstat and the read of a stored entry is reported,
// never read past: an open that fails, a handle that cannot be stat'ed, a handle
// that is not a regular file (the entry swapped after the Lstat), a read that fails.
func TestStoredEntryFailuresAfterTheLstat(t *testing.T) {
	data := []byte("payload")
	sha := hexOf(data)
	prep := func(t *testing.T) (string, string) {
		restoreSeams(t)
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o755); err != nil {
			t.Fatal(err)
		}
		p := SourcePath(dir, sha)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir, p
	}
	t.Run("open fails", func(t *testing.T) {
		dir, _ := prep(t)
		osOpen = func(string) (*os.File, error) { return nil, errors.New("open boom") }
		if _, err := VerifyStored(dir, sha); err == nil || !strings.Contains(err.Error(), "open boom") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("stat of the handle fails", func(t *testing.T) {
		dir, p := prep(t)
		osOpen = func(string) (*os.File, error) {
			f, err := os.Open(p)
			if err == nil {
				f.Close()
			}
			return f, err
		}
		if _, err := VerifyStored(dir, sha); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the handle is a directory", func(t *testing.T) {
		dir, _ := prep(t)
		osOpen = func(string) (*os.File, error) { return os.Open(t.TempDir()) }
		_, err := VerifyStored(dir, sha)
		if err == nil || !strings.Contains(err.Error(), "is not a regular file") || strings.Contains(err.Error(), "(") {
			t.Errorf("err = %v, want the post-open refusal", err)
		}
	})
	t.Run("the read fails", func(t *testing.T) {
		dir, p := prep(t)
		osOpen = func(string) (*os.File, error) { return os.OpenFile(p, os.O_WRONLY, 0) }
		l := &LocalSources{Dir: dir, Expect: map[string]string{"u": sha}}
		_, _, _, err := l.localToTemp("u")
		if err == nil || !strings.Contains(err.Error(), "fetch: read") {
			t.Errorf("err = %v, want a read failure", err)
		}
	})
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
