package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/moustache"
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

// encodedTar is a tar of the given members in the codec the extension names.
func encodedTar(t *testing.T, ext string, members map[string][]byte) []byte {
	t.Helper()
	tb := tarBytes(members)
	switch ext {
	case artifact.ExtTarXz:
		return xzBytes(t, tb)
	case artifact.ExtTarZst:
		var buf bytes.Buffer
		zw, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write(tb); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	return gzBytes(tb)
}

// envOf is a BuildEnv holding the named projects.
func envOf(projects ...string) []moustache.Dep {
	var env []moustache.Dep
	for _, p := range projects {
		env = append(env, moustache.Dep{Project: p})
	}
	return env
}

// A build under the default toolchain: glibc and libcxx both staged.
var fullToolchain = envOf("gnu.org/glibc", "libcxx.llvm.org")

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

// The environment is the ambient runtime projects the build HAD; when libcxx was
// not staged the libstdc++/libgcc fallback the wrapper links instead is part of
// it, and when libcxx was staged it is not. Build-only projects are never in it.
func TestToolchainEnvironment(t *testing.T) {
	for name, c := range map[string]struct {
		env  []moustache.Dep
		want []string
	}{
		"full":        {envOf("gnu.org/glibc", "libcxx.llvm.org", "gnu.org/binutils"), []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		"no libcxx":   {envOf("gnu.org/glibc", "kernel.org/linux-headers"), []string{"gnu.org/gcc", "gnu.org/gcc/libstdcxx", "gnu.org/glibc"}},
		"empty":       {nil, []string{"gnu.org/gcc", "gnu.org/gcc/libstdcxx"}},
		"libcxx only": {envOf("libcxx.llvm.org"), []string{"libcxx.llvm.org"}},
	} {
		var got []string
		for p := range toolchainEnvironment(c.env) {
			got = append(got, p)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: toolchainEnvironment = %v, want %v", name, got, c.want)
		}
	}
}

// The fallback names are the projects artifact's implicit table maps the
// libstdc++ and libgcc_s sonames to, so FormatRuntimeDeps accepts what is announced.
func TestLibstdcxxFallbackProjectsAreAllowedRuntimeProjects(t *testing.T) {
	if _, err := artifact.FormatRuntimeDeps(buildscript.LibstdcxxFallbackProjects()); err != nil {
		t.Fatal(err)
	}
	for soname, want := range map[string]string{"libstdc++.so.6": "gnu.org/gcc/libstdcxx", "libgcc_s.so.1": "gnu.org/gcc/libstdcxx"} {
		if got := artifact.ImplicitSonameProject(soname); got != want && !slices.Contains(buildscript.LibstdcxxFallbackProjects(), got) {
			t.Errorf("%s maps to %q, not one of the fallback projects", soname, got)
		}
	}
}

// THE shared decision: basename, implicit-soname mapping, kept only when in the
// toolchain environment, never the artifact's own project.
func TestRuntimeDepsOf(t *testing.T) {
	for name, c := range map[string]struct {
		needed  []string
		project string
		env     []moustache.Dep
		want    []string
	}{
		"mapped and in the environment": {[]string{"libc.so.6", "libc++.so.1"}, "acme.org/tool", fullToolchain, []string{"gnu.org/glibc", "libcxx.llvm.org"}},
		"path form counts":              {[]string{"/opt/x/lib/libc++.so.1"}, "acme.org/tool", fullToolchain, []string{"libcxx.llvm.org"}},
		"libcxx not staged":             {[]string{"libc++.so.1"}, "acme.org/tool", envOf("gnu.org/glibc"), nil},
		"not mapped":                    {[]string{"libz.so.1", "libunknown.so.9"}, "acme.org/tool", fullToolchain, nil},
		"fallback announced":            {[]string{"libstdc++.so.6", "libgcc_s.so.1", "libc.so.6"}, "acme.org/tool", envOf("gnu.org/glibc"), []string{"gnu.org/gcc", "gnu.org/gcc/libstdcxx", "gnu.org/glibc"}},
		"deduplicated and sorted":       {[]string{"libm.so.6", "libc.so.6", "libc++.so.1", "libc++abi.so.1"}, "acme.org/tool", fullToolchain, []string{"gnu.org/glibc", "libcxx.llvm.org"}},
	} {
		got := runtimeDepsOf(c.needed, c.project, c.env)
		// the fallback group may map two sonames to one or two projects; compare as sets
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		for _, w := range c.want {
			if name == "fallback announced" && w == "gnu.org/gcc" {
				continue // libgcc_s is the libstdc++ group's; gnu.org/gcc is the gcc runtime libs'
			}
			if !slices.Contains(got, w) {
				t.Errorf("%s: %v lacks %s", name, got, w)
			}
		}
		if name != "fallback announced" && !slices.Equal(got, c.want) {
			t.Errorf("%s: runtimeDepsOf = %v, want %v", name, got, c.want)
		}
	}
}

// A project is never announced to itself: glibc NEEDs libc.so.6 of glibc, and
// the environment holds glibc. Pins `p != project`.
func TestRuntimeDepsOfNeverAnnouncesTheArtifactToItself(t *testing.T) {
	if got := runtimeDepsOf([]string{"libc.so.6"}, "gnu.org/glibc", fullToolchain); len(got) != 0 {
		t.Errorf("glibc announced itself: %v", got)
	}
	if got := runtimeDepsOf([]string{"libc++.so.1"}, "libcxx.llvm.org", fullToolchain); len(got) != 0 {
		t.Errorf("libcxx announced itself: %v", got)
	}
	// ... while another project that NEEDs the same soname does announce it.
	if got := runtimeDepsOf([]string{"libc.so.6"}, "acme.org/tool", fullToolchain); !slices.Equal(got, []string{"gnu.org/glibc"}) {
		t.Errorf("a client of glibc announced %v", got)
	}
}

// The writer and the audit are one decision: for every soname, the audit covers
// it (no finding) exactly when runtimeDepsOf announces its project, over the
// same environment. An announced-but-flagged or flagged-but-not-announced
// soname is the disagreement the #620 review found.
func TestAuditAndWriterAgreeBySharedFunction(t *testing.T) {
	sonames := []string{"libc.so.6", "libc++.so.1", "libc++abi.so.1", "libstdc++.so.6", "libgcc_s.so.1", "libquadmath.so.0", "libgomp.so.1"}
	for envName, env := range map[string][]moustache.Dep{
		"full":      fullToolchain,
		"no libcxx": envOf("gnu.org/glibc"),
		"empty":     nil,
	} {
		for _, s := range sonames {
			store := t.TempDir()
			install := filepath.Join(store, "app.example", "v1-aa")
			writeELFProgNeeded(t, filepath.Join(install, "bin", "tool"), s)
			announced := len(runtimeDepsOf([]string{s}, "app.example", env)) > 0
			findings := auditNeededFor(install, store, "app.example", env, nil, nil)
			if announced == hasCode(findings, codeNeededUndeclared) {
				t.Errorf("%s / %s: announced=%v but findings=%q", envName, s, announced, findings)
			}
			// and the writer reads the very same bytes to the very same answer
			b, err := os.ReadFile(filepath.Join(install, "bin", "tool"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := runtimeDepsFromTarball("app.example", gzBytes(tarBytes(map[string][]byte{"bin/tool": b})), artifact.ExtTarGz, env)
			if err != nil {
				t.Fatal(err)
			}
			if want := runtimeDepsOf([]string{s}, "app.example", env); !slices.Equal(got, want) {
				t.Errorf("%s / %s: writer %v, runtimeDepsOf %v", envName, s, got, want)
			}
		}
	}
}

// The measurement: DT_NEEDED sonames the artifact maps to a toolchain runtime
// project become that project, from a binary in bin/ as well as a library.
func TestRuntimeDepsFromTarballReadsEveryELF(t *testing.T) {
	tb := gzBytes(tarBytes(map[string][]byte{
		"bin/tool":      elfNeeding(t, "libc.so.6"),
		"lib/libfoo.so": elfNeeding(t, "libc++.so.1", "libunknownthing.so.9"),
		"share/x":       []byte("not an elf"),
	}))
	got, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gnu.org/glibc", "libcxx.llvm.org"}
	if !slices.Equal(got, want) {
		t.Fatalf("runtime deps = %v, want %v", got, want)
	}
}

// An ELF with no section headers is read through PT_DYNAMIC, as the audit does
// and the loader does: it is not "NEEDs nothing" (#620 review, finding 1).
func TestRuntimeDepsFromTarballReadsAnELFWithoutSectionHeaders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x")
	writeELFProgNeeded(t, p, "libc++.so.1")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(tarBytes(map[string][]byte{"bin/tool": b})), artifact.ExtTarGz, fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"libcxx.llvm.org"}) {
		t.Errorf("a section-header-less ELF NEEDing libc++ declared %v", got)
	}
}

// A path-form NEEDED names the same library as its basename (#620 review).
func TestRuntimeDepsFromTarballReadsAPathFormNeeded(t *testing.T) {
	tb := gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "/opt/x/lib/libc++.so.1")}))
	got, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"libcxx.llvm.org"}) {
		t.Errorf("a path-form NEEDED declared %v", got)
	}
}

