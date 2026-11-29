package fixup

// The adversarial review of #573 (v0.126.0) reproduced six cases of silent
// corruption behind a passing gate. Each now asserts the contract of v0.127.0:
// a file that is not plain text is never rewritten, and the gate refuses it by
// name; the text case is rewritten with its counts left to the gate.

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func review573Write(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

// review573Refused runs the data pass and the gate on a tree holding the one
// file p (content b) and asserts the file is byte-identical and the gate names it.
func review573Refused(t *testing.T, root, bd, rel string, b []byte) {
	t.Helper()
	if err := fixStagingData(root, bd, nopLog); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(root, rel))
	if !bytes.Equal(got, b) {
		t.Errorf("%s was modified", rel)
	}
	if err := checkNoBuilddir(root, bd, false); err == nil || !strings.Contains(err.Error(), rel) {
		t.Errorf("gate = %v, want a refusal naming %s", err, rel)
	}
}

// Go strings are (pointer, length) with no NUL terminator and the linker packs
// distinct literals back to back: shifting to the next NUL moved the neighbours.
func TestReview573GoBinaryIsRefusedNotShifted(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	root, bd := stagingRoot(t)
	src := filepath.Join(t.TempDir(), "main.go")
	review573Write(t, src, []byte("package main\n\nimport \"os\"\n\nvar paths = []string{`"+bd+"/share/data`, \"NEIGHBOUR-MARKER-STRING-573\"}\n\nfunc main() {\n\tfor _, s := range paths {\n\t\tos.Stdout.WriteString(s + \"\\n\")\n\t}\n}\n"))
	bin := filepath.Join(root, "bin", "tool")
	cmd := exec.Command(gobin, "build", "-trimpath", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	cmd.Dir = filepath.Dir(src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(bin)
	review573Refused(t, root, bd, "bin/tool", b)
}

// A stored zip member carries a CRC-32 that an in-place edit does not update.
func TestReview573StoredZipMemberIsRefusedNotCorrupted(t *testing.T) {
	root, bd := stagingRoot(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "conf.txt", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "home="+bd+"/share/x\x00")
	zw.Close()
	review573Write(t, filepath.Join(root, "lib", "app.jar"), buf.Bytes())
	review573Refused(t, root, bd, "lib/app.jar", buf.Bytes())
}

// Tail merging: a second pointer into the middle of the literal. Left alone, it
// still reads "/share/bison", and the gate refuses the file.
func TestReview573TailMergedLiteralIsRefusedNotShifted(t *testing.T) {
	root, bd := stagingRoot(t)
	b := []byte("\x7fELF\x00" + bd + "/share/bison\x00tail\x00")
	review573Write(t, filepath.Join(root, "bin", "bison"), b)
	review573Refused(t, root, bd, "bin/bison", b)
}

// An absolute link into the staging directory dangles once the tree is renamed.
func TestReview573SymlinkIntoStagingDirIsRefused(t *testing.T) {
	root, bd := stagingRoot(t)
	review573Write(t, filepath.Join(root, "lib", "libz.so.1"), []byte("x"))
	if err := os.Symlink(bd+"/lib/libz.so.1", filepath.Join(root, "lib", "libz.so")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := fixStagingData(root, bd, nopLog); err != nil {
		t.Fatal(err)
	}
	if err := checkNoBuilddir(root, bd, false); err == nil || !strings.Contains(err.Error(), "lib/libz.so (symlink)") {
		t.Errorf("gate = %v, want a refusal naming lib/libz.so (symlink)", err)
	}
}

// A gzip stream (stored block, byte-aligned) is corrupted by an in-place edit.
func TestReview573GzipIsRefusedNotCorrupted(t *testing.T) {
	root, bd := stagingRoot(t)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	io.WriteString(gw, "datadir="+bd+"/share/x\n")
	gw.Close()
	review573Write(t, filepath.Join(root, "share", "app", "conf.gz"), buf.Bytes())
	review573Refused(t, root, bd, "share/app/conf.gz", buf.Bytes())
}

// PHP serialize counts the bytes of each string: the text must not be edited.
func TestReview573LengthPrefixedTextIsRefusedNotMadeStale(t *testing.T) {
	root, bd := stagingRoot(t)
	val := bd + "/share/pear"
	ser := []byte(`a:1:{s:7:"php_dir";s:` + itoa573(len(val)) + `:"` + val + `";}`)
	review573Write(t, filepath.Join(root, "share", "pear", ".registry", "pkg.reg"), ser)
	review573Refused(t, root, bd, "share/pear/.registry/pkg.reg", ser)
}

func itoa573(n int) string {
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}
