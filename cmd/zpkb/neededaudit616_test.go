package main

import (
	"debug/elf"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/moustache"
)

// writeELFProgNeeded writes an ELF64-LE shared object that has NO section
// headers: only a PT_LOAD over the whole file and a PT_DYNAMIC, the shape the
// loader reads (sstrip'ed or hand-linked objects).
func writeELFProgNeeded(t testing.TB, path string, needed ...string) {
	t.Helper()
	le := binary.LittleEndian
	dynstr := []byte{0}
	var offs []uint64
	for _, n := range needed {
		offs = append(offs, uint64(len(dynstr)))
		dynstr = append(dynstr, n...)
		dynstr = append(dynstr, 0)
	}
	const ehsize, phsize = 64, 56
	strOff := uint64(ehsize + 2*phsize)
	dynOff := (strOff + uint64(len(dynstr)) + 7) &^ 7
	ndyn := len(needed) + 3 // DT_NEEDED..., DT_STRTAB, DT_STRSZ, DT_NULL
	total := dynOff + uint64(ndyn)*16
	buf := make([]byte, total)
	copy(buf, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	le.PutUint16(buf[16:], 3) // ET_DYN
	le.PutUint16(buf[18:], 62)
	le.PutUint32(buf[20:], 1)
	le.PutUint64(buf[32:], ehsize) // e_phoff
	le.PutUint16(buf[52:], ehsize)
	le.PutUint16(buf[54:], phsize)
	le.PutUint16(buf[56:], 2)
	ph := func(i int, typ uint32, off, size uint64) {
		b := buf[ehsize+i*phsize:]
		le.PutUint32(b[0:], typ)
		le.PutUint32(b[4:], 4)
		le.PutUint64(b[8:], off)
		le.PutUint64(b[16:], off+0x1000) // vaddr differs from the offset on purpose
		le.PutUint64(b[24:], off+0x1000)
		le.PutUint64(b[32:], size)
		le.PutUint64(b[40:], size)
		le.PutUint64(b[48:], 8)
	}
	ph(0, 1, 0, total) // PT_LOAD
	ph(1, 2, dynOff, uint64(ndyn)*16)
	copy(buf[strOff:], dynstr)
	i := 0
	ent := func(tag, val uint64) {
		le.PutUint64(buf[dynOff+uint64(i)*16:], tag)
		le.PutUint64(buf[dynOff+uint64(i)*16+8:], val)
		i++
	}
	for _, o := range offs {
		ent(1, o) // DT_NEEDED
	}
	ent(5, strOff+0x1000) // DT_STRTAB (a vaddr)
	ent(10, uint64(len(dynstr)))
	ent(0, 0)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o755); err != nil {
		t.Fatal(err)
	}
}

func hasCode(got []string, code string) bool {
	for _, l := range got {
		if strings.Contains(l, code) {
			return true
		}
	}
	return false
}

// A dangling symlink named like the soname provides nothing.
func TestAuditNeededDanglingSelfSymlinkProvidesNothing(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libfoo.so.1")
	if err := os.MkdirAll(filepath.Join(install, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/foo.example/lib/libfoo.so.1", filepath.Join(install, "lib", "libfoo.so.1")); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a dangling symlink must not provide the soname: %q", got)
	}
}

// A symlink that resolves OUTSIDE the artifact is not the artifact's own file.
func TestAuditNeededSymlinkOutOfTheArtifactProvidesNothing(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	other := filepath.Join(store, "foo.example", "v1-bb")
	writeELFNeeded(t, filepath.Join(other, "lib", "libfoo.so.1"))
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libfoo.so.1")
	if err := os.MkdirAll(filepath.Join(install, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "lib", "libfoo.so.1"), filepath.Join(install, "lib", "libfoo.so.1")); err != nil {
		t.Fatal(err)
	}
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a symlink out of the artifact must not provide the soname: %q", got)
	}
}

// The artifact's own versioned symlink to its own library still counts.
func TestAuditNeededOwnSymlinkProvides(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "lib", "libself.so.1.2.3"))
	if err := os.Symlink("libself.so.1.2.3", filepath.Join(install, "lib", "libself.so.1")); err != nil {
		t.Fatal(err)
	}
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libself.so.1")
	if got := auditNeeded(install, store, nil, nil, nil); len(got) != 0 {
		t.Errorf("an own library through an own symlink is provided: %q", got)
	}
}

