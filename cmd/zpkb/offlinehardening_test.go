package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/build"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// The sidecar carries the digest of the lock it was written for.
func TestLockSidecarIsBoundToTheLockBytes(t *testing.T) {
	stubDownload(t, map[string][]byte{"https://x/v1.2.4.tgz": []byte("tarball")})
	p, written := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	out := filepath.Join(t.TempDir(), "l.lock.hcl")
	var so, se bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "-sources", "-o", out, "lib.org"}, &so, &se); code != 0 {
		t.Fatalf("code %d: %s", code, se.String())
	}
	sl, err := sourcelock.Parse((*written)[sourcelock.Path(out)])
	if err != nil {
		t.Fatal(err)
	}
	if want := sourcelock.DigestOf((*written)[out]); sl.LockSHA256 != want {
		t.Errorf("sidecar binds %s, the lock hashes to %s", sl.LockSHA256, want)
	}
}

// A lock rewritten without -sources must not leave the previous lock's sidecar
// beside it: it would describe other pins.
func TestLockWithoutSourcesRemovesTheOldSidecar(t *testing.T) {
	p, _ := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	out := filepath.Join(t.TempDir(), "l.lock.hcl")
	var removed []string
	prev := osRemove
	osRemove = func(name string) error { removed = append(removed, name); return nil }
	t.Cleanup(func() { osRemove = prev })
	var so, se bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "-o", out, "lib.org"}, &so, &se); code != 0 {
		t.Fatalf("code %d: %s", code, se.String())
	}
	if len(removed) != 1 || removed[0] != sourcelock.Path(out) {
		t.Errorf("removed %v, want the sidecar of %s", removed, out)
	}
	// A sidecar that is already absent is not an error; any other failure is.
	osRemove = func(string) error { return os.ErrNotExist }
	if code := runLock([]string{"--recipe-dir", p, "-o", out, "lib.org"}, &so, &se); code != 0 {
		t.Errorf("an absent sidecar failed the lock: %d %s", code, se.String())
	}
	osRemove = func(string) error { return errors.New("read-only") }
	se.Reset()
	if code := runLock([]string{"--recipe-dir", p, "-o", out, "lib.org"}, &so, &se); code != 1 || !strings.Contains(se.String(), "read-only") {
		t.Errorf("code %d: %s", code, se.String())
	}
}

