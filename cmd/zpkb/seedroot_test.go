package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

func mkVersions(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, r := range rels {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(r), "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeedTargetsListsEveryProjectVersion(t *testing.T) {
	root := t.TempDir()
	// Project names carry slashes; v8.dev looks like a version and is a project.
	mkVersions(t, root, "gnu.org/make/v4.4.1", "go.dev/v1.23.0", "go.dev/v1.22.0", "v8.dev/v12.0", "g.org/v8.dev/v12.0")
	if err := os.MkdirAll(filepath.Join(root, "empty.org"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v1.stray"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := seedTargets(root + string(filepath.Separator))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, g.project+"@"+g.version)
	}
	want := "g.org/v8.dev@12.0 gnu.org/make@4.4.1 go.dev@1.22.0 go.dev@1.23.0 v8.dev@12.0"
	if strings.Join(names, " ") != want {
		t.Fatalf("got %v, want %s", names, want)
	}
}

// An installed tree holds directories of its own, and one may be named like a
// version (libstdcxx's python/libstdcxx/v6, run 47422979503); a project segment
// may be named like one too (pcre.org/v2). The install is the first version
// directory that holds no version directory, and nothing inside it is a target.
func TestSeedTargetsStopsAtTheInstallAndKeepsVersionNamedProjectSegments(t *testing.T) {
	root := t.TempDir()
	mkVersions(t, root,
		"gnu.org/gcc/libstdcxx/v16.2.0-hab/share/gcc-16.2.0/python/libstdcxx/v6",
		"pcre.org/v2/v10.44-hcd",
		"gnu.org/glibc/v2.44.0-huygmob6pipxqlppx/lib/glibc-2.44",
	)
	got, err := seedTargets(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, g.project+"@"+g.version)
	}
	want := "gnu.org/gcc/libstdcxx@16.2.0-hab gnu.org/glibc@2.44.0-huygmob6pipxqlppx pcre.org/v2@10.44-hcd"
	if strings.Join(names, " ") != want {
		t.Fatalf("got %v, want %s", names, want)
	}
}

// A version directory that cannot be listed cannot be told from a project
// segment: refused, never taken for an install.
func TestSeedTargetsRefusesAnUnreadableVersionDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	root := t.TempDir()
	mkVersions(t, root, "a.org/v1.0")
	locked := filepath.Join(root, "a.org", "v1.0")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if got, err := seedTargets(root); err == nil || !strings.Contains(err.Error(), "reading") {
		t.Errorf("an unreadable version directory: %v %v", got, err)
	}
}

func TestIsVersionDir(t *testing.T) {
	for name, want := range map[string]bool{
		"v1": true, "v12.0": true, "v16.2.0-hab": true, "v2.44.0-huygmob6pipxqlppx": true, "v1.0rc1": true, "v2.0.rc1-hb": true,
		"v8.dev": false, "v9.dev": false, "v": false, "x1.0": false, "v1..0": false, "v.1": false, "vx": false,
	} {
		if got := isVersionDir(name); got != want {
			t.Errorf("isVersionDir(%q) = %v, want %v", name, got, want)
		}
	}
}

