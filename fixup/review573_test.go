package fixup

// Adversarial review of #573 (v0.126.0). Every test here is EXPECTED TO FAIL
// on v0.126.0: each one shows a tree the gate (checkNoBuilddir) accepts while
// an installed file is corrupt or still broken.

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func review573Root(t *testing.T) (root, bd string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "p", "v1")
	return root, root + "+builddir"
}

func review573Write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func review573Fix(t *testing.T, root, bd string) {
	t.Helper()
	if err := fixStagingData(root, bd, false, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if err := checkNoBuilddir(root, bd, false); err != nil {
		t.Fatalf("gate refused, so this case is loud, not silent: %v", err)
	}
}

// Go strings are (pointer, length) with no NUL terminator, and the linker packs
// the bytes of distinct literals back to back. padRewrite shifts everything up
// to the NEXT NUL byte, i.e. the bytes of the following, unrelated literals.
func TestReview573GoBinaryNeighbourStringsShifted(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	root, bd := review573Root(t)
	staged := bd + "/share/data"
	const marker = "NEIGHBOUR-MARKER-STRING-573"
	src := filepath.Join(t.TempDir(), "main.go")
	review573Write(t, src, []byte(`package main

import "os"

var paths = []string{`+"`"+staged+"`"+`, "`+marker+`"}

func main() {
	for _, s := range paths {
		os.Stdout.WriteString(s + "\n")
	}
}
`))
	bin := filepath.Join(root, "bin", "tool")
	cmd := exec.Command(gobin, "build", "-trimpath", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	cmd.Dir = filepath.Dir(src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	before, _ := os.ReadFile(bin)
	pathAt := bytes.Index(before, []byte(staged))
	markAt := bytes.Index(before, []byte(marker))
	if pathAt < 0 || markAt < 0 {
		t.Fatalf("literals not found: path %d marker %d", pathAt, markAt)
	}
	review573Fix(t, root, bd)
	after, _ := os.ReadFile(bin)
	// What the program reads: the same address, the same length.
	if got, want := string(after[pathAt:pathAt+len(staged)]), root+"/share/data"; got != want {
		t.Errorf("path literal (ptr,len unchanged) now reads %q, want %q", got, want)
	}
	if got := string(after[markAt : markAt+len(marker)]); got != marker {
		t.Errorf("UNRELATED literal at its address now reads %q, want %q", got, marker)
	}
}

// A zip member stored uncompressed (jar, egg, wheel caches, .whl kept by pip)
// carries a CRC-32 the fixed-width rewrite does not update.
func TestReview573StoredZipMemberFailsCRC(t *testing.T) {
	root, bd := review573Root(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "conf.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "home="+bd+"/share/x\x00")
	zw.Close()
	z := filepath.Join(root, "lib", "app.jar")
	review573Write(t, z, buf.Bytes())
	review573Fix(t, root, bd)
	zr, err := zip.OpenReader(z)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer zr.Close()
	f, err := zr.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(f); err != nil {
		t.Errorf("reading the rewritten member: %v", err)
	}
}

// Tail merging: the linker stores "<bd>/share" once and points a second
// literal ("/share", or "share") into its middle. After the shift that second
// pointer reads other bytes, and the gate cannot see it.
func TestReview573TailMergedSuffixPointerReadsShiftedBytes(t *testing.T) {
	root, bd := review573Root(t)
	lit := bd + "/share/bison"
	suffixAt := 5 + len(bd) // offset of "/share/bison" inside the file below
	review573Write(t, filepath.Join(root, "bin", "bison"), []byte("\x7fELF\x00"+lit+"\x00tail\x00"))
	review573Fix(t, root, bd)
	got, _ := os.ReadFile(filepath.Join(root, "bin", "bison"))
	end := suffixAt + bytes.IndexByte(got[suffixAt:], 0)
	if s := string(got[suffixAt:end]); s != "/share/bison" {
		t.Errorf("merged suffix literal now reads %q, want %q", s, "/share/bison")
	}
}

// Symlinks are skipped by eachFileNaming: an absolute link into the staging
// directory dangles once the tree is renamed, and the gate never looks.
func TestReview573SymlinkIntoStagingDirPassesGate(t *testing.T) {
	root, bd := review573Root(t)
	review573Write(t, filepath.Join(root, "lib", "libz.so.1"), []byte("x"))
	if err := os.Symlink(bd+"/lib/libz.so.1", filepath.Join(root, "lib", "libz.so")); err != nil {
		t.Fatal(err)
	}
	review573Fix(t, root, bd)
	if tgt, _ := os.Readlink(filepath.Join(root, "lib", "libz.so")); bytes.Contains([]byte(tgt), []byte(bd)) {
		t.Errorf("symlink still targets the staging dir %q and the gate passed", tgt)
	}
}

// A short gzip whose deflate stream keeps the path as a byte-aligned literal
// (stored block) is rewritten in place: the stream and its CRC-32 break. A
// longer, well-compressed one hides the path from both rewrite and gate.
func TestReview573GzipCorruptedOrHidden(t *testing.T) {
	root, bd := review573Root(t)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	io.WriteString(gw, "datadir="+bd+"/share/x\n")
	gw.Close()
	p := filepath.Join(root, "share", "app", "conf.gz")
	review573Write(t, p, buf.Bytes())
	review573Fix(t, root, bd)
	b, _ := os.ReadFile(p)
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip: %v (raw named bd: %v)", err, bytes.Contains(buf.Bytes(), []byte(bd)))
	}
	if bytes.Contains(plain, []byte(bd)) {
		t.Errorf("compressed content still names %s and the gate passed", bd)
	}
}

// Length-prefixed TEXT (PHP serialize, used by PEAR's .registry) has no NUL,
// so it takes the ReplaceAll path and its byte counts go stale.
func TestReview573LengthPrefixedTextGoesStale(t *testing.T) {
	root, bd := review573Root(t)
	val := bd + "/share/pear"
	ser := []byte(`a:1:{s:7:"php_dir";s:` + itoa573(len(val)) + `:"` + val + `";}`)
	p := filepath.Join(root, "share", "pear", ".registry", "pkg.reg")
	review573Write(t, p, ser)
	review573Fix(t, root, bd)
	got, _ := os.ReadFile(p)
	want := []byte(`a:1:{s:7:"php_dir";s:` + itoa573(len(root+"/share/pear")) + `:"` + root + `/share/pear";}`)
	if !bytes.Equal(got, want) {
		t.Errorf("serialized registry = %s\nwant                 %s", got, want)
	}
}

func itoa573(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}