// A lock edited after its sidecar was written is refused, by both consumers.
func TestAStaleSidecarIsRefused(t *testing.T) {
	t.Cleanup(func() { fetch.Local = nil })
	lock := writeSidecar(t, oneSourceLock([]byte("a")))
	if err := os.WriteFile(lock, []byte("# a different lock\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := installLocalSources(lock, t.TempDir(), true); !errors.Is(err, sourcelock.ErrStale) || !strings.Contains(err.Error(), sourcelock.RefusalStale) {
		t.Errorf("installLocalSources: %v", err)
	}
	var so, se bytes.Buffer
	if code := runSourcesFill([]string{"--lock", lock, "--out", t.TempDir()}, &so, &se); code != 2 || !strings.Contains(se.String(), sourcelock.RefusalStale) {
		t.Errorf("sources: code %d: %s", code, se.String())
	}
}

// The lock must not bless bytes the recipe itself would refuse.
func TestLockSourcesChecksWhatTheRecipeDeclares(t *testing.T) {
	good := []byte("a")
	run := func(t *testing.T, r *pantry.Recipe) error {
		stubRecipes(t, map[string]*pantry.Recipe{"a.org": r})
		stubDownload(t, map[string][]byte{"https://x/a.tgz": good})
		_, err := lockSources((*logical.Set)(nil), "", "", "linux", "x86-64", []lockedPin{pin("a.org")})
		return err
	}
	t.Run("a pin that does not match", func(t *testing.T) {
		err := run(t, &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha256": hexN("1")}})
		if !errors.Is(err, build.ErrChecksumMismatch) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a pin that matches", func(t *testing.T) {
		if err := run(t, &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha256": osrcSHA(good)}}); err != nil {
			t.Error(err)
		}
	})
	t.Run("a checksum file that disagrees", func(t *testing.T) {
		prev := sourceDeclaredSHA
		sourceDeclaredSHA = func(string, string) (string, error) { return hexN("2"), nil }
		t.Cleanup(func() { sourceDeclaredSHA = prev })
		err := run(t, &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha": "https://x/a.sha256"}})
		if !errors.Is(err, build.ErrChecksumMismatch) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a checksum file that agrees, and one that cannot be read", func(t *testing.T) {
		prev := sourceDeclaredSHA
		t.Cleanup(func() { sourceDeclaredSHA = prev })
		sourceDeclaredSHA = func(string, string) (string, error) { return osrcSHA(good), nil }
		if err := run(t, &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha": "https://x/a.sha256"}}); err != nil {
			t.Error(err)
		}
		sourceDeclaredSHA = func(string, string) (string, error) { return "", errors.New("no checksum") }
		err := run(t, &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a.tgz", "sha": "https://x/a.sha256"}})
		if err == nil || errors.Is(err, build.ErrChecksumMismatch) || !strings.Contains(err.Error(), "no checksum") {
			t.Errorf("an unreadable checksum file must surface as itself, got %v", err)
		}
	})
}

func TestDeriveSources(t *testing.T) {
	tags := map[string]build.LockedTag{"a.org": {Version: "1.0", Tag: "v1.0"}}
	r := &pantry.Recipe{Distributable: map[string]any{"url": "https://x/a-{{version}}.tgz"}}
	loaded := ""
	load := func(p string) (*pantry.Recipe, error) { loaded = p; return r, nil }
	derive := deriveSources(tags, load, "linux", "x86-64")
	t.Run("an unlocked project is not derived", func(t *testing.T) {
		urls, err := derive("b.org")
		if urls != nil || err != nil || loaded != "" {
			t.Errorf("urls=%v err=%v loaded=%q", urls, err, loaded)
		}
	})
	t.Run("a locked project lists its sources at the locked version", func(t *testing.T) {
		urls, err := derive("a.org")
		if err != nil || len(urls) != 1 || urls[0].URL != "https://x/a-1.0.0.tgz" {
			t.Errorf("urls=%v err=%v", urls, err)
		}
	})
	t.Run("a recipe that cannot be read is an error", func(t *testing.T) {
		bad := deriveSources(tags, func(string) (*pantry.Recipe, error) { return nil, errors.New("gone") }, "linux", "x86-64")
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("an unreadable recipe was dereferenced: %v", p)
			}
		}()
		if _, err := bad("a.org"); err == nil || !strings.Contains(err.Error(), "gone") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a usable recipe returned with an error is still an error", func(t *testing.T) {
		both := deriveSources(tags, func(string) (*pantry.Recipe, error) { return r, errors.New("half read") }, "linux", "x86-64")
		urls, err := both("a.org")
		if err == nil || urls != nil || !strings.Contains(err.Error(), "half read") {
			t.Errorf("urls=%v err=%v", urls, err)
		}
	})
	t.Run("no recipe and no error is still an error", func(t *testing.T) {
		none := deriveSources(tags, func(string) (*pantry.Recipe, error) { return nil, nil }, "linux", "x86-64")
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("a nil recipe was dereferenced: %v", p)
			}
		}()
		if _, err := none("a.org"); err == nil {
			t.Error("a nil recipe was accepted")
		}
	})
}

func TestStoreSourceReportsAnUnwritableStore(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sha256")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Skip("no chmod")
	}
	t.Cleanup(func() { os.Chmod(sub, 0o755) })
	if f, err := os.CreateTemp(sub, "probe"); err == nil {
		f.Close()
		t.Skip("directory permissions are not enforced here (root?)")
	}
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("the temp-file error was ignored and the nil file used: %v", p)
		}
	}()
	if err := storeSource(dir, osrcSHA([]byte("x")), strings.NewReader("x")); err == nil {
		t.Fatal("an unwritable store was not reported")
	}
}