// A seed-marked prefix (the pass-1 seed glibc staged into the build
// environment) is not asked of the pass-1 registry: it is accepted when a
// verified provenance under the root names it with the digest its marker holds,
// and refused otherwise.
func TestOriginSeededRootJudgesASeedMarkedPrefixByTheProvenancesThatNameIt(t *testing.T) {
	t.Setenv("ZPKG_VERIFY", "1")
	root := t.TempDir()
	mkVersions(t, root, "a.org/v1.0", "gnu.org/glibc/v2.44.0-hseed")
	stubVerifiedBy(t, nil)
	oldProv, oldMark := seedProvenance, seedPrefix
	t.Cleanup(func() { seedProvenance, seedPrefix = oldProv, oldMark })
	var asked []string
	named := `{"predicate":{"buildDefinition":{"resolvedDependencies":[{"uri":"` + purlPrefix + `gnu.org/glibc@2.44.0","digest":{"sha256":"5eed"}}]}}}`
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		asked = append(asked, project)
		return "l", "sha256:d", []byte(named), nil
	}
	marker := "sha256:5eed"
	seedPrefix = func(p string) (string, bool, error) {
		if strings.Contains(p, "glibc") {
			return marker, true, nil
		}
		return "", false, nil
	}
	oldDist := seedDist
	t.Cleanup(func() { seedDist = oldDist })
	seedDist = "oci://seed/registry"
	var compared []string
	var seedBytesErr error
	installedBytes = func(dist string, tg seedTarget, _, _, digest string) error {
		compared = append(compared, dist+" "+tg.project+"@"+tg.version+" "+digest)
		if dist == seedDist {
			return seedBytesErr
		}
		return nil
	}
	args := []string{"--platform", "linux/s390x", "--dist", "oci://x/y", "--seeded", "--root", root}
	var out, errOut bytes.Buffer
	if code := runOrigin(args, &out, &errOut); code != 0 {
		t.Fatalf("a seed prefix a provenance names: %d %q", code, errOut.String())
	}
	if strings.Join(asked, " ") != "a.org" {
		t.Errorf("the pass-1 registry was asked about %v; the seed prefix must not be", asked)
	}
	// The seed's BYTES are compared, against the seed registry, under the
	// version the provenance names, with the material's digest.
	if want := "oci://x/y a.org@1.0 sha256:d|oci://seed/registry gnu.org/glibc@2.44.0 sha256:5eed"; strings.Join(compared, "|") != want {
		t.Errorf("compared %v, want %s", compared, want)
	}
	seedBytesErr = errors.New("glibc/lib/libc.so.6 differs from the artifact's")
	errOut.Reset()
	if code := runOrigin(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "the seed's bytes") || !strings.Contains(errOut.String(), "libc.so.6") {
		t.Errorf("a seed prefix whose bytes differ: %d %q", code, errOut.String())
	}
	seedBytesErr = nil
	for _, m := range []string{"sha256:0ther", ""} {
		marker = m
		errOut.Reset()
		if code := runOrigin(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "gnu.org/glibc 2.44.0-hseed") || !strings.Contains(errOut.String(), "no verified pass-1 provenance") {
			t.Errorf("marker %q no provenance names: %d %q", m, code, errOut.String())
		}
	}
	marker = "sha256:5eed"
	// A marker forged on another project, its digest named by a provenance:
	// only the seed's glibc is ever staged, so it is refused (review of #592).
	forged := t.TempDir()
	mkVersions(t, forged, "a.org/v1.0", "gnu.org/gcc/v14.2.0-hforged")
	gcc := `{"predicate":{"buildDefinition":{"resolvedDependencies":[{"uri":"` + purlPrefix + `gnu.org/gcc@14.2.0","digest":{"sha256":"5eed"}}]}}}`
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		return "l", "sha256:d", []byte(gcc), nil
	}
	seedPrefix = func(p string) (string, bool, error) {
		if strings.Contains(p, "gcc") {
			return marker, true, nil
		}
		return "", false, nil
	}
	fargs := []string{"--platform", "linux/s390x", "--dist", "oci://x/y", "--seeded", "--root", forged}
	errOut.Reset()
	if code := runOrigin(fargs, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "gnu.org/gcc 14.2.0-hforged") || !strings.Contains(errOut.String(), "only the seed's glibc") {
		t.Errorf("a forged marker on gcc: %d %q", code, errOut.String())
	}
	// A marker naming a pass-1 artifact's own digest is not the seed's.
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		return "l", "sha256:5eed", []byte(named), nil
	}
	seedPrefix = func(p string) (string, bool, error) {
		if strings.Contains(p, "glibc") {
			return marker, true, nil
		}
		return "", false, nil
	}
	errOut.Reset()
	if code := runOrigin(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "a pass-1 artifact's own") {
		t.Errorf("a marker naming a verified artifact's digest: %d %q", code, errOut.String())
	}
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		return "l", "sha256:d", []byte(named), nil
	}
	seedPrefix = func(p string) (string, bool, error) {
		if strings.Contains(p, "glibc") {
			return "", true, errors.New("marker is a symlink")
		}
		return "", false, nil
	}
	errOut.Reset()
	if code := runOrigin(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "seed marker cannot be read") {
		t.Errorf("an unreadable marker: %d %q", code, errOut.String())
	}
	// A provenance that does not parse vouches for nothing.
	seedPrefix = func(string) (string, bool, error) { return "", false, nil }
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		return "l", "sha256:d", []byte("{"), nil
	}
	errOut.Reset()
	if code := runOrigin(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "provenance") {
		t.Errorf("an unparsable provenance: %d %q", code, errOut.String())
	}
}

