package main

import (
	"debug/elf"
	"encoding/binary"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-zpkg/artifact"
)

// writeStub writes what artifact.StubBinsStaged writes, byte for byte in the
// parts the audit reads: the shebang, the LD_LIBRARY_PATH line and the exec.
func writeStub(t *testing.T, root, name, target string) {
	t.Helper()
	esc := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "`", "\\`").Replace(target)
	body := "#!/bin/sh\nexport LD_LIBRARY_PATH=\"/zpkg/x/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\"\nexec \"" + esc + "\" \"$@\"\n"
	if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr", "bin", name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// writeELFInterp crafts a minimal ELF64-LE with one PT_INTERP header naming
// interp (and nothing else), so a binary can be posed with a loader that is or
// is not in the tree.
func writeELFInterp(t *testing.T, path, interp string) {
	t.Helper()
	le := binary.LittleEndian
	const ehsize, phsize = 64, 56
	str := append([]byte(interp), 0)
	// Two program headers, a PT_NOTE first: a real binary has a dozen, and the
	// audit has to skip the ones that are not the loader's.
	const interpOff = ehsize + 2*phsize
	buf := make([]byte, interpOff+len(str))
	copy(buf, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	le.PutUint16(buf[16:], uint16(elf.ET_EXEC))
	le.PutUint16(buf[18:], uint16(elf.EM_X86_64))
	le.PutUint32(buf[20:], 1)
	le.PutUint64(buf[32:], ehsize) // phoff
	le.PutUint16(buf[52:], ehsize)
	le.PutUint16(buf[54:], phsize)
	le.PutUint16(buf[56:], 2) // phnum
	le.PutUint32(buf[ehsize:], uint32(elf.PT_NOTE))
	ph := buf[ehsize+phsize:]
	le.PutUint32(ph[0:], uint32(elf.PT_INTERP))
	le.PutUint32(ph[4:], uint32(elf.PF_R))
	le.PutUint64(ph[8:], interpOff)         // offset
	le.PutUint64(ph[32:], uint64(len(str))) // filesz
	le.PutUint64(ph[40:], uint64(len(str))) // memsz
	copy(buf[interpOff:], str)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := elf.Open(path)
	if err != nil {
		t.Fatalf("crafted ELF invalid: %v", err)
	}
	defer f.Close()
	if len(f.Progs) != 2 || f.Progs[1].Type != elf.PT_INTERP {
		t.Fatalf("fixture has no PT_INTERP: %v", f.Progs)
	}
}

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// Seed pass 1g, log line 20866: /usr/bin/gzip execs a file the rootfs does not
// hold. The audit names the stub, the target and the reason before any build
// runs it.
func TestAuditStubTargetsRefusesAnAbsentTarget(t *testing.T) {
	root := t.TempDir()
	writeStub(t, root, "gzip", "/zpkg/gnu.org/gzip/v1.14-haohs2oixbimuiszf/bin/gzip")
	report, bad := auditStubTargets(root)
	if bad != 1 {
		t.Fatalf("bad = %d, want 1\n%s", bad, report)
	}
	for _, want := range []string{"1 of 1 stub target(s)", "/usr/bin/gzip -> /zpkg/gnu.org/gzip/v1.14-haohs2oixbimuiszf/bin/gzip", "absent"} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}

// "required file not found" is also what a file that EXISTS prints when its
// loader does not: the target is there, PT_INTERP is not.
func TestAuditStubTargetsRefusesAnAbsentLoader(t *testing.T) {
	root := t.TempDir()
	writeELFInterp(t, filepath.Join(root, "zpkg/gnu.org/gzip/v1.14/bin/gzip"), "/zpkg/gnu.org/glibc/v2.43/lib/ld-linux-x86-64.so.2")
	writeStub(t, root, "gzip", "/zpkg/gnu.org/gzip/v1.14/bin/gzip")
	report, bad := auditStubTargets(root)
	if bad != 1 || !strings.Contains(report, "loader /zpkg/gnu.org/glibc/v2.43/lib/ld-linux-x86-64.so.2 is absent") {
		t.Fatalf("bad = %d\n%s", bad, report)
	}
}

// The loader is found the way the guest finds it: through the rootfs's own
// symlinks, an absolute link taken from the root and not from the host's /.
func TestAuditStubTargetsFollowsTheGuestsSymlinks(t *testing.T) {
	root := t.TempDir()
	touch(t, filepath.Join(root, "zpkg/gnu.org/glibc/v2.44-hx/lib/ld.so"))
	if err := os.MkdirAll(filepath.Join(root, "lib64"), 0o755); err != nil {
		t.Fatal(err)
	}
	// /lib64/ld-linux -> /zpkg/.../ld.so, and /zpkg/gnu.org/gzip/v1 -> v1.14 (relative).
	if err := os.Symlink("/zpkg/gnu.org/glibc/v2.44-hx/lib/ld.so", filepath.Join(root, "lib64/ld-linux")); err != nil {
		t.Fatal(err)
	}
	writeELFInterp(t, filepath.Join(root, "zpkg/gnu.org/gzip/v1.14/bin/gzip"), "/lib64/ld-linux")
	if err := os.Symlink("v1.14", filepath.Join(root, "zpkg/gnu.org/gzip/v1")); err != nil {
		t.Fatal(err)
	}
	writeStub(t, root, "gzip", "/zpkg/gnu.org/gzip/v1/bin/../bin/./gzip")
	report, bad := auditStubTargets(root)
	if bad != 0 || !strings.Contains(report, "all 1 stub target(s)") {
		t.Fatalf("bad = %d\n%s", bad, report)
	}
}

// A dangling link is an absent target (a loop is TestResolveInRootEndsALoop).
func TestAuditStubTargetsDanglingLink(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "zpkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nowhere", filepath.Join(root, "zpkg/dangling")); err != nil {
		t.Fatal(err)
	}
	writeStub(t, root, "a", "/zpkg/dangling")
	if _, bad := auditStubTargets(root); bad != 1 {
		t.Fatalf("bad = %d, want 1", bad)
	}
}