// A store shared with a sandbox: a symlink planted at the old, predictable
// temp name must not be written through.
func TestStoreSourceDoesNotFollowAPlantedLink(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)
	dir := t.TempDir()
	sub := filepath.Join(dir, "sha256")
	os.MkdirAll(sub, 0o755)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("host file"), 0o644)
	if err := os.Symlink(victim, filepath.Join(sub, fmt.Sprintf(".part-%s-%d", sha, os.Getpid()))); err != nil {
		t.Skip("no symlinks here")
	}
	if err := storeSource(dir, sha, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "host file" {
		t.Errorf("the host file was written through a planted link: %q", b)
	}
}

// A mirror that serves other bytes than its address says is a refusal, not a
// reason to ask the upstream; any other mirror failure still falls back.
func TestFillOneMirrorDigestMismatchIsHard(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)
	downloads := stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
	stubPuller(t, func(string, string) ([]byte, error) {
		return nil, errors.New("mirror returned bytes hashing to " + hexN("9"))
	})
	var se bytes.Buffer
	err := fillOne(t.TempDir(), sha, "https://x/a.tgz", "oci://m", &se)
	if !errors.Is(err, fetch.ErrSourceDigestMismatch) {
		t.Errorf("err = %v", err)
	}
	if len(*downloads) != 0 {
		t.Errorf("the upstream was asked after a tampered mirror: %v", *downloads)
	}

	stubPuller(t, func(string, string) ([]byte, error) { return nil, io.ErrUnexpectedEOF })
	if err := fillOne(t.TempDir(), sha, "https://x/a.tgz", "oci://m", &se); err != nil {
		t.Errorf("a mirror outage must fall back: %v", err)
	}
	stubPuller(t, func(string, string) ([]byte, error) { return nil, artifact.ErrSourceAbsent })
	if err := fillOne(t.TempDir(), sha, "https://x/a.tgz", "oci://m", &se); err != nil {
		t.Errorf("an absent source must fall back: %v", err)
	}
}

// The recipe is the authority on what a run will fetch: the lock alone cannot
// say that a git candidate, or an archive the lock lacks, would reach the network.
func TestCheckOfflineSourcesAgainstTheRecipe(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sha256"), 0o755)
	os.WriteFile(fetch.SourcePath(dir, sha), data, 0o644)
	lk := sourcelock.Lock{
		Sources: []sourcelock.Source{{Project: "a.org", SHA256: sha, URL: "https://x/a.tgz"}},
		None:    map[string]bool{},
	}
	derive := func(urls []build.SourceURL, err error) func(string) ([]build.SourceURL, error) {
		return func(string) ([]build.SourceURL, error) { return urls, err }
	}
	arch := build.SourceURL{URL: "https://x/a.tgz"}
	cases := []struct {
		name string
		urls []build.SourceURL
		err  error
		ok   bool
	}{
		{"the lock covers the archive", []build.SourceURL{arch}, nil, true},
		{"a git source the lock hid", []build.SourceURL{arch, {URL: "https://g/r.git", Git: true}}, nil, false},
		{"an extra archive the lock lacks", []build.SourceURL{arch, {URL: "https://x/extra.tgz"}}, nil, false},
		{"a git mirror with no archive mirror", []build.SourceURL{{URL: "https://g/r.git", Git: true, Mirror: true}}, nil, false},
		{"a git mirror beside a locked archive mirror", []build.SourceURL{{URL: "https://g/r.git", Git: true, Mirror: true}, {URL: "https://x/a.tgz", Mirror: true}}, nil, true},
		{"a recipe that cannot be read", nil, errors.New("boom"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkOfflineSources([]string{"a.org"}, lk, dir, derive(c.urls, c.err))
			if c.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.ok && !errors.Is(err, fetch.ErrOfflineSourceMissing) {
				t.Fatalf("err = %v, want OFFLINE-SOURCE-MISSING", err)
			}
		})
	}
}