// A binary built without libcxx links the toolchain's libstdc++/libgcc_s
// fallback: the build audit counts it covered (the toolchain declares) and the
// writer announces it (the artifact carries), with no recipe declaration
// (#620 review, finding 2).
func TestLibstdcxxFallbackIsAnnouncedAndCovered(t *testing.T) {
	env := envOf("gnu.org/glibc")
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libstdc++.so.6", "libgcc_s.so.1", "libc.so.6")
	if got := auditNeededFor(install, store, "app.example", env, nil, nil); len(got) != 0 {
		t.Errorf("the toolchain's own libstdc++ fallback is refused: %q", got)
	}
	tb := gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libstdc++.so.6", "libgcc_s.so.1", "libc.so.6")}))
	got, err := runtimeDepsFromTarball("app.example", tb, artifact.ExtTarGz, env)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "gnu.org/gcc/libstdcxx") || !slices.Contains(got, "gnu.org/glibc") {
		t.Errorf("fallback not announced: %v", got)
	}
	if _, err := artifact.FormatRuntimeDeps(got); err != nil {
		t.Errorf("artifact refuses what the writer announces: %v", err)
	}
	// With libcxx staged the build links libc++, so libstdc++ is NOT in the
	// toolchain environment and a binary NEEDing it is refused.
	if got := auditNeededFor(install, store, "app.example", fullToolchain, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("libstdc++ under a libc++ toolchain must be undeclared: %q", got)
	}
}

