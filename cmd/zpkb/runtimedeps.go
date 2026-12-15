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
)

// codeRuntimeDepsUnwritable is the stable code (docs/refusal-codes.md) of a
// publish refused because the runtime-dependencies annotation could not be
// measured or formatted. A declaration the builder cannot write is not an empty
// one: the artifact would reach consumers with the guess #619 retires.
const codeRuntimeDepsUnwritable = "PUBLISH-RUNTIMEDEPS-UNWRITABLE"

// toolchainEnvironment is the set of toolchain-runtime projects THIS build had:
// what the wrapper really linked in, as recorded by the build
// (build.Result.Toolchain, from buildscript.ActualToolchainRuntime).
//
// ⛔ NOT derived from the build's BuildEnv: that holds only the recipe's
// DECLARED dependencies, while the wrapper adds glibc and libcxx to every zpkx
// build on its own, so a BuildEnv-derived environment announced nothing for a
// recipe that did not name them (go-zpkg/zpkb#620 review).
func toolchainEnvironment(toolchain []string) map[string]bool {
	env := make(map[string]bool, len(toolchain))
	for _, p := range toolchain {
		env[p] = true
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
func runtimeDepsOf(needed []string, project string, toolchain []string) []string {
	env := toolchainEnvironment(toolchain)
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
func runtimeDepsFromTarball(project string, tarball []byte, ext string, toolchain []string) ([]string, error) {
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
	return runtimeDepsOf(all, project, toolchain), nil
}
