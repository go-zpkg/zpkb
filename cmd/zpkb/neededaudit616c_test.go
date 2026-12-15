package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// panicIsFailure turns a panic of the code under test into an assertion
// failure, so that a removed guard is caught by a test that says what the
// guard was for and not by the luck of a crash (`defer panicIsFailure(t)`).
func panicIsFailure(t *testing.T) {
	t.Helper()
	if r := recover(); r != nil {
		t.Errorf("panic where a refusal or an empty answer was expected: %v", r)
	}
}

// setPhdr64 writes a 64-bit field of the second program header (PT_DYNAMIC) of
// a writeELFProgNeeded file: its p_offset is at +8, its p_filesz at +32.
func setPhdr64(t *testing.T, path string, field int, val uint64) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint64(b[64+56+field:], val)
	if err := os.WriteFile(path, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestElfNeededDynamicSegmentPastTheCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "libcap.so.1")
	writeELFProgNeeded(t, p, "libfoo.so.1")
	setPhdr64(t, p, 32, maxDynBytes+1)
	if err := os.Truncate(p, 2*maxDynBytes); err != nil { // sparse: the file is larger than the segment
		t.Fatal(err)
	}
	if _, _, err := elfNeeded(p); err == nil || !strings.Contains(err.Error(), "PT_DYNAMIC of") {
		t.Errorf("a PT_DYNAMIC past the cap must be refused by size: %v", err)
	}
}

func TestElfNeededDynamicSegmentLargerThanTheFileSaysSo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "libbig.so.1")
	writeELFProgNeeded(t, p, "libfoo.so.1")
	setPhdr64(t, p, 32, 1<<20)
	if _, _, err := elfNeeded(p); err == nil || !strings.Contains(err.Error(), "PT_DYNAMIC of") {
		t.Errorf("a PT_DYNAMIC larger than the file must be refused by size: %v", err)
	}
}

func TestElfNeededDynamicSegmentOffsetPastTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "liboff.so.1")
	writeELFProgNeeded(t, p, "libfoo.so.1")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	setPhdr64(t, p, 8, uint64(fi.Size())) // starts at the end: nothing to read
	if _, _, err := elfNeeded(p); err == nil || !strings.Contains(err.Error(), "PT_DYNAMIC:") {
		t.Errorf("a PT_DYNAMIC that cannot be read must be an error: %v", err)
	}
}

func TestElfNeededTruncatedELFIsAnErrorNotAParserPanic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "libjunk.so.1")
	if err := os.WriteFile(p, append([]byte("\x7fELF"), make([]byte, 20)...), 0o755); err != nil {
		t.Fatal(err)
	}
	_, isELF, err := elfNeeded(p)
	if err == nil || !isELF || strings.Contains(err.Error(), "parser panic") {
		t.Errorf("a bad ELF header is a parse error, got isELF=%v err=%v", isELF, err)
	}
}

func TestIsSharedObjectShortAndForeignFiles(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "short.so")
	if err := os.WriteFile(short, []byte("\x7fELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isSharedObject(short) {
		t.Error("an ELF magic with no header is not a shared object")
	}
	text := filepath.Join(dir, "text.so")
	if err := os.WriteFile(text, []byte("not an elf file at all, but long enough"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isSharedObject(text) {
		t.Error("a text file is not a shared object")
	}
}

// The class and type bytes of a shared object, with no ELF magic: refused.
func TestIsSharedObjectWithoutMagicIsRefused(t *testing.T) {
	h := make([]byte, 18)
	h[5], h[16] = 1, 3 // would be ET_DYN of a little-endian ELF32
	p := filepath.Join(t.TempDir(), "libfake.so.1")
	if err := os.WriteFile(p, h, 0o755); err != nil {
		t.Fatal(err)
	}
	if isSharedObject(p) {
		t.Error("without the ELF magic nothing is a shared object")
	}
}

// Only files named like a shared object provide a soname.
func TestProvidedSonamesIgnoresFilesNotNamedLikeSharedObjects(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	writeELFProgNeeded(t, filepath.Join(lib, "libreal.so.1"))
	writeELFProgNeeded(t, filepath.Join(lib, "helper.bin")) // an ET_DYN too, but not a library name
	set, err := providedSonames(root)
	if err != nil {
		t.Fatal(err)
	}
	if !set["libreal.so.1"] || set["helper.bin"] {
		t.Errorf("provided = %v", set)
	}
}

func TestIsSharedObjectUnreadableFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	p := filepath.Join(t.TempDir(), "libsecret.so.1")
	writeELFProgNeeded(t, p)
	if !isSharedObject(p) {
		t.Fatal("baseline: a readable ELF shared object")
	}
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if isSharedObject(p) {
		t.Error("an unreadable file provides nothing")
	}
}

func TestProvidedSonamesRefusals(t *testing.T) {
	if set, err := providedSonames(filepath.Join(t.TempDir(), "absent")); err == nil || set != nil {
		t.Errorf("a missing root must be an error with no set: %v %v", set, err)
	}
	if os.Getuid() == 0 {
		return
	}
	root := t.TempDir()
	sub := filepath.Join(root, "lib", "hidden")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(sub, 0o755)
	if _, err := providedSonames(root); err == nil {
		t.Error("an unreadable directory must be an error, never a smaller set")
	}
}

// With an overlay the recipe is the merged one: a project that only the overlay
// carries is found; without one it is not.
func TestProjectEnvRecipeOfReadsTheOverlay(t *testing.T) {
	pantryDir, overlay := t.TempDir(), t.TempDir()
	dir := filepath.Join(overlay, "projects", "ours.example")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hcl := "distributable { url = \"https://ours.example/x.tar.gz\" }\nbuild { script = \"make\" }\nprovides = [\"bin/ours\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "package.hcl"), []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := (projectEnv{overlayDir: overlay, pantryDir: pantryDir}).recipeOf("ours.example"); r == nil {
		t.Error("an overlay-only recipe must load through the overlay")
	}
	if r := (projectEnv{pantryDir: pantryDir}).recipeOf("ours.example"); r != nil {
		t.Errorf("without an overlay the pantry is the only source: %v", r)
	}
}

