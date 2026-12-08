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
)

var good = "zpkb-sources 1\n" +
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
		Sources: []Source{
			{"b", sha2, "https://b/2"}, {"a", sha1, "https://a/2"}, {"a", sha1, "https://a/1"},
		},
		Git:  map[string][]string{"g": {"https://g/2", "https://g/1"}, "f": {"https://f/1"}},
		None: map[string]bool{"z": true, "y": true},
	}
	out := l.Render()
	want := "zpkb-sources 1\n" +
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
		"wrong header":         "zpkb-sources 2\n",
		"entry before header":  "none a\n",
		"bad sha":              "zpkb-sources 1\nsource p nothex https://u\n",
		"url too long":         "zpkb-sources 1\nsource p " + sha1 + " " + long + "\n",
		"project too long":     "zpkb-sources 1\nnone " + strings.Repeat("p", MaxProject+1) + "\n",
		"git project bad":      "zpkb-sources 1\ngit p\x01 https://u\n",
		"git url bad":          "zpkb-sources 1\ngit p " + long + "\n",
		"none project bad":     "zpkb-sources 1\nnone " + strings.Repeat("p", MaxProject+1) + "\n",
		"invalid utf8":         "zpkb-sources 1\nnone \xff\xfe\n",
		"two digests one url":  "zpkb-sources 1\nsource p " + sha1 + " https://u\nsource q " + sha2 + " https://u\n",
		"unknown entry":        "zpkb-sources 1\nfrobnicate x\n",
		"wrong field count":    "zpkb-sources 1\nsource p " + sha1 + "\n",
		"line over the buffer": "zpkb-sources 1\n" + strings.Repeat("y", 3*MaxURL) + "\n",
		"too many lines":       "zpkb-sources 1\n" + strings.Repeat("\n", MaxLines),
		"too many bytes":       "zpkb-sources 1\n" + strings.Repeat("#"+strings.Repeat("c", 62)+"\n", MaxBytes/64+1),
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
		"bytes":       {"zpkb-sources 1\n" + strings.Repeat("#"+strings.Repeat("c", 62)+"\n", MaxBytes/64+1), "bytes"},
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
	l := Lock{Sources: []Source{{"b", sha2, "https://a/1"}, {"a", sha1, "https://b/1"}}}
	want := "zpkb-sources 1\nsource a " + sha1 + " https://b/1\nsource b " + sha2 + " https://a/1\n"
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
	in := "zpkb-sources 1\nsource p " + sha1 + " https://u\nsource q " + sha1 + " https://u\n"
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
	f.Add([]byte("zpkb-sources 1\nsource p " + sha1 + " https://u\nsource q " + sha2 + " https://u\n"))
	f.Add([]byte("zpkb-sources 1\nnone \xff\n"))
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
