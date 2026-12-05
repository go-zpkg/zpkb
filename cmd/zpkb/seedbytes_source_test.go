package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// tarballOf packs the tree under root the way an artifact is packed: rooted at
// the store, every entry under prefix (<project>/v<version>).
func tarballOf(t *testing.T, root, prefix string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := walkRel(root, func(rel string) error {
		if rel == "." {
			return nil
		}
		p := filepath.Join(root, rel)
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		link := ""
		if st.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		h, err := tar.FileInfoHeader(st, link)
		if err != nil {
			return err
		}
		h.Name = prefix + "/" + filepath.ToSlash(rel)
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if st.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			_, err = tw.Write(b)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

type fakeBytes struct {
	digest  string
	digErr  error
	pullErr error
	body    []byte
	ext     string
	// staged is the digest of the bytes the pull actually staged; blank means
	// the registry served the bytes the manifest named.
	staged string
}

func (f fakeBytes) ArtifactDigest(_, _, _, _ string) (string, error) { return f.digest, f.digErr }
func (f fakeBytes) Pull(_, _, _, _ string) (io.ReadCloser, string, string, error) {
	if f.pullErr != nil {
		return nil, "", "", f.pullErr
	}
	staged := f.staged
	if staged == "" {
		staged = f.digest
	}
	return io.NopCloser(bytes.NewReader(f.body)), f.ext, staged, nil
}

// The digest is read first and the bytes pulled after, so a registry that
// re-points the tag in between would serve other bytes under the verified
// digest: the pulled bytes must hash to the digest the signature vouches for.
func TestCompareInstalledRefusesBytesThatAreNotTheVerifiedDigest(t *testing.T) {
	ref, got := t.TempDir(), t.TempDir()
	writeTree(t, ref)
	writeTree(t, got)
	swapped := fakeBytes{digest: "sha256:d", staged: "sha256:swapped", body: tarballOf(t, ref, "a.org/v1.0"), ext: artifact.ExtTarGz}
	tg := seedTarget{path: got, project: "a.org", version: "1.0"}
	if err := compareInstalled(swapped, tg, "linux", "x86-64", "sha256:d"); err == nil || !strings.Contains(err.Error(), "pulled bytes") {
		t.Errorf("a tag re-pointed between the digest read and the pull: %v", err)
	}
}

func TestCompareInstalledReadsTheSignedArtifactAndComparesItsBytes(t *testing.T) {
	ref, got := t.TempDir(), t.TempDir()
	writeTree(t, ref)
	writeTree(t, got)
	body := tarballOf(t, ref, "a.org/v1.0")
	tg := seedTarget{path: got, project: "a.org", version: "1.0"}
	ok := fakeBytes{digest: "sha256:d", body: body, ext: artifact.ExtTarGz}

	if err := compareInstalled(ok, tg, "linux", "x86-64", "sha256:d"); err != nil {
		t.Fatalf("matching bytes: %v", err)
	}
	if err := compareInstalled(ok, tg, "linux", "x86-64", "sha256:other"); err == nil || !strings.Contains(err.Error(), "now serves") {
		t.Errorf("a registry serving another digest: %v", err)
	}
	boom := errors.New("boom")
	bad := ok
	bad.digErr = boom
	if err := compareInstalled(bad, tg, "linux", "x86-64", "sha256:d"); !errors.Is(err, boom) {
		t.Errorf("digest failure: %v", err)
	}
	bad = ok
	bad.pullErr = boom
	if err := compareInstalled(bad, tg, "linux", "x86-64", "sha256:d"); !errors.Is(err, boom) {
		t.Errorf("pull failure: %v", err)
	}
	// The installed prefix was changed after the install: refused.
	if err := os.WriteFile(filepath.Join(got, "share", "doc"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := compareInstalled(ok, tg, "linux", "x86-64", "sha256:d"); err == nil || !strings.Contains(err.Error(), "share/doc") {
		t.Errorf("tampered bytes: %v", err)
	}
}

// The artifact is rooted at the store (gnu.org/bash/v5.3/…) and the installed
// prefix is the inside of one version (…/gnu.org/bash/v5.3-h<hash>): the
// comparison is between the artifact's PREFIX and the install, for a project
// whose name carries slashes, under a version directory named differently from
// the install's.
func TestUnpackAndCompareComparesTheArtifactPrefixNotItsRoot(t *testing.T) {
	ref, got := t.TempDir(), t.TempDir()
	writeTree(t, ref)
	writeTree(t, got)
	for _, project := range []string{"gnu.org/bash", "curl.se/ca-certs", "github.com/besser82/libxcrypt", "zlib.net"} {
		body := tarballOf(t, ref, project+"/v1.0")
		if err := unpackAndCompare(bytes.NewReader(body), artifact.ExtTarGz, project, got); err != nil {
			t.Errorf("%s: a matching install was refused: %v", project, err)
		}
	}
	// Packed under another project: nothing to compare.
	body := tarballOf(t, ref, "other.org/tool/v1.0")
	if err := unpackAndCompare(bytes.NewReader(body), artifact.ExtTarGz, "gnu.org/bash", got); err == nil || !strings.Contains(err.Error(), "holds no gnu.org/bash/ directory") {
		t.Errorf("an artifact of another project: %v", err)
	}
	// A project directory with no version below it.
	body = tarballOf(t, ref, "gnu.org/bash/share")
	if err := unpackAndCompare(bytes.NewReader(body), artifact.ExtTarGz, "gnu.org/bash", got); err == nil || !strings.Contains(err.Error(), "holds no gnu.org/bash/v<version>") {
		t.Errorf("no version directory: %v", err)
	}
	// Two versions in one artifact: the installer would not choose, nor do we.
	two := t.TempDir()
	for _, v := range []string{"gnu.org/bash/v1.0", "gnu.org/bash/v2.0"} {
		writeTree(t, filepath.Join(two, filepath.FromSlash(v)))
	}
	body = tarballOf(t, two, ".")
	if err := unpackAndCompare(bytes.NewReader(body), artifact.ExtTarGz, "gnu.org/bash", got); err == nil || !strings.Contains(err.Error(), "two version directories") {
		t.Errorf("two version directories: %v", err)
	}
	// The flat packing the old tests used is refused: it is not an artifact.
	body = tarballOf(t, ref, ".")
	if err := unpackAndCompare(bytes.NewReader(body), artifact.ExtTarGz, "gnu.org/bash", got); err == nil {
		t.Error("a flat tarball was compared as if it were rooted at the store")
	}
}

func TestUnpackAndCompareRefusals(t *testing.T) {
	if err := unpackAndCompare(strings.NewReader("x"), ".bogus", "a.org", t.TempDir()); err == nil {
		t.Error("an unknown codec must be refused")
	}
	if err := unpackAndCompare(strings.NewReader("not gzip"), artifact.ExtTarGz, "a.org", t.TempDir()); err == nil {
		t.Error("garbage must be refused")
	}
	var junk bytes.Buffer
	jz := gzip.NewWriter(&junk)
	jz.Write(bytes.Repeat([]byte("not a tar header "), 100))
	jz.Close()
	if err := unpackAndCompare(&junk, artifact.ExtTarGz, "a.org", t.TempDir()); err == nil || !strings.Contains(err.Error(), "cannot unpack") {
		t.Errorf("a stream that is not a tar: %v", err)
	}
	var empty bytes.Buffer
	gz := gzip.NewWriter(&empty)
	tar.NewWriter(gz).Close()
	gz.Close()
	bad := empty.Bytes()
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("TMP", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("TEMP", filepath.Join(t.TempDir(), "absent"))
	if err := unpackAndCompare(bytes.NewReader(bad), artifact.ExtTarGz, "a.org", t.TempDir()); err == nil {
		t.Error("no scratch directory must be refused")
	}
}

func TestSameEntryAndWalkFailuresAreErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sameEntry(filepath.Join(dir, "absent"), file, "r"); err == nil {
		t.Error("missing reference entry")
	}
	if err := sameEntry(file, filepath.Join(file, "below"), "r"); err == nil || strings.Contains(err.Error(), "not installed") {
		t.Errorf("an unreadable installed path is not 'not installed': %v", err)
	}
	if err := walkRel(filepath.Join(dir, "absent"), func(string) error { return nil }); err == nil {
		t.Error("walking a missing root")
	}
	if err := sameTree(dir, filepath.Join(dir, "absent")); err == nil {
		t.Error("a missing install")
	}
	// A directory installed under a name that is a file in the artifact differs by kind.
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, "f"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sameEntry(file, filepath.Join(other, "f"), "f"); err == nil {
		t.Error("kind mismatch")
	}
	// A file that cannot be hashed fails the comparison.
	old := fileSum
	t.Cleanup(func() { fileSum = old })
	fileSum = func(string) ([32]byte, error) { return [32]byte{}, errors.New("unreadable") }
	if err := sameEntry(file, file, "f"); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("hash failure: %v", err)
	}
	if _, err := fileDigest(filepath.Join(dir, "absent")); err == nil {
		t.Error("fileDigest of a missing file")
	}
	if _, err := fileDigest(dir); err == nil {
		t.Error("fileDigest of a directory")
	}
}

func TestInstalledBytesFailsOnAnUnreachableRegistry(t *testing.T) {
	err := installedBytes("oci://127.0.0.1:1/seed", seedTarget{path: t.TempDir(), project: "lz4.org", version: "1.10.0"}, "linux", "s390x", "sha256:d")
	if err == nil {
		t.Fatal("an unreachable registry was read")
	}
	if err := installedBytes("", seedTarget{}, "linux", "s390x", "sha256:d"); err == nil {
		t.Fatal("no registry was accepted")
	}
	c, _ := artifact.NewOCIClient("oci://127.0.0.1:1/seed")
	if _, _, _, err := (ociBytes{c}).Pull("lz4.org", "1.10.0", "linux", "s390x"); err == nil {
		t.Fatal("an unreachable registry was pulled")
	}
}
