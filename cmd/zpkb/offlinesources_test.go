package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/logical"
	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/sourcelock"
)

func osrcSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// stubDownload replaces the download seam: a URL in bodies "downloads" to a
// temp file holding its body, any other URL fails. It returns the URLs asked.
func stubDownload(t *testing.T, bodies map[string][]byte) *[]string {
	t.Helper()
	prev := sourceDownload
	t.Cleanup(func() { sourceDownload = prev })
	var calls []string
	sourceDownload = func(url string) (string, string, error) {
		calls = append(calls, url)
		b, ok := bodies[url]
		if !ok {
			return "", "", errors.New("404 " + url)
		}
		p := filepath.Join(t.TempDir(), "dl")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p, osrcSHA(b), nil
	}
	return &calls
}

func stubRecipes(t *testing.T, recipes map[string]*pantry.Recipe) {
	t.Helper()
	prev := recipeLoader
	t.Cleanup(func() { recipeLoader = prev })
	recipeLoader = func(_ *logical.Set, _, _, proj string) (*pantry.Recipe, string, error) {
		r, ok := recipes[proj]
		if !ok {
			return nil, "", errors.New("no such recipe")
		}
		return r, "", nil
	}
}

func pin(project string) lockedPin {
	return lockedPin{Project: project, Version: "1.2.3", Tag: "v1.2.3"}
}

func hexN(c string) string { return strings.Repeat(c, 64) }

// A mirror whose source fails authentication is a refusal, not an outage: the
// next mirror is NOT tried in its place, so a hostile first mirror cannot make
// lock fall through to whatever answers next.
func TestLockSourcesStopsOnAnAuthenticityRefusal(t *testing.T) {
	for _, refusal := range []error{fetch.ErrGNUSigUnverified, fetch.ErrGNUSignerUnpinned, fetch.ErrMirrorDigestMismatch} {
		stubRecipes(t, map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{"https://up/m.tgz", "https://mirror/m.tgz"}}})
		prev := sourceDownload
		var calls []string
		sourceDownload = func(url string) (string, string, error) {
			calls = append(calls, url)
			return "", "", fmt.Errorf("refused: %w", refusal)
		}
		_, err := lockSources(nil, "", "", "linux", "x86-64", []lockedPin{pin("a.org")})
		sourceDownload = prev
		if !errors.Is(err, refusal) || len(calls) != 1 {
			t.Errorf("%v: err = %v, calls = %v; want the refusal after ONE download", refusal, err, calls)
		}
	}
}