func TestSeedTargetsRefusesAnEmptyOrMissingRoot(t *testing.T) {
	empty := t.TempDir()
	if _, err := seedTargets(empty); err == nil || !strings.Contains(err.Error(), "nothing to verify") {
		t.Errorf("an empty root: %v", err)
	}
	// A project directory with no version below it, and a v<digit> directory
	// directly under the root, are not installs either.
	mkVersions(t, empty)
	for _, d := range []string{"v9.dev/docs", "v9.0/docs", "v9.1-hab/docs"} {
		if err := os.MkdirAll(filepath.Join(empty, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := seedTargets(empty); err == nil || !strings.Contains(err.Error(), "nothing to verify") {
		t.Errorf("no version below a project: %v", err)
	}
	if _, err := seedTargets(filepath.Join(empty, "absent")); err == nil || !strings.Contains(err.Error(), "reading") {
		t.Errorf("a missing root: %v", err)
	}
}

// stubVerifiedBy answers each project from its own error.
func stubVerifiedBy(t *testing.T, fails map[string]error) *[]string {
	t.Helper()
	o := seededOrigin()
	d, p, r := signedFixture(t, o)
	old, oldBytes := sourceVerified, installedBytes
	t.Cleanup(func() { sourceVerified, installedBytes = old, oldBytes })
	installedBytes = func(_ string, _ seedTarget, _, _, digest string) error {
		if digest != d {
			return errors.New("bytes compared against the wrong digest")
		}
		return nil
	}
	var asked []string
	sourceVerified = func(_, project, version, _, _ string) (string, [][]byte, []artifact.Referrer, error) {
		asked = append(asked, project+"@"+version)
		if err := fails[project]; err != nil {
			return "", nil, nil, err
		}
		return d, p, r, nil
	}
	return &asked
}

func TestOriginSeededRootChecksEveryArtifactAndFailsOnAnyOne(t *testing.T) {
	t.Setenv("ZPKG_VERIFY", "1")
	root := t.TempDir()
	mkVersions(t, root, "a.org/v1.0", "b.org/v2.0", "c.org/v3.0")
	args := func(extra ...string) []string {
		return append([]string{"--platform", "linux/s390x", "--dist", "oci://x/y", "--seeded", "--root", root}, extra...)
	}

	asked := stubVerifiedBy(t, nil)
	var out, errOut bytes.Buffer
	if code := runOrigin(args(), &out, &errOut); code != 0 || out.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("every artifact seeded: %d out=%q err=%q", code, out.String(), errOut.String())
	}
	if len(*asked) < 3 {
		t.Fatalf("not every artifact was asked about: %v", *asked)
	}

	// One refusal fails the whole, and both bad ones are named.
	stubVerifiedBy(t, map[string]error{"a.org": errors.New("registry down"), "c.org": errors.New("registry down")})
	errOut.Reset()
	code := runOrigin(args(), &out, &errOut)
	msg := errOut.String()
	if code != 1 || !strings.Contains(msg, "2 of 3") || !strings.Contains(msg, "a.org 1.0") || !strings.Contains(msg, "c.org 3.0") || strings.Contains(msg, "b.org") {
		t.Errorf("a failing artifact: %d %q", code, msg)
	}

	// The ledger digest applies to every artifact.
	stubVerifiedBy(t, nil)
	errOut.Reset()
	if code := runOrigin(args("--seed-ledger-sha256", strings.Repeat("1", 64)), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "3 of 3") {
		t.Errorf("another ledger: %d %q", code, errOut.String())
	}
}

func TestOriginSeededRootRefusesAnEmptyRootAndItsContradictions(t *testing.T) {
	t.Setenv("ZPKG_VERIFY", "1")
	stubVerifiedBy(t, nil)
	var out, errOut bytes.Buffer
	if code := runOrigin([]string{"--platform", "linux/s390x", "--dist", "oci://x/y", "--seeded", "--root", t.TempDir()}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "nothing to verify") {
		t.Errorf("an empty root: %d %q", code, errOut.String())
	}
	for _, args := range [][]string{
		{"--root", t.TempDir()},
		{"--seeded", "--root", t.TempDir(), "acme.org/tool", "1.2.3"},
		{"--promotable", "--seeded", "--root", t.TempDir()},
	} {
		errOut.Reset()
		if code := runOrigin(args, &out, &errOut); code != 2 {
			t.Errorf("%v: exit %d, %q", args, code, errOut.String())
		}
	}
}