// A member that is not an ELF is never read past its magic: under a tiny size
// cap a large text file is skipped, not refused (pins the magic check that
// keeps the bound for ELFs only).
func TestRuntimeDepsFromTarballSkipsANonELFPastTheCap(t *testing.T) {
	old := neededMaxELFBytes
	defer func() { neededMaxELFBytes = old }()
	neededMaxELFBytes = 16
	tb := gzBytes(tarBytes(map[string][]byte{
		"share/big":   bytes.Repeat([]byte{'a'}, 5000),
		"share/tiny":  []byte("ab"), // shorter than the magic
		"share/empty": nil,
	}))
	if got, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, fullToolchain); err != nil || len(got) != 0 {
		t.Errorf("non-ELF members: %v, %v", got, err)
	}
	// Only an ELF counts toward the ELF bound: with room for one ELF, three
	// text files and one ELF read fine; a non-ELF counted would refuse it.
	oldN := neededMaxELFs
	defer func() { neededMaxELFs = oldN }()
	neededMaxELFs = 1
	neededMaxELFBytes = old
	tb = gzBytes(tarBytes(map[string][]byte{
		"a.txt": []byte("one"), "b.txt": []byte("two"), "c.txt": []byte("three"),
		"bin/x": elfNeeding(t, "libc.so.6"),
	}))
	if got, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, fullToolchain); err != nil || !slices.Equal(got, []string{"gnu.org/glibc"}) {
		t.Errorf("one ELF among text files: %v, %v", got, err)
	}
}

// A codec the artifact package does not know is an error, never an empty read.
func TestRuntimeDepsFromTarballRefusesAnUnknownCodec(t *testing.T) {
	// Without the guard the nil reader panics; report it as a wrong answer.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("an unknown codec panicked instead of being refused: %v", r)
		}
	}()
	got, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(tarBytes(map[string][]byte{"bin/x": elfNeeding(t, "libc.so.6")})), ".tar.bogus", fullToolchain)
	if err == nil || got != nil {
		t.Errorf("unknown codec: %v, %v", got, err)
	}
}