func TestLockSources(t *testing.T) {
	body := map[string][]byte{
		"https://x/a.tgz": []byte("a"), "https://up/m.tgz": []byte("m"), "https://mirror/m.tgz": []byte("m2"),
		"https://x/e.tgz": []byte("e"),
	}
	gitDist := map[string]any{"url": "https://g/r.git", "ref": "v1"}
	cases := []struct {
		name    string
		recipes map[string]*pantry.Recipe
		pins    []string
		down    map[string][]byte
		check   func(t *testing.T, l sourcelock.Lock, calls []string)
		wantErr string
	}{
		{"a recipe that is missing", map[string]*pantry.Recipe{}, []string{"a.org"}, body, nil, "no recipe"},
		{"a recipe whose sources cannot be listed", map[string]*pantry.Recipe{"a.org": {Distributable: 42}}, []string{"a.org"}, body, nil, "a.org@1.2.3"},
		{"nothing to fetch", map[string]*pantry.Recipe{"a.org": {}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if !l.None["a.org"] || len(l.Sources) != 0 {
					t.Errorf("%+v", l)
				}
			}, ""},
		{"a git source", map[string]*pantry.Recipe{"a.org": {Distributable: gitDist}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if len(l.Git["a.org"]) != 1 {
					t.Errorf("%+v", l)
				}
			}, ""},
		{"one archive, downloaded once for two projects", map[string]*pantry.Recipe{
			"a.org": {Distributable: "https://x/a.tgz"}, "b.org": {Distributable: "https://x/a.tgz"}},
			[]string{"a.org", "b.org"}, body,
			func(t *testing.T, l sourcelock.Lock, calls []string) {
				if len(l.Sources) != 2 || len(calls) != 1 {
					t.Errorf("%+v %v", l.Sources, calls)
				}
			}, ""},
		{"an archive that cannot be fetched", map[string]*pantry.Recipe{"a.org": {Distributable: "https://x/gone.tgz"}}, []string{"a.org"}, body, nil, "https://x/gone.tgz"},
		{"the first mirror answers, the second is not asked", map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{"https://up/m.tgz", "https://mirror/m.tgz"}}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, calls []string) {
				if len(l.Sources) != 1 || l.Sources[0].URL != "https://up/m.tgz" || len(calls) != 1 {
					t.Errorf("%+v %v", l.Sources, calls)
				}
			}, ""},
		{"the first mirror is down, the second answers", map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{"https://down/m.tgz", "https://mirror/m.tgz"}}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if len(l.Sources) != 1 || l.Sources[0].URL != "https://mirror/m.tgz" {
					t.Errorf("%+v", l.Sources)
				}
			}, ""},
		{"no mirror answers", map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{"https://down/1.tgz", "https://down/2.tgz"}}}, []string{"a.org"}, body, nil, "no mirror answered"},
		{"a git mirror makes a silent archive mirror acceptable", map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{map[string]any{"url": "https://g/r.git", "ref": "v1"}, "https://down/1.tgz"}}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if len(l.Git["a.org"]) != 1 || len(l.Sources) != 0 {
					t.Errorf("%+v", l)
				}
			}, ""},
		{"an answering archive mirror stands in for a git one", map[string]*pantry.Recipe{
			"a.org": {Distributable: []any{map[string]any{"url": "https://g/r.git", "ref": "v1"}, "https://x/a.tgz"}}}, []string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if len(l.Git["a.org"]) != 0 || len(l.Sources) != 1 {
					t.Errorf("%+v", l)
				}
			}, ""},
		{"an extra source is fetched in full", map[string]*pantry.Recipe{
			"a.org": {Distributable: "https://x/a.tgz", Sources: []any{map[string]any{"url": "https://x/e.tgz", "sha256": osrcSHA([]byte("e"))}}}},
			[]string{"a.org"}, body,
			func(t *testing.T, l sourcelock.Lock, _ []string) {
				if len(l.Sources) != 2 {
					t.Errorf("%+v", l.Sources)
				}
			}, ""},
		{"an extra source that cannot be fetched", map[string]*pantry.Recipe{
			"a.org": {Sources: []any{map[string]any{"url": "https://x/gone.tgz", "sha256": hexN("1")}}}}, []string{"a.org"}, body, nil, "https://x/gone.tgz"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubRecipes(t, c.recipes)
			calls := stubDownload(t, c.down)
			var pins []lockedPin
			for _, p := range c.pins {
				pins = append(pins, pin(p))
			}
			// A panic here is a failed assertion of this case, not a crash of the suite.
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("lockSources panicked: %v", p)
				}
			}()
			l, err := lockSources(nil, "", "", "linux", "x86-64", pins)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, l, *calls)
		})
	}
}

// A loader that returns a usable recipe WITH an error is still a refusal: the
// error alone decides, not the absence of a recipe.
func TestLockSourcesRefusesALoaderError(t *testing.T) {
	prev := recipeLoader
	t.Cleanup(func() { recipeLoader = prev })
	recipeLoader = func(*logical.Set, string, string, string) (*pantry.Recipe, string, error) {
		return &pantry.Recipe{Distributable: "https://x/a.tgz"}, "", errors.New("the pantry is unreadable")
	}
	stubDownload(t, map[string][]byte{"https://x/a.tgz": []byte("a")})
	_, err := lockSources(nil, "", "", "linux", "amd64", []lockedPin{pin("a.org")})
	if err == nil || !strings.Contains(err.Error(), "the pantry is unreadable") {
		t.Errorf("err = %v", err)
	}
}