// A file named like the soname outside a library directory is not a library.
func TestAuditNeededFileNamedLikeSonameOutsideLibDirProvidesNothing(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libfoo.so.1")
	putFile(t, filepath.Join(install, "share", "doc", "libfoo.so.1"), "not a library")
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a doc file must not provide the soname: %q", got)
	}
	// Even an ELF shared object, outside a library directory, is not found by a loader.
	writeELFNeeded(t, filepath.Join(install, "share", "doc", "libfoo.so.1"))
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a library outside a library directory must not provide the soname: %q", got)
	}
	// A text file in lib/ is not a shared object either.
	putFile(t, filepath.Join(install, "lib", "libfoo.so.1"), "not an ELF")
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("a non-ELF in lib/ must not provide the soname: %q", got)
	}
}

// Implicit roots are the loader's and the consumer's, exactly as the artifact
// module counts them; the C-library look-alikes of other projects are not.
func TestImplicitSonamesFollowTheArtifactModule(t *testing.T) {
	for _, s := range []string{"libc.so.6", "libm.so.6", "ld-linux-x86-64.so.2", "linux-vdso.so.1", "libpthread.so.0",
		"libc.musl-x86_64.so.1", "ld-musl-x86_64.so.1", "libc++.so.1", "libc++abi.so.1"} {
		if !isImplicitSoname(s) {
			t.Errorf("%s is implicit", s)
		}
	}
	for _, s := range []string{"libcrypt.so.2", "libnsl.so.2", "libnss_systemd.so.2", "libnss_sss.so.2", "libz.so.1", "libcrypto.so.3"} {
		if isImplicitSoname(s) {
			t.Errorf("%s is not implicit", s)
		}
	}
}

// A toolchain-runtime soname (libcxx) is covered ONLY by an announcement (its
// project was in the build's toolchain environment) or a declaration: with
// neither, the audit answers BUILD-NEEDED-UNDECLARED (go-zpkg/zpkb#619; it used
// to pass on the strength of the consumer's guess).
func TestAuditNeededUnannouncedImplicitRootIsUndeclared(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libc++.so.1", "libcrypt.so.2")
	got := auditNeeded(install, store, nil, nil, nil)
	if len(got) != 2 || !hasCode(got, codeNeededUndeclared) || !strings.Contains(strings.Join(got, "\n"), "libc++.so.1") {
		t.Errorf("an unannounced libc++ and libcrypt are both undeclared: %q", got)
	}
}

// The annotation, or a recipe declaration, covers it; the kernel's pseudo names
// need neither.
func TestAuditNeededAnnouncedOrDeclaredImplicitRootIsCovered(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libc++.so.1", "libcrypt.so.2", "linux-vdso.so.1")
	for name, c := range map[string]struct {
		declared map[string]bool
		env      []moustache.Dep
	}{
		"announced": {nil, []moustache.Dep{{Project: "libcxx.llvm.org"}}},
		"declared":  {map[string]bool{"libcxx.llvm.org": true}, nil},
	} {
		got := auditNeededFor(install, store, "app.example", c.env, c.declared, nil)
		if len(got) != 1 || !strings.Contains(got[0], "libcrypt.so.2") {
			t.Errorf("%s: only libcrypt is undeclared: %q", name, got)
		}
	}
}

// An ELF with no section headers is read through PT_DYNAMIC, as the loader does.
func TestElfNeededWithoutSectionHeadersReadsProgramHeaders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tool")
	writeELFProgNeeded(t, p, "libfoo.so.1", "libbar.so.2")
	n, isELF, err := elfNeeded(p)
	if err != nil || !isELF || len(n) != 2 || n[0] != "libfoo.so.1" || n[1] != "libbar.so.2" {
		t.Errorf("PT_DYNAMIC path: %v %v %v", n, isELF, err)
	}
}

