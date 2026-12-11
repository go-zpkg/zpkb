package sourcelock

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	sha1 = strings.Repeat("a1", 32)
	sha2 = strings.Repeat("b2", 32)
	sha3 = strings.Repeat("c3", 32)
	// hdr is the header and the binding every sidecar starts with.
	hdr = "zpkb-sources 2\nlock " + sha3 + "\n"
)

func TestReadForReportsItsFailures(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadFor(filepath.Join(dir, "absent.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing lock: got %v, want not-exist", err)
	}
	if _, err := ReadFor(dir); err == nil || !strings.Contains(err.Error(), "is a directory") {
		t.Fatalf("a directory as lock: got %v, want the read error", err)
	}
	lock := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(lock, bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	old := maxLockBytes
	maxLockBytes = 99
	defer func() { maxLockBytes = old }()
	_, err := ReadFor(lock)
	if err == nil || !strings.Contains(err.Error(), "is larger than 99 bytes") {
		t.Fatalf("oversize lock: got %v", err)
	}
	maxLockBytes = 100
	_, err = ReadFor(lock)
	if err != nil && strings.Contains(err.Error(), "is larger than") {
		t.Fatalf("lock at the bound refused as oversize: %v", err)
	}
}

func TestParseEmptyNamesTheMissingHeader(t *testing.T) {
	_, err := Parse(nil)
	if err == nil || !strings.Contains(err.Error(), "no \"zpkb-sources 2\" header") {
		t.Fatalf("got %v", err)
	}
}

func TestParseRequiresTheLockBinding(t *testing.T) {
	cases := map[string]string{
		"no lock entry":     "zpkb-sources 2\nnone a\n",
		"old format":        "zpkb-sources 1\nlock " + sha3 + "\n",
		"bad lock digest":   "zpkb-sources 2\nlock nothex\n",
		"repeated lock":     hdr + "lock " + sha3 + "\n",
		"lock with 2 words": hdr + "lock " + sha3 + " x\n",
	}
	for name, in := range cases {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	l, err := Parse([]byte(hdr))
	if err != nil || l.LockSHA256 != sha3 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestReadForRefusesAStaleSidecar(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(lockPath, []byte("lock v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	side := Lock{LockSHA256: DigestOf([]byte("lock v1\n")), None: map[string]bool{"a": true}}
	if err := os.WriteFile(Path(lockPath), side.Render(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFor(lockPath); err != nil {
		t.Fatalf("a bound sidecar: %v", err)
	}
	if err := os.WriteFile(lockPath, []byte("lock v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadFor(lockPath)
	if !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), RefusalStale) {
		t.Fatalf("a sidecar of another lock: %v", err)
	}
	if _, err := ReadFor(filepath.Join(dir, "absent.lock")); err == nil {
		t.Error("a missing lock was read")
	}
	if err := os.Remove(Path(lockPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFor(lockPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing sidecar: %v", err)
	}
}

var good = hdr +
	"# a comment\n\n" +
	"source zlib.net " + sha1 + " https://zlib.net/zlib.tar.gz\n" +
	"git gnu.org/git https://example.org/x.git\n" +
	"none empty.org\n"

func TestParseGoodAndAccessors(t *testing.T) {
	l, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Sources) != 1 || l.Sources[0].Project != "zlib.net" || l.Sources[0].SHA256 != sha1 {
		t.Fatalf("sources %+v", l.Sources)
	}
	if got := l.Expect()["https://zlib.net/zlib.tar.gz"]; got != sha1 {
		t.Errorf("Expect %q", got)
	}
	for p, want := range map[string]bool{"zlib.net": true, "gnu.org/git": true, "empty.org": true, "other": false} {
		if l.Knows(p) != want {
			t.Errorf("Knows(%s) = %v", p, !want)
		}
	}
}

func TestRenderRoundTripIsSorted(t *testing.T) {
	l := Lock{
		LockSHA256: sha3,
		Sources: []Source{
			{"b", sha2, "https://b/2"}, {"a", sha1, "https://a/2"}, {"a", sha1, "https://a/1"},
		},
		Git:  map[string][]string{"g": {"https://g/2", "https://g/1"}, "f": {"https://f/1"}},
		None: map[string]bool{"z": true, "y": true},
	}
	out := l.Render()
	want := hdr +
		"source a " + sha1 + " https://a/1\n" +
		"source a " + sha1 + " https://a/2\n" +
		"source b " + sha2 + " https://b/2\n" +
		"git f https://f/1\n" +
		"git g https://g/1\n" +
		"git g https://g/2\n" +
		"none y\n" +
		"none z\n"
	if string(out) != want {
		t.Fatalf("render:\n%s\nwant:\n%s", out, want)
	}
	back, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Render(), out) {
		t.Error("render is not a fixed point")
	}
}

func TestParseRefusals(t *testing.T) {
	long := strings.Repeat("x", MaxURL+1)
	cases := map[string]string{
		"empty":                "",
		"only comments":        "# nothing\n\n",
		"wrong header":         "zpkb-sources 3\nlock " + sha3 + "\n",
		"entry before header":  "none a\n",
		"bad sha":              hdr + "source p nothex https://u\n",
		"url too long":         hdr + "source p " + sha1 + " " + long + "\n",
		"project too long":     hdr + "none " + strings.Repeat("p", MaxProject+1) + "\n",
		"git project bad":      hdr + "git p\x01 https://u\n",
		"git url bad":          hdr + "git p " + long + "\n",
		"none project bad":     hdr + "none " + strings.Repeat("p", MaxProject+1) + "\n",
		"invalid utf8":         hdr + "none \xff\xfe\n",
		"two digests one url":  hdr + "source p " + sha1 + " https://u\nsource q " + sha2 + " https://u\n",
		"unknown entry":        hdr + "frobnicate x\n",
		"wrong field count":    hdr + "source p " + sha1 + "\n",
		"line over the buffer": hdr + "" + strings.Repeat("y", 3*MaxURL) + "\n",
		"too many lines":       hdr + "" + strings.Repeat("\n", MaxLines),
		"too many bytes":       hdr + "" + strings.Repeat("#"+strings.Repeat("c", 62)+"\n", MaxBytes/64+1),
		"wrong header (long)":  strings.Repeat("h", 200) + "\n",
		"wrong header (utf8)":  strings.Repeat("\xff", 200) + "\n",
	}
	for name, in := range cases {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The refusals above only say "an error"; these say WHICH one, so a guard
// whose absence is covered by a neighbour's error is still held.
func TestParseRefusalsNameTheirCause(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"bytes":       {hdr + "" + strings.Repeat("#"+strings.Repeat("c", 62)+"\n", MaxBytes/64+1), "bytes"},
		"long header": {strings.Repeat("h", 200) + "\n", "hhhhhhhh..."},
	}
	for name, c := range cases {
		_, err := Parse([]byte(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a mention of %q", name, err, c.want)
		}
	}
	_, err := Parse([]byte(strings.Repeat("h", 200) + "\n"))
	if err == nil || strings.Contains(err.Error(), strings.Repeat("h", 81)) {
		t.Errorf("a long line was echoed whole: %v", err)
	}
	if got := trunc(strings.Repeat("h", 80)); got != strings.Repeat("h", 80) {
		t.Errorf("an 80-byte line was cut: %q", got)
	}
}

func TestRenderSortsByProjectFirst(t *testing.T) {
	l := Lock{LockSHA256: sha3, Sources: []Source{{"b", sha2, "https://a/1"}, {"a", sha1, "https://b/1"}}}
	want := hdr + "source a " + sha1 + " https://b/1\nsource b " + sha2 + " https://a/1\n"
	if got := string(l.Render()); got != want {
		t.Fatalf("render:\n%s\nwant:\n%s", got, want)
	}
}

func TestReadErrorsAreTheOSOnes(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(filepath.Join(dir, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("a directory: %v", err)
	}
}

func TestSameDigestTwiceIsFine(t *testing.T) {
	in := hdr + "source p " + sha1 + " https://u\nsource q " + sha1 + " https://u\n"
	if _, err := Parse([]byte(in)); err != nil {
		t.Fatal(err)
	}
}

func TestPathAndRead(t *testing.T) {
	if Path("/x/y.lock") != "/x/y.lock.sources" {
		t.Error(Path("/x/y.lock"))
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "l.sources")
	if err := os.WriteFile(p, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(p); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(filepath.Join(dir, "absent")); err == nil {
		t.Error("a missing file was read")
	}
	if _, err := Read(dir); err == nil {
		t.Error("a directory was read")
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, bytes.Repeat([]byte("#"), MaxBytes+10), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(big); err == nil {
		t.Error("an oversize file was read")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(good))
	f.Add([]byte(""))
	f.Add([]byte(hdr + "source p " + sha1 + " https://u\nsource q " + sha2 + " https://u\n"))
	f.Add([]byte(hdr + "none \xff\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		l, err := Parse(data)
		if err != nil {
			return
		}
		// What parses must render to something that parses to the same text.
		out := l.Render()
		back, err := Parse(out)
		if err != nil {
			t.Fatalf("rendered lock does not parse: %v\n%s", err, out)
		}
		if !bytes.Equal(back.Render(), out) {
			t.Fatalf("render is not a fixed point:\n%s", out)
		}
	})
}