// A loader that finds no recipe (nil, with or without an error) is refused with
// "no recipe" naming the project, never dereferenced.
func TestLockSourcesRefusesAMissingRecipe(t *testing.T) {
	prev := recipeLoader
	t.Cleanup(func() { recipeLoader = prev })
	for name, loadErr := range map[string]error{"nil error": nil, "an error": errors.New("not in the pantry")} {
		recipeLoader = func(*logical.Set, string, string, string) (*pantry.Recipe, string, error) {
			return nil, "", loadErr
		}
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s: the missing recipe was dereferenced: %v", name, p)
				}
			}()
			_, err := lockSources(nil, "", "", "linux", "amd64", []lockedPin{pin("a.org")})
			if err == nil || !strings.Contains(err.Error(), "a.org: no recipe") {
				t.Errorf("%s: err = %v", name, err)
			}
		}()
	}
}

func TestSourcesIsADispatchedSubcommand(t *testing.T) {
	code, _, errs := run2(t, "sources")
	if code != 2 || !strings.Contains(errs, "usage: zpkb sources") {
		t.Fatalf("code %d: %s", code, errs)
	}
}

func TestSourceDigestOfRemovesTheTempFile(t *testing.T) {
	stubDownload(t, map[string][]byte{"u": []byte("x")})
	prev := sourceDownload
	var path string
	sourceDownload = func(u string) (string, string, error) {
		p, d, err := prev(u)
		path = p
		return p, d, err
	}
	d, err := sourceDigestOf("u", "")
	if err != nil || d != osrcSHA([]byte("x")) {
		t.Fatalf("%q %v", d, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the downloaded file was kept: %v", err)
	}
}

func TestLockWritesTheSourceSidecar(t *testing.T) {
	stubDownload(t, map[string][]byte{"https://x/v1.2.4.tgz": []byte("tarball")})
	p, written := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	out := filepath.Join(t.TempDir(), "l.lock.hcl")
	var so, se bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "-sources", "-o", out, "lib.org"}, &so, &se); code != 0 {
		t.Fatalf("code %d: %s", code, se.String())
	}
	got := string((*written)[sourcelock.Path(out)])
	want := "source lib.org " + osrcSHA([]byte("tarball")) + " https://x/v1.2.4.tgz"
	if !strings.Contains(got, want) {
		t.Errorf("sidecar:\n%s\nwant a line %q", got, want)
	}
	if !strings.Contains(se.String(), "1 source digest(s)") {
		t.Errorf("stderr: %s", se.String())
	}
}

func TestLockSourcesFlagRefusals(t *testing.T) {
	p, written := lockbed(t, map[string]string{"lib.org": lockableRecipe})
	out := filepath.Join(t.TempDir(), "l.lock.hcl")
	for name, args := range map[string][]string{
		"without -o":        {"--recipe-dir", p, "-sources", "lib.org"},
		"with --check":      {"--recipe-dir", p, "-sources", "-o", out, "--check", out},
		"a source that 404": {"--recipe-dir", p, "-sources", "-o", out, "lib.org"},
	} {
		stubDownload(t, nil)
		var so, se bytes.Buffer
		code := runLock(args, &so, &se)
		want := 2
		if name == "a source that 404" {
			want = 1
		}
		if code != want {
			t.Errorf("%s: code %d, want %d: %s", name, code, want, se.String())
		}
	}
	if _, ok := (*written)[sourcelock.Path(out)]; ok {
		t.Error("a sidecar was written for a lock whose sources did not all answer")
	}

	// A sidecar that cannot be written fails the command.
	stubDownload(t, map[string][]byte{"https://x/v1.2.4.tgz": []byte("t")})
	prev := osWriteFile
	osWriteFile = func(name string, b []byte, m os.FileMode) error {
		if strings.HasSuffix(name, ".sources") {
			return errors.New("disk full")
		}
		return prev(name, b, m)
	}
	t.Cleanup(func() { osWriteFile = prev })
	var so, se bytes.Buffer
	if code := runLock([]string{"--recipe-dir", p, "-sources", "-o", out, "lib.org"}, &so, &se); code != 1 || !strings.Contains(se.String(), "disk full") {
		t.Errorf("code %d: %s", code, se.String())
	}
}

