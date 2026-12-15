package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
	"github.com/go-zpkg/zpkb/moustache"
)

// codeRuntimeDepsUnwritable is the stable code (docs/refusal-codes.md) of a
// publish refused because the runtime-dependencies annotation could not be
// measured or formatted. A declaration the builder cannot write is not an empty
// one: the artifact would reach consumers with the guess #619 retires.
const codeRuntimeDepsUnwritable = "PUBLISH-RUNTIMEDEPS-UNWRITABLE"

// ToolchainRuntimeProjects are the projects of the ambient toolchain that a
// BUILT program needs again at RUN time: the libraries the toolchain's compiler
// links into every binary it produces.
//
// Derived from buildscript.ZpkxAmbientProjects, not listed a second time: that
// slice is the toolchain's one declaration of what it injects, and a fifth
// member added there must not be missed here. What is subtracted is what the
// toolchain needs only while BUILDING (kernel headers, binutils); those are
// named once, below, and a project not named stays a runtime project.
func ToolchainRuntimeProjects() []string {
	buildOnly := []string{"kernel.org/linux-headers", "gnu.org/binutils"}
	var out []string
	for _, p := range buildscript.ZpkxAmbientProjects() {
		if !slices.Contains(buildOnly, p) {
			out = append(out, p)
		}
	}
	return out
}

// toolchainEnvironment is the set of toolchain-runtime projects THIS build had:
// the ambient runtime projects present in its BuildEnv (libcxx only when it was
// staged) and, when libcxx was not, the libstdc++/libgcc fallback the wrapper
// links instead (buildscript.LibstdcxxFallbackProjects).
func toolchainEnvironment(buildEnv []moustache.Dep) map[string]bool {
	runtime := ToolchainRuntimeProjects()
	env := map[string]bool{}
	for _, d := range buildEnv {
		if slices.Contains(runtime, d.Project) {
			env[d.Project] = true
		}
	}
	if !env["libcxx.llvm.org"] {
		for _, p := range buildscript.LibstdcxxFallbackProjects() {
			env[p] = true
		}
	}
	return env
}

// runtimeDepsOf is THE function that decides which toolchain-runtime projects an
// artifact announces; the publish-side writer and the build-time audit both call
// it, so they agree by construction (go-zpkg/zpkb#619, #620 review).
//
// needed are DT_NEEDED strings as read by neededOfELF (PT_DYNAMIC first). Each
// is reduced to its basename, as the audit does (a path-form NEEDED such as
// /opt/x/lib/libc++.so.1 names the same library), mapped to its project with
// artifact.ImplicitSonameProject, and kept ONLY when that project was in this
// build's toolchain environment and is not the artifact's own project. The
// result is sorted and deduplicated.
func runtimeDepsOf(needed []string, project string, buildEnv []moustache.Dep) []string {
	env := toolchainEnvironment(buildEnv)
	seen := map[string]bool{}
	for _, s := range needed {
		p := artifact.ImplicitSonameProject(filepath.Base(s))
		if p != "" && p != project && env[p] {
			seen[p] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// formatRuntimeDeps is a seam so a test can make the writer refuse.
var formatRuntimeDeps = artifact.FormatRuntimeDeps

// runtimeDepsFromTarball measures the DT_NEEDED of every ELF in the tarball,
// wherever it sits (a binary in bin/ links libc as surely as a library in lib/
// does), and names what runtimeDepsOf keeps. An ELF it cannot read is an error,
// never "no NEEDED": the audit refuses the same file (BUILD-NEEDED-UNREADABLE).
//
// Memory is bounded: a tar entry is read only when its first four bytes are the
// ELF magic, at most neededMaxELFBytes of it, and at most neededMaxELFs of them.
func runtimeDepsFromTarball(project string, tarball []byte, ext string, buildEnv []moustache.Dep) ([]string, error) {
	r, closeFn, err := artifact.Decompressor(ext, bytes.NewReader(tarball))
	if err != nil {
		return nil, err
	}
	defer closeFn()
	var all []string
	seen := map[string]bool{}
	elfs := 0
	tr := tar.NewReader(r)
	// The loop runs while Next succeeds; the one check after it separates the
	// end of the archive from a corrupt one. A body cut short is not checked in
	// the loop: the reader's error is sticky and the next Next returns it.
	var hdr *tar.Header
	hdr, err = tr.Next()
	for ; err == nil; hdr, err = tr.Next() {
		var magic [4]byte
		// Non-regular entries and short ones have no ELF magic to find: the array
		// starts zeroed and a short read leaves it unequal to the magic, so the
		// count read is not needed (a corrupt body surfaces at the next Next).
		_, _ = io.ReadFull(tr, magic[:])
		if string(magic[:]) != "\x7fELF" {
			continue
		}
		if elfs++; elfs > neededMaxELFs {
			return nil, fmt.Errorf("more than %d ELF files in the artifact", neededMaxELFs)
		}
		// At most the cap is read; one byte past it makes neededOfELF refuse the
		// file as past the cap, which is the audit's own check.
		rest, rerr := io.ReadAll(io.LimitReader(tr, neededMaxELFBytes))
		if rerr != nil {
			return nil, fmt.Errorf("%s: %w", hdr.Name, rerr)
		}
		b := append(magic[:], rest...)
		needed, _, nerr := neededOfELF(bytes.NewReader(b), int64(len(b)))
		if nerr != nil {
			return nil, fmt.Errorf("%s: %w", hdr.Name, nerr)
		}
		for _, s := range needed {
			if !seen[s] { // a tree has thousands of ELFs and a few dozen distinct sonames
				seen[s] = true
				all = append(all, s)
			}
		}
	}
	if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return runtimeDepsOf(all, project, buildEnv), nil
}