// An ELF whose dynamic information cannot be found is UNREADABLE, never "no NEEDED".
func TestAuditNeededELFWithoutSectionHeadersIsNeverSilent(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	p := filepath.Join(install, "bin", "tool")
	writeELFNeeded(t, p, "libfoo.so.1")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0x28; i < 0x30; i++ {
		b[i] = 0 // e_shoff
	}
	b[0x3c], b[0x3d], b[0x3e], b[0x3f] = 0, 0, 0, 0 // e_shnum, e_shstrndx
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	got := auditNeeded(install, store, nil, nil, nil)
	if !hasCode(got, codeNeededUnreadable) {
		t.Errorf("a shared object with no dynamic information must be unreadable: %q", got)
	}
	// With its program headers the same NEEDED is found and judged.
	writeELFProgNeeded(t, p, "libgone.so.9")
	if got := auditNeeded(install, store, nil, nil, nil); !hasCode(got, codeNeededUndeclared) || !strings.Contains(strings.Join(got, "\n"), "libgone.so.9") {
		t.Errorf("a headerless ELF's NEEDED must be judged: %q", got)
	}
}

// A hostile dynamic segment is an error, never a panic or a silent pass.
func TestElfNeededHostileDynamicSegment(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tool")
	writeELFProgNeeded(t, p, "libfoo.so.1")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// DT_STRTAB's value points outside every PT_LOAD.
	dynOff := len(b) - 4*16
	binary.LittleEndian.PutUint64(b[dynOff+16+8:], 0xdead0000)
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if n, isELF, err := elfNeeded(p); err == nil || !isELF {
		t.Errorf("a string table outside the image is unreadable: %v %v %v", n, isELF, err)
	}
}

// Transitive: a declared dependency's own runtime dependency provides too.
func TestAuditNeededTransitiveProviderIsDeclared(t *testing.T) {
	store := t.TempDir()
	install := filepath.Join(store, "app.example", "v1-aa")
	a := filepath.Join(store, "a.example", "v1-bb")
	b := filepath.Join(store, "b.example", "v1-cc")
	writeELFNeeded(t, filepath.Join(a, "lib", "libA.so.1"), "libB.so.1")
	writeELFNeeded(t, filepath.Join(b, "lib", "libB.so.1"))
	writeELFNeeded(t, filepath.Join(install, "bin", "tool"), "libA.so.1", "libB.so.1")
	env := []moustache.Dep{{Project: "a.example", Path: a}, {Project: "b.example", Path: b}}
	declared := map[string]bool{"a.example": true}
	runtimeOf := func(p string) []string {
		if p == "a.example" {
			return []string{"b.example"}
		}
		return nil
	}
	if got := auditNeeded(install, store, env, declared, runtimeOf); len(got) != 0 {
		t.Errorf("b is a's runtime dependency, so it is brought with it: %q", got)
	}
	// Without the edge b is not reachable: the finding stays.
	if got := auditNeeded(install, store, env, declared, func(string) []string { return nil }); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("an unreachable provider is still undeclared: %q", got)
	}
	if got := auditNeeded(install, store, env, declared, nil); !hasCode(got, codeNeededUndeclared) {
		t.Errorf("no graph: direct declarations only: %q", got)
	}
	// A cycle terminates.
	cyc := func(p string) []string { return []string{"a.example", "b.example"} }
	if got := auditNeeded(install, store, env, declared, cyc); len(got) != 0 {
		t.Errorf("cycle: %q", got)
	}
}

func FuzzElfNeeded(f *testing.F) {
	dir := f.TempDir()
	good := filepath.Join(dir, "good")
	headerless := filepath.Join(dir, "headerless")
	writeELFNeeded(f, good, "libc++.so.1")
	writeELFProgNeeded(f, headerless, "libfoo.so.1")
	for _, p := range []string{good, headerless} {
		b, err := os.ReadFile(p)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte("\x7fELF"))
	f.Add([]byte("\x7fELF\x02\x01\x01"))
	f.Fuzz(func(t *testing.T, b []byte) {
		p := filepath.Join(t.TempDir(), "x")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		// Whatever the bytes, the answer is a value or an error: no panic, no hang.
		_, _, _ = elfNeeded(p)
	})
}

func TestElfNeededRecoversFromAParserPanic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bin", "tool")
	writeELFNeeded(t, p, "libfoo.so.1")
	defer func(old func(*elf.File, io.ReaderAt, int64) ([]string, error)) { readDynNeeded = old }(readDynNeeded)
	readDynNeeded = func(*elf.File, io.ReaderAt, int64) ([]string, error) { panic("boom") }
	needed, isELF, err := elfNeeded(p)
	if err == nil || !isELF || len(needed) != 0 {
		t.Fatalf("a panicking parse must be an unreadable ELF: %v %v %v", needed, isELF, err)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the panic is named: %v", err)
	}
}