// writeSidecar writes <lock>.sources and returns the lock path.
func writeSidecar(t *testing.T, l sourcelock.Lock) string {
	t.Helper()
	lock := filepath.Join(t.TempDir(), "x.lock.hcl")
	bindSidecar(t, lock, l)
	return lock
}

// bindExisting writes the sidecar bound to a lock file that already exists.
func bindExisting(t *testing.T, lock string, l sourcelock.Lock) {
	t.Helper()
	body, err := os.ReadFile(lock)
	if err != nil {
		t.Fatal(err)
	}
	l.LockSHA256 = sourcelock.DigestOf(body)
	if err := os.WriteFile(sourcelock.Path(lock), l.Render(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// bindSidecar writes a lock file and the sidecar bound to its bytes.
func bindSidecar(t *testing.T, lock string, l sourcelock.Lock) {
	t.Helper()
	body := []byte("# lock bytes\n")
	if err := os.WriteFile(lock, body, 0o644); err != nil {
		t.Fatal(err)
	}
	l.LockSHA256 = sourcelock.DigestOf(body)
	if err := os.WriteFile(sourcelock.Path(lock), l.Render(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func oneSourceLock(data []byte) sourcelock.Lock {
	return sourcelock.Lock{Sources: []sourcelock.Source{{Project: "a.org", SHA256: osrcSHA(data), URL: "https://x/a.tgz"}}}
}

func stubPuller(t *testing.T, f func(string, string) ([]byte, error)) {
	t.Helper()
	prev := sourcePuller
	t.Cleanup(func() { sourcePuller = prev })
	sourcePuller = f
}

func TestSourcesFillUsage(t *testing.T) {
	lock := writeSidecar(t, oneSourceLock([]byte("a")))
	for name, args := range map[string][]string{
		"no flags":    {},
		"no --out":    {"--lock", lock},
		"no --lock":   {"--out", t.TempDir()},
		"a stray arg": {"--lock", lock, "--out", t.TempDir(), "extra"},
		"an unknown":  {"--frobnicate"},
		"no sidecar":  {"--lock", filepath.Join(t.TempDir(), "none"), "--out", t.TempDir()},
		"a bad sidecar": {"--lock", func() string {
			l := filepath.Join(t.TempDir(), "x")
			os.WriteFile(sourcelock.Path(l), []byte("junk"), 0o644)
			return l
		}(), "--out", t.TempDir()},
	} {
		var so, se bytes.Buffer
		if code := runSourcesFill(args, &so, &se); code != 2 {
			t.Errorf("%s: code %d, want 2: %s", name, code, se.String())
		}
		if name == "an unknown" && (!strings.Contains(se.String(), "not defined") || strings.Contains(se.String(), "usage: zpkb sources")) {
			t.Errorf("an unknown flag must stop at the parser: %q", se.String())
		}
	}
}

func TestSourcesFill(t *testing.T) {
	data := []byte("the tarball")
	sha := osrcSHA(data)
	run := func(t *testing.T, lock, dir string, extra ...string) (int, string, string) {
		var so, se bytes.Buffer
		code := runSourcesFill(append([]string{"--lock", lock, "--out", dir}, extra...), &so, &se)
		return code, so.String(), se.String()
	}
	stored := func(dir string) bool {
		ok, err := fetch.VerifyStored(dir, sha)
		return ok && err == nil
	}

	t.Run("from the upstream, then already there", func(t *testing.T) {
		calls := stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		code, out, errs := run(t, lock, dir)
		if code != 0 || !strings.Contains(out, "1 fetched, 0 already") || !stored(dir) {
			t.Fatalf("code %d out %q err %q", code, out, errs)
		}
		code, out, _ = run(t, lock, dir)
		if code != 0 || !strings.Contains(out, "0 fetched, 1 already") || len(*calls) != 1 {
			t.Fatalf("second run: code %d out %q calls %v", code, out, *calls)
		}
	})
	t.Run("from the mirror, without touching the upstream", func(t *testing.T) {
		calls := stubDownload(t, nil)
		stubPuller(t, func(_, got string) ([]byte, error) {
			if got != sha {
				t.Errorf("pulled %s", got)
			}
			return data, nil
		})
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		if code, _, errs := run(t, lock, dir, "--from", "oci://m/x"); code != 0 || !stored(dir) || len(*calls) != 0 {
			t.Fatalf("code %d err %q calls %v", code, errs, *calls)
		}
	})
	t.Run("not mirrored: the upstream is next, silently", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		stubPuller(t, func(string, string) ([]byte, error) { return nil, fmt.Errorf("%w: x", artifact.ErrSourceAbsent) })
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		code, _, errs := run(t, lock, dir, "--from", "oci://m/x")
		if code != 0 || !stored(dir) || strings.Contains(errs, "mirror read") {
			t.Fatalf("code %d err %q", code, errs)
		}
	})
	t.Run("a mirror that fails warns, then the upstream", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		stubPuller(t, func(string, string) ([]byte, error) { return nil, errors.New("connection refused") })
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		code, _, errs := run(t, lock, dir, "--from", "oci://m/x")
		if code != 0 || !stored(dir) || !strings.Contains(errs, "trying the upstream") {
			t.Fatalf("code %d err %q", code, errs)
		}
	})
	t.Run("mirror bytes that are not the digest are refused and not stored", func(t *testing.T) {
		stubDownload(t, nil)
		stubPuller(t, func(string, string) ([]byte, error) { return []byte("poisoned"), nil })
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		code, _, errs := run(t, lock, dir, "--from", "oci://m/x")
		if code != 1 || !strings.Contains(errs, "SOURCE-DIGEST-MISMATCH") || stored(dir) {
			t.Fatalf("code %d err %q", code, errs)
		}
		entries, _ := os.ReadDir(filepath.Join(dir, "sha256"))
		if len(entries) != 0 {
			t.Errorf("the store holds %d entries after a refusal", len(entries))
		}
	})
	t.Run("an upstream that now serves other bytes", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": []byte("changed")})
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		code, _, errs := run(t, lock, dir)
		if code != 1 || !strings.Contains(errs, "SOURCE-DIGEST-MISMATCH") || stored(dir) {
			t.Fatalf("code %d err %q", code, errs)
		}
		if !strings.Contains(errs, "the source lock recorded") {
			t.Errorf("the refusal does not say the lock disagrees with the upstream: %q", errs)
		}
	})
	t.Run("an upstream that is down", func(t *testing.T) {
		stubDownload(t, nil)
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		if code, _, errs := run(t, lock, dir); code != 1 || !strings.Contains(errs, "404") {
			t.Fatalf("code %d err %q", code, errs)
		}
	})
	t.Run("a store entry that does not hash to its name", func(t *testing.T) {
		stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		lock, dir := writeSidecar(t, oneSourceLock(data)), t.TempDir()
		os.MkdirAll(filepath.Join(dir, "sha256"), 0o755)
		os.WriteFile(fetch.SourcePath(dir, sha), []byte("tampered"), 0o644)
		if code, _, errs := run(t, lock, dir); code != 1 || !strings.Contains(errs, "SOURCE-DIGEST-MISMATCH") {
			t.Fatalf("code %d err %q", code, errs)
		}
	})
	t.Run("two projects sharing one tarball make one object", func(t *testing.T) {
		calls := stubDownload(t, map[string][]byte{"https://x/a.tgz": data})
		l := oneSourceLock(data)
		l.Sources = append(l.Sources, sourcelock.Source{Project: "b.org", SHA256: sha, URL: "https://x/a.tgz"})
		lock, dir := writeSidecar(t, l), t.TempDir()
		if code, out, _ := run(t, lock, dir); code != 0 || !strings.Contains(out, "1 fetched") || len(*calls) != 1 {
			t.Fatalf("code %d out %q calls %v", code, out, *calls)
		}
	})
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestStoreSourceErrors(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)

	t.Run("the sha256 directory cannot be made", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "sha256"), nil, 0o644)
		err := storeSource(dir, sha, bytes.NewReader(data))
		var pe *fs.PathError
		if !errors.As(err, &pe) || pe.Op != "mkdir" {
			t.Errorf("err = %v, want the mkdir failure", err)
		}
	})
	t.Run("a temp file cannot be made", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("directory permissions do not bind here")
		}
		dir := t.TempDir()
		sub := filepath.Join(dir, "sha256")
		os.MkdirAll(sub, 0o500)
		t.Cleanup(func() { os.Chmod(sub, 0o755) })
		err := storeSource(dir, sha, bytes.NewReader(data))
		var pe *fs.PathError
		if !errors.As(err, &pe) || pe.Op != "open" || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("err = %v, want the permission failure of the open", err)
		}
	})
	t.Run("the source cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		if err := storeSource(dir, sha, brokenReader{}); err == nil || !strings.Contains(err.Error(), "read failed") {
			t.Errorf("err = %v", err)
		}
		if es, _ := os.ReadDir(filepath.Join(dir, "sha256")); len(es) != 0 {
			t.Errorf("a temp file was left: %v", es)
		}
	})
	t.Run("the entry cannot be put in place", func(t *testing.T) {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(fetch.SourcePath(dir, sha), "child"), 0o755)
		if err := storeSource(dir, sha, bytes.NewReader(data)); err == nil {
			t.Error("accepted")
		}
	})
	t.Run("a downloaded file that is missing", func(t *testing.T) {
		if err := storeFromFile(t.TempDir(), sha, filepath.Join(t.TempDir(), "absent")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("err = %v, want the open failure", err)
		}
	})
}

