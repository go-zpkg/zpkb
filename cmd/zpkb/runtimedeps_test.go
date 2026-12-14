package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
)

// elfNeeding is an ELF64 whose DT_NEEDED names the given sonames.
func elfNeeding(t *testing.T, needed ...string) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "x")
	writeELFNeeded(t, p, needed...)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The toolchain's runtime is DERIVED from its one declaration: whatever
// ZpkxAmbientProjects injects is runtime unless it is named build-only, so a
// fifth member cannot be added there and missed here.
func TestToolchainRuntimeProjectsAreDerivedFromTheAmbientDeclaration(t *testing.T) {
	got := ToolchainRuntimeProjects()
	want := []string{"gnu.org/glibc", "libcxx.llvm.org"}
	if !slices.Equal(got, want) {
		t.Fatalf("ToolchainRuntimeProjects = %v, want %v", got, want)
	}
	for _, p := range got {
		if !slices.Contains(buildscript.ZpkxAmbientProjects(), p) {
			t.Errorf("%s is a runtime project but not an ambient one", p)
		}
	}
}

// The measurement: DT_NEEDED sonames the artifact map to a toolchain runtime
// project become that project, from a binary in bin/ as well as a library.
func TestRuntimeDepsFromTarballReadsEveryELF(t *testing.T) {
	tb := gzBytes(tarBytes(map[string][]byte{
		"bin/tool":      elfNeeding(t, "libc.so.6"),
		"lib/libfoo.so": elfNeeding(t, "libc++.so.1", "libunknownthing.so.9"),
		"share/x":       []byte("not an elf"),
	}))
	got, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gnu.org/glibc", "libcxx.llvm.org"}
	if !slices.Equal(got, want) {
		t.Fatalf("runtime deps = %v, want %v", got, want)
	}
}

// A soname the toolchain does not own is not a declaration, and neither is the
// artifact's own project: glibc needs libc.so.6 of itself.
func TestRuntimeDepsFromTarballSkipsWhatIsNotAToolchainRuntime(t *testing.T) {
	tb := gzBytes(tarBytes(map[string][]byte{"lib/libfoo.so": elfNeeding(t, "libc.so.6")}))
	got, err := runtimeDepsFromTarball("gnu.org/glibc", tb, artifact.ExtTarGz)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("a project declared itself as its own runtime: %v", got)
	}
	tb = gzBytes(tarBytes(map[string][]byte{"bin/x": elfNeeding(t, "libunknownthing.so.9")}))
	if got, _ := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz); len(got) != 0 {
		t.Errorf("an unmapped soname declared %v", got)
	}
}

// A stream that is not an artifact is an error, not an empty answer.
func TestRuntimeDepsFromTarballOnGarbage(t *testing.T) {
	if _, err := runtimeDepsFromTarball("acme.org/tool", []byte("not a gzip"), artifact.ExtTarGz); err == nil {
		t.Error("garbage read as an artifact that needs nothing")
	}
	// A valid gzip around a corrupt tar header is not "needs nothing" either.
	bad := bytes.Repeat([]byte{0xff}, 1024)
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(bad), artifact.ExtTarGz); err == nil {
		t.Error("a corrupt tar stream read as an artifact that needs nothing")
	}
	// A member cut short is an error too, not a shorter artifact.
	full := tarBytes(map[string][]byte{"bin/x": bytes.Repeat([]byte{'a'}, 5000)})
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(full[:700]), artifact.ExtTarGz); err == nil {
		t.Error("a truncated member read as an artifact that needs nothing")
	}
}