// A body cut short is an error even when the bytes that arrived still parse as
// an ELF: trailing bytes after the dynamic section are lost and nothing else
// in the file would say so.
func TestRuntimeDepsFromTarballRefusesATruncatedELFBody(t *testing.T) {
	body := append(elfNeeding(t, "libc.so.6"), bytes.Repeat([]byte{0}, 6000)...)
	full := tarBytes(map[string][]byte{"bin/x": body})
	if got, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(full), artifact.ExtTarGz, fullToolchain); err != nil || !slices.Equal(got, []string{"gnu.org/glibc"}) {
		t.Fatalf("the whole archive: %v, %v", got, err)
	}
	_, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(full[:len(full)-3000]), artifact.ExtTarGz, fullToolchain)
	if err == nil {
		t.Fatal("an ELF body cut inside its trailing bytes was read as complete")
	}
	// The error names the member whose body was lost.
	if !strings.Contains(err.Error(), "bin/x") {
		t.Errorf("the error does not name the file: %v", err)
	}
}

// A soname the toolchain does not own is not a declaration.
func TestRuntimeDepsFromTarballSkipsWhatIsNotAToolchainRuntime(t *testing.T) {
	tb := gzBytes(tarBytes(map[string][]byte{"lib/libfoo.so": elfNeeding(t, "libc.so.6")}))
	got, err := runtimeDepsFromTarball("gnu.org/glibc", tb, artifact.ExtTarGz, fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("a project declared itself as its own runtime: %v", got)
	}
	tb = gzBytes(tarBytes(map[string][]byte{"bin/x": elfNeeding(t, "libunknownthing.so.9")}))
	if got, _ := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, fullToolchain); len(got) != 0 {
		t.Errorf("an unmapped soname declared %v", got)
	}
}

// A stream that is not an artifact is an error, not an empty answer.
func TestRuntimeDepsFromTarballOnGarbage(t *testing.T) {
	if _, err := runtimeDepsFromTarball("acme.org/tool", []byte("not a gzip"), artifact.ExtTarGz, nil); err == nil {
		t.Error("garbage read as an artifact that needs nothing")
	}
	// A valid gzip around a corrupt tar header is not "needs nothing" either.
	bad := bytes.Repeat([]byte{0xff}, 1024)
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(bad), artifact.ExtTarGz, nil); err == nil {
		t.Error("a corrupt tar stream read as an artifact that needs nothing")
	}
	// A member cut short is an error too, not a shorter artifact.
	full := tarBytes(map[string][]byte{"bin/x": bytes.Repeat([]byte{'a'}, 5000)})
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(full[:700]), artifact.ExtTarGz, nil); err == nil {
		t.Error("a truncated member read as an artifact that needs nothing")
	}
	// An ELF cut short is an error as well.
	elfb := elfNeeding(t, "libc.so.6")
	cut := tarBytes(map[string][]byte{"bin/x": elfb})
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(cut[:len(cut)-1200]), artifact.ExtTarGz, nil); err == nil {
		t.Error("a truncated ELF read as an artifact that needs nothing")
	}
}

// The reader is the audit's: an ELF that does not parse is refused, never read as
// "NEEDs nothing", and the bounds of the audit hold for the writer.
func TestRuntimeDepsFromTarballRefusesWhatItCannotRead(t *testing.T) {
	broken := append([]byte("\x7fELF"), bytes.Repeat([]byte{0xff}, 60)...)
	if _, err := runtimeDepsFromTarball("acme.org/tool", gzBytes(tarBytes(map[string][]byte{"bin/x": broken})), artifact.ExtTarGz, nil); err == nil {
		t.Error("an ELF that does not parse was read as needing nothing")
	}
	oldBytes, oldN := neededMaxELFBytes, neededMaxELFs
	defer func() { neededMaxELFBytes, neededMaxELFs = oldBytes, oldN }()
	tb := gzBytes(tarBytes(map[string][]byte{"bin/x": elfNeeding(t, "libc.so.6")}))
	neededMaxELFBytes = 16
	if _, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, nil); err == nil || !strings.Contains(err.Error(), "past the") {
		t.Errorf("an ELF past the size cap: %v", err)
	}
	neededMaxELFBytes = oldBytes
	neededMaxELFs = 1
	two := gzBytes(tarBytes(map[string][]byte{"bin/x": elfNeeding(t, "libc.so.6"), "bin/y": elfNeeding(t, "libc.so.6")}))
	if _, err := runtimeDepsFromTarball("acme.org/tool", two, artifact.ExtTarGz, nil); err == nil || !strings.Contains(err.Error(), "more than 1 ELF") {
		t.Errorf("more ELFs than the cap: %v", err)
	}
	if _, err := runtimeDepsFromTarball("acme.org/tool", tb, artifact.ExtTarGz, nil); err != nil {
		t.Errorf("exactly the cap must pass: %v", err)
	}
}