// The hop bound is what ends a loop: without it the walk never returns, so the
// walk runs under a deadline and the test fails instead of hanging.
func TestResolveInRootEndsALoop(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("loop", filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		_, ok := resolveInRoot(root, "/loop")
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a symlink loop resolved")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resolveInRoot did not end on a symlink loop")
	}
}

// What is not a stub is not judged: a script of someone else's, a directory, a
// stub-looking file with no exec, and an ELF whose loader is fine.
func TestAuditStubTargetsJudgesOnlyStubs(t *testing.T) {
	root := t.TempDir()
	touch(t, filepath.Join(root, "usr/bin/other"))
	if err := os.MkdirAll(filepath.Join(root, "usr/bin/dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/noexec"), []byte(stubScriptHead+"/x\"\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/unterminated"), []byte(stubScriptHead+"/x\"\nexec \"/zpkg/never\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(root, "zpkg/script")) // not an ELF: its interpreter is its own business
	writeStub(t, root, "script", "/zpkg/script")
	report, bad := auditStubTargets(root)
	if bad != 0 || !strings.Contains(report, "all 1 stub target(s)") {
		t.Fatalf("bad = %d\n%s", bad, report)
	}
}

// stubRefusals, like the audit, judges only stubs: a directory, a file of
// someone else's, a stub with no exec and a stub whose target is fine produce no
// refusal, and the one stub with an absent target produces exactly one.
func TestStubRefusalsJudgesOnlyStubs(t *testing.T) {
	root := t.TempDir()
	touch(t, filepath.Join(root, "usr/bin/other"))
	if err := os.MkdirAll(filepath.Join(root, "usr/bin/dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "usr/bin/noexec"), []byte(stubScriptHead+"/x\"\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(root, "zpkg/script"))
	writeStub(t, root, "fine", "/zpkg/script")
	writeStub(t, root, "broken", "/zpkg/absent")
	got := stubRefusals(root)
	if len(got) != 1 || got[0].Code != codeStubTargetAbsent || got[0].File != "/usr/bin/broken" {
		t.Fatalf("refusals = %+v, want one STAGE-STUB-TARGET-ABSENT for /usr/bin/broken", got)
	}
}

func TestAuditStubTargetsWithoutUsrBin(t *testing.T) {
	report, bad := auditStubTargets(t.TempDir())
	if bad != 0 || !strings.Contains(report, "no /usr/bin") {
		t.Fatalf("bad = %d\n%s", bad, report)
	}
}

func TestStubTargetOnAMissingFile(t *testing.T) {
	if _, ok := stubTarget(filepath.Join(t.TempDir(), "nope")); ok {
		t.Fatal("a missing file is not a stub")
	}
}

// The error says why: a missing file is ErrNotExist, not a read on a nil file.
func TestReadHeadReportsTheOpenError(t *testing.T) {
	_, err := readHead(filepath.Join(t.TempDir(), "nope"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want ErrNotExist", err)
	}
}

// A file with an exec line but without the stub's first line is not a stub,
// whatever it execs.
func TestStubTargetNeedsTheStubHead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notastub")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexec \"/zpkg/x\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := stubTarget(p); ok {
		t.Fatalf("a foreign script was read as a stub, target %q", got)
	}
}

// The escapes shDQ writes come back as they went in.
func TestStubTargetUndoesShDQ(t *testing.T) {
	root := t.TempDir()
	want := "/zpkg/a\"b$c`d\\e/bin/x"
	writeStub(t, root, "x", want)
	got, ok := stubTarget(filepath.Join(root, "usr/bin/x"))
	if !ok || got != want {
		t.Fatalf("got %q, %v; want %q", got, ok, want)
	}
}

// Both gates end to end in stageBuilder: a stub that cannot start refuses the
// staging, and the refusal says what to read.
func TestStageBuilderRefusesAStubWhoseTargetIsAbsent(t *testing.T) {
	fakeStage(t)
	stubBinsStaged = func(clo []artifact.Resolved, s artifact.Stage) (int, error) {
		writeStub(t, strings.TrimSuffix(s.Prefix, "/usr"), "gzip", "/zpkg/gnu.org/gzip/v1.14-hx/bin/gzip")
		return 1, nil
	}
	var logged []string
	o := stageOpts(t.TempDir())
	o.Log = func(s string) { logged = append(logged, s) }
	err := stageBuilder(o)
	if err == nil || !strings.Contains(err.Error(), "stub targets: 1 stub(s)") {
		t.Fatalf("an absent stub target was not refused: %v", err)
	}
	if got := strings.Join(logged, "\n"); !strings.Contains(got, "/usr/bin/gzip -> /zpkg/gnu.org/gzip/v1.14-hx/bin/gzip") {
		t.Errorf("the refusal does not name the stub:\n%s", got)
	}
}

// Pass 1 (seed-from) and pass 2 (pass1 ledger) are seed passes; a plain build
// is not. Seed pass 2z3 reported six unresolved sonames and went on.
func TestIsSeedPassCoversBothPasses(t *testing.T) {
	for _, c := range []struct {
		seedFrom, pass1 string
		want            bool
	}{{"", "", false}, {"oci://x/y", "", true}, {"", ledgerHex, true}} {
		if got := isSeedPass(c.seedFrom, c.pass1); got != c.want {
			t.Errorf("isSeedPass(%q, %q) = %v, want %v", c.seedFrom, c.pass1, got, c.want)
		}
	}
}

// A seed makes the census fatal; an explicit flag, either way, wins.
func TestRequireSonamesForASeed(t *testing.T) {
	cases := []struct {
		args   []string
		seeded bool
		want   bool
	}{
		{nil, false, false},
		{nil, true, true},
		{[]string{"--require-sonames"}, false, true},
		{[]string{"--require-sonames"}, true, true},
		{[]string{"--require-sonames=false"}, true, false},
		{[]string{"--require-sonames=false"}, false, false},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		given := fs.Bool("require-sonames", false, "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if got := requireSonamesFor(fs, c.seeded, *given); got != c.want {
			t.Errorf("args %v seeded %v: got %v, want %v", c.args, c.seeded, got, c.want)
		}
	}
}