// publishWith publishes tarball bytes through a stubbed push and returns the
// annotations of the manifest.
func publishWith(t *testing.T, content []byte) map[string]string {
	t.Helper()
	var got map[string]string
	oldPush := ociPush
	ociPush = func(_, _, _, _, _ string, _ []byte, _ string, _ []artifact.Referrer, ann map[string]string) (ocispec.Descriptor, error) {
		got = ann
		return ocispec.Descriptor{}, nil
	}
	defer func() { ociPush = oldPush }()
	p := filepath.Join(t.TempDir(), "v1.0.0"+artifact.ExtTarGz)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishArtifact(publishOptions{
		Dist: "oci://example.invalid/x", Project: "acme.org/tool", Version: "1.0.0",
		OS: "linux", Arch: "aarch64", Path: p,
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// An unreadable tarball is reported, not a reason to refuse the publish, and it
// declares nothing.
func TestPublishArtifactWithAnUnreadableTarballDeclaresNothing(t *testing.T) {
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldErr := os.Stderr
	os.Stderr = wr
	got := publishWith(t, gzBytes(bytes.Repeat([]byte{0xff}, 1024)))
	os.Stderr = oldErr
	wr.Close()
	logged, _ := io.ReadAll(rd)
	if !bytes.Contains(logged, []byte("could not read the runtime dependencies")) {
		t.Errorf("an unreadable tarball was not reported: %q", logged)
	}
	if v, ok := got[artifact.RuntimeDepsAnnotation]; ok {
		t.Errorf("an unreadable tarball declared %q", v)
	}
}

// When the shared writer refuses, no annotation is written.
func TestPublishArtifactWritesNothingWhenTheWriterRefuses(t *testing.T) {
	old := formatRuntimeDeps
	formatRuntimeDeps = func([]string) (string, error) { return "evil.org/x", errors.New("refused") }
	defer func() { formatRuntimeDeps = old }()
	got := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6")})))
	if v, ok := got[artifact.RuntimeDepsAnnotation]; ok {
		t.Errorf("a refused declaration was written: %q", v)
	}
}

// End to end: the published manifest carries the annotation, and the closure's
// own reader parses it back to the same projects.
func TestPublishArtifactAnnotatesTheRuntimeItNeeds(t *testing.T) {
	var got map[string]string
	oldPush := ociPush
	ociPush = func(_, _, _, _, _ string, _ []byte, _ string, _ []artifact.Referrer, ann map[string]string) (ocispec.Descriptor, error) {
		got = ann
		return ocispec.Descriptor{}, nil
	}
	defer func() { ociPush = oldPush }()

	p := filepath.Join(t.TempDir(), "v1.0.0"+artifact.ExtTarGz)
	if err := os.WriteFile(p, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6")})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishArtifact(publishOptions{
		Dist: "oci://example.invalid/x", Project: "acme.org/tool", Version: "1.0.0",
		OS: "linux", Arch: "aarch64", Path: p,
	}); err != nil {
		t.Fatal(err)
	}
	if rd := artifact.ParseRuntimeDeps(got[artifact.RuntimeDepsAnnotation]); !slices.Equal(rd, []string{"gnu.org/glibc"}) {
		t.Errorf("runtime annotation = %q (all: %v), want gnu.org/glibc", got[artifact.RuntimeDepsAnnotation], got)
	}
}

// An artifact that needs none of the toolchain's runtime is published with no
// annotation at all, not with an empty one.
func TestPublishArtifactWithoutRuntimeNeedsWritesNoAnnotation(t *testing.T) {
	var got map[string]string
	oldPush := ociPush
	ociPush = func(_, _, _, _, _ string, _ []byte, _ string, _ []artifact.Referrer, ann map[string]string) (ocispec.Descriptor, error) {
		got = ann
		return ocispec.Descriptor{}, nil
	}
	defer func() { ociPush = oldPush }()

	p := filepath.Join(t.TempDir(), "v1.0.0"+artifact.ExtTarGz)
	if err := os.WriteFile(p, gzBytes(tarBytes(map[string][]byte{"bin/tool": []byte("#!/bin/sh\n")})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := publishArtifact(publishOptions{
		Dist: "oci://example.invalid/x", Project: "acme.org/tool", Version: "1.0.0",
		OS: "linux", Arch: "aarch64", Path: p,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[artifact.RuntimeDepsAnnotation]; ok {
		t.Errorf("annotation written with nothing to declare: %v", got)
	}
}