func TestProjectEnvRecipeOfUnloadableIsNil(t *testing.T) {
	env := projectEnv{pantryDir: filepath.Join(t.TempDir(), "absent")}
	if r := env.recipeOf("nosuch.example"); r != nil {
		t.Errorf("an unloadable recipe is nil, got %v", r)
	}
	env.overlayDir = filepath.Join(t.TempDir(), "absent")
	if r := env.recipeOf("nosuch.example"); r != nil {
		t.Errorf("an unloadable merged recipe is nil, got %v", r)
	}
}

// A big-endian ELF64 header whose type is ET_DYN is a shared object too (the
// type is the second byte of the two, not the first).
func TestIsSharedObjectBigEndian(t *testing.T) {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[4], h[5] = 2, 2 // ELFCLASS64, ELFDATA2MSB
	h[17] = 3         // ET_DYN, big endian
	p := filepath.Join(t.TempDir(), "libbe.so.1")
	if err := os.WriteFile(p, h, 0o755); err != nil {
		t.Fatal(err)
	}
	if !isSharedObject(p) {
		t.Error("a big-endian ET_DYN is a shared object")
	}
	h[17], h[16] = 2, 3 // ET_EXEC in the low byte, 3 in the wrong one
	if err := os.WriteFile(p, h, 0o755); err != nil {
		t.Fatal(err)
	}
	if isSharedObject(p) {
		t.Error("a big-endian ET_EXEC is not a shared object")
	}
}

// A static executable (no PT_DYNAMIC, no sections) needs nothing, and says so
// without an error.
func TestElfNeededStaticExecutableNeedsNothing(t *testing.T) {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[4], h[5], h[6] = 2, 1, 1               // ELFCLASS64, little endian, EV_CURRENT
	binary.LittleEndian.PutUint16(h[16:], 2) // ET_EXEC
	binary.LittleEndian.PutUint16(h[18:], 62)
	binary.LittleEndian.PutUint32(h[20:], 1)
	binary.LittleEndian.PutUint16(h[52:], 64)
	p := filepath.Join(t.TempDir(), "static")
	if err := os.WriteFile(p, h, 0o755); err != nil {
		t.Fatal(err)
	}
	got, isELF, err := elfNeeded(p)
	if err != nil || !isELF || len(got) != 0 {
		t.Errorf("a static executable needs nothing: %v isELF=%v err=%v", got, isELF, err)
	}
}

// A 32-bit dynamic segment has 8-byte entries; one DT_NULL ends it.
func TestElfNeededELF32EmptyDynamicSegment(t *testing.T) {
	b := make([]byte, 52+32+8)
	copy(b, "\x7fELF")
	b[4], b[5], b[6] = 1, 1, 1 // ELFCLASS32, little endian, EV_CURRENT
	le := binary.LittleEndian
	le.PutUint16(b[16:], 3) // ET_DYN
	le.PutUint16(b[18:], 3)
	le.PutUint32(b[20:], 1)
	le.PutUint32(b[28:], 52) // e_phoff
	le.PutUint16(b[40:], 52) // e_ehsize
	le.PutUint16(b[42:], 32) // e_phentsize
	le.PutUint16(b[44:], 1)  // e_phnum
	ph := b[52:]
	le.PutUint32(ph[0:], 2)  // PT_DYNAMIC
	le.PutUint32(ph[4:], 84) // p_offset
	le.PutUint32(ph[16:], 8) // p_filesz
	le.PutUint32(ph[20:], 8) // p_memsz
	p := filepath.Join(t.TempDir(), "lib32.so.1")
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	got, isELF, err := elfNeeded(p)
	if err != nil || !isELF || len(got) != 0 {
		t.Errorf("an empty 32-bit dynamic table needs nothing: %v isELF=%v err=%v", got, isELF, err)
	}
}