func TestCheckOfflineSources(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sha256"), 0o755)
	os.WriteFile(fetch.SourcePath(dir, sha), data, 0o644)
	other := hexN("7")

	lk := sourcelock.Lock{
		Sources: []sourcelock.Source{
			{Project: "have.org", SHA256: sha, URL: "https://x/h"},
			{Project: "lack.org", SHA256: other, URL: "https://x/l"},
		},
		Git:  map[string][]string{"git.org": {"https://g/r.git"}},
		None: map[string]bool{"none.org": true},
	}
	if err := checkOfflineSources([]string{"have.org", "none.org"}, lk, dir, nil); err != nil {
		t.Errorf("a complete run was refused: %v", err)
	}
	for name, tc := range map[string]struct{ project, code string }{
		"unknown to the lock": {"new.org", "OFFLINE-SOURCE-MISSING"},
		"a git source":        {"git.org", "OFFLINE-SOURCE-MISSING"},
		"not in the store":    {"lack.org", "OFFLINE-SOURCE-MISSING"},
	} {
		err := checkOfflineSources([]string{"have.org", tc.project}, lk, dir, nil)
		if !errors.Is(err, fetch.ErrOfflineSourceMissing) || !strings.Contains(err.Error(), tc.code) || !strings.Contains(err.Error(), tc.project) {
			t.Errorf("%s: %v", name, err)
		}
	}
	os.WriteFile(fetch.SourcePath(dir, sha), []byte("tampered"), 0o644)
	err := checkOfflineSources([]string{"have.org"}, lk, dir, nil)
	if !errors.Is(err, fetch.ErrSourceDigestMismatch) || !strings.HasPrefix(err.Error(), "have.org: ") {
		t.Errorf("a tampered entry: %v", err)
	}
}

