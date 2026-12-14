package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
