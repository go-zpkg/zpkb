package main

import (
	"archive/tar"
	"bytes"
	"debug/elf"
	"io"
	"slices"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
)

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

// formatRuntimeDeps is a seam so a test can make the writer refuse.
var formatRuntimeDeps = artifact.FormatRuntimeDeps

// runtimeDepsFromTarball names the toolchain-runtime projects an artifact's
// ELFs need but do not carry: for every DT_NEEDED soname of every ELF in the
// tarball, the project artifact.ImplicitSonameProject maps it to, kept when it
// is a toolchain-runtime project other than the artifact itself.
//
// This is the DECLARATION that go-zpkg/zpkb#619 asks for: measured from the
// bytes that were built, written beside the artifact, read back by the closure
// (artifact.RuntimeDepsAnnotation) so that no consumer has to guess which
// project a soname belongs to. Unlike sonamesFromTarball it reads every ELF in
// the tarball, wherever it sits: a binary in bin/ links libc as surely as a
// library in lib/ does.
func runtimeDepsFromTarball(project string, tarball []byte, ext string) ([]string, error) {
	r, closeFn, err := artifact.Decompressor(ext, bytes.NewReader(tarball))
	if err != nil {
		return nil, err
	}
	defer closeFn()
	runtime := ToolchainRuntimeProjects()
	seen := map[string]bool{}
	tr := tar.NewReader(r)
	// The loop runs while Next succeeds; the one check after it separates the
	// end of the archive from a corrupt one. A body cut short is not checked in
	// the loop: the reader's error is sticky and the next Next returns it.
	_, err = tr.Next()
	for ; err == nil; _, err = tr.Next() {
		// Non-regular entries have empty bodies and fail the ELF parse below.
		b, _ := io.ReadAll(tr)
		f, perr := elf.NewFile(bytes.NewReader(b))
		if perr != nil {
			continue // not an ELF, or not a parseable one: it needs nothing we can name
		}
		needed, _ := f.DynString(elf.DT_NEEDED)
		f.Close()
		for _, soname := range needed {
			p := artifact.ImplicitSonameProject(soname)
			if p != "" && p != project && slices.Contains(runtime, p) {
				seen[p] = true
			}
		}
	}
	if err != io.EOF {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}