func TestInstallLocalSources(t *testing.T) {
	t.Cleanup(func() { fetch.Local = nil })
	if _, err := installLocalSources(filepath.Join(t.TempDir(), "absent"), t.TempDir(), true); err == nil {
		t.Error("a missing sidecar was accepted")
	}
	lock := writeSidecar(t, oneSourceLock([]byte("a")))
	dir := t.TempDir()
	lk, err := installLocalSources(lock, dir, true)
	if err != nil || len(lk.Sources) != 1 {
		t.Fatalf("%+v %v", lk, err)
	}
	if fetch.Local == nil || fetch.Local.Dir != dir || !fetch.Local.Offline || fetch.Local.Expect["https://x/a.tgz"] != osrcSHA([]byte("a")) {
		t.Errorf("%+v", fetch.Local)
	}
	if _, err := installLocalSources(lock, dir, false); err != nil || fetch.Local.Offline {
		t.Errorf("online: %v %+v", err, fetch.Local)
	}
}

func TestFactorySourceDir(t *testing.T) {
	data := []byte("payload")
	sha := osrcSHA(data)
	pins := artifact.LockPin{Project: "a.org", Version: "1.0", Spec: "sha256:a", Tag: "v1.0"}
	setup := func(t *testing.T) *factoryHarness {
		t.Cleanup(func() { fetch.Local = nil })
		h := newFactoryHarness(t)
		writeClosureRecipe(t, h.pantry, "a.org", "versions:\n  github: a/lib/tags\nbuild: make\n")
		return h
	}

	t.Run("needs --lock", func(t *testing.T) {
		h := setup(t)
		if code := h.run(t, "--source-dir", t.TempDir(), "--recipes", "a.org"); code != 2 || !strings.Contains(h.errb.String(), "--source-dir needs --lock") {
			t.Fatalf("code %d: %s", code, h.errb.String())
		}
	})
	t.Run("a lock with no sidecar", func(t *testing.T) {
		h := setup(t)
		lock := writeTestLock(t, pins)
		if code := h.run(t, "--source-dir", t.TempDir(), "--lock", lock, "--no-closure"); code != 2 {
			t.Fatalf("code %d: %s", code, h.errb.String())
		}
	})
	t.Run("offline, a source missing from the store is refused before any build", func(t *testing.T) {
		h := setup(t)
		lock := writeTestLock(t, pins)
		bindExisting(t, lock, oneSourceLock(data))
		code := h.run(t, "--offline", "--source-dir", t.TempDir(), "--lock", lock, "--no-closure")
		if code != 2 || !strings.Contains(h.errb.String(), "OFFLINE-SOURCE-MISSING") {
			t.Fatalf("code %d: %s", code, h.errb.String())
		}
		if len(h.built) != 0 {
			t.Fatalf("built %v before refusing", h.built)
		}
	})
	t.Run("offline, a project the sidecar lacks is refused", func(t *testing.T) {
		h := setup(t)
		lock := writeTestLock(t, pins)
		bindExisting(t, lock, sourcelock.Lock{None: map[string]bool{"other.org": true}})
		code := h.run(t, "--offline", "--source-dir", t.TempDir(), "--lock", lock, "--no-closure")
		if code != 2 || !strings.Contains(h.errb.String(), "not in the source lock") {
			t.Fatalf("code %d: %s", code, h.errb.String())
		}
	})
	t.Run("offline, a complete store lets the run start", func(t *testing.T) {
		h := setup(t)
		lock := writeTestLock(t, pins)
		bindExisting(t, lock, oneSourceLock(data))
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "sha256"), 0o755)
		os.WriteFile(fetch.SourcePath(dir, sha), data, 0o644)
		if code := h.run(t, "--offline", "--source-dir", dir, "--lock", lock, "--no-closure"); code != 0 {
			t.Fatalf("code %d: %s", code, h.errb.String())
		}
		if fetch.Local == nil || !fetch.Local.Offline {
			t.Errorf("fetch was not pointed at the store: %+v", fetch.Local)
		}
	})
}