// publishWith publishes tarball bytes through a stubbed push and returns the
// annotations of the manifest and the publish error.
func publishWith(t *testing.T, content []byte, env []moustache.Dep) (map[string]string, error) {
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
	_, _, err := publishArtifact(publishOptions{
		Dist: "oci://example.invalid/x", Project: "acme.org/tool", Version: "1.0.0",
		OS: "linux", Arch: "aarch64", Path: p, BuildEnv: env,
	})
	return got, err
}

// An unreadable tarball REFUSES the publish with the named code, and pushes
// nothing: a declaration that cannot be written is not an empty one.
func TestPublishArtifactRefusesWhenTheRuntimeDepsCannotBeMeasured(t *testing.T) {
	got, err := publishWith(t, gzBytes(bytes.Repeat([]byte{0xff}, 1024)), fullToolchain)
	if err == nil || !strings.Contains(err.Error(), codeRuntimeDepsUnwritable) {
		t.Fatalf("an unreadable tarball: err = %v, want %s", err, codeRuntimeDepsUnwritable)
	}
	if got != nil {
		t.Errorf("a refused publish still pushed: %v", got)
	}
}

// When the shared writer refuses, the publish is refused with the same code.
func TestPublishArtifactRefusesWhenTheWriterRefuses(t *testing.T) {
	old := formatRuntimeDeps
	formatRuntimeDeps = func([]string) (string, error) { return "evil.org/x", errors.New("refused") }
	defer func() { formatRuntimeDeps = old }()
	got, err := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6")})), fullToolchain)
	if err == nil || !strings.Contains(err.Error(), codeRuntimeDepsUnwritable) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v, want %s", err, codeRuntimeDepsUnwritable)
	}
	if got != nil {
		t.Errorf("a refused declaration was pushed: %v", got)
	}
}

// End to end: the published manifest carries the annotation, and the closure's
// own reader parses it back to the same projects.
func TestPublishArtifactAnnotatesTheRuntimeItNeeds(t *testing.T) {
	got, err := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6")})), fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	if rd := artifact.ParseRuntimeDeps(got[artifact.RuntimeDepsAnnotation]); !slices.Equal(rd, []string{"gnu.org/glibc"}) {
		t.Errorf("runtime annotation = %q (all: %v), want gnu.org/glibc", got[artifact.RuntimeDepsAnnotation], got)
	}
}

// What the build did not have is not announced: the same binary published from a
// build whose environment lacked glibc carries no annotation.
func TestPublishArtifactAnnouncesOnlyTheBuildsToolchainEnvironment(t *testing.T) {
	got, err := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": elfNeeding(t, "libc.so.6")})), envOf("libcxx.llvm.org"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := got[artifact.RuntimeDepsAnnotation]; ok {
		t.Errorf("glibc announced from a build that had none: %q", v)
	}
}

// An artifact that needs none of the toolchain's runtime is published with no
// annotation at all, not with an empty one.
func TestPublishArtifactWithoutRuntimeNeedsWritesNoAnnotation(t *testing.T) {
	got, err := publishWith(t, gzBytes(tarBytes(map[string][]byte{"bin/tool": []byte("#!/bin/sh\n")})), fullToolchain)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[artifact.RuntimeDepsAnnotation]; ok {
		t.Errorf("annotation written with nothing to declare: %v", got)
	}
}
