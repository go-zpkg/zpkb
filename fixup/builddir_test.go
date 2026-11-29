package fixup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, files map[string][]byte) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "gnu.org", "bison", "v3.8.2-h1")
	for name, b := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFixStagingDataRewritesTextUnderShareAndBinariesAtFixedWidth(t *testing.T) {
	root := filepath.Join(t.TempDir(), "p", "v1")
	bd := root + "+builddir"
	elf := []byte("\x7fELF\x00head\x00" + bd + "/share/bison\x00tail\x00")
	files := map[string][]byte{
		"share/autoconf/autom4te.cfg": []byte("dir = " + bd + "/share/autoconf\n"),
		"bin/bison":                   elf,
		"share/clean.txt":             []byte("nothing here\n"),
	}
	for name, b := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkNoBuilddir(root, bd, false); err == nil ||
		!strings.Contains(err.Error(), "bin/bison") || !strings.Contains(err.Error(), "share/autoconf/autom4te.cfg") ||
		strings.Contains(err.Error(), "clean.txt") {
		t.Fatalf("gate before the rewrite = %v, want the two offending files and not the clean one", err)
	}
	if err := fixStagingData(root, bd, false, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if err := checkNoBuilddir(root, bd, false); err != nil {
		t.Fatalf("gate after the rewrite: %v", err)
	}
	cfg, _ := os.ReadFile(filepath.Join(root, "share/autoconf/autom4te.cfg"))
	if want := "dir = " + root + "/share/autoconf\n"; string(cfg) != want {
		t.Errorf("text = %q, want %q", cfg, want)
	}
	got, _ := os.ReadFile(filepath.Join(root, "bin/bison"))
	if len(got) != len(elf) {
		t.Fatalf("binary length %d -> %d: offsets moved", len(elf), len(got))
	}
	if !bytes.Contains(got, []byte("\x00"+root+"/share/bison\x00")) || !bytes.HasSuffix(got, []byte("tail\x00")) {
		t.Errorf("binary = %q", got)
	}
}

func TestEachFileNamingSkipsNonRegularFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "p", "v1")
	bd := root + "+builddir"
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "bin", "real")
	if err := os.WriteFile(real, []byte(bd), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "bin", "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var seen []string
	err := eachFileNaming(root, bd, func(p string, _ []byte) error {
		seen = append(seen, filepath.Base(p))
		return nil
	})
	if err != nil || len(seen) != 1 || seen[0] != "real" {
		t.Fatalf("seen = %v, err = %v; want only the regular file", seen, err)
	}
}

func TestFixStagingDataLeavesMachOToItsOwnPass(t *testing.T) {
	root := filepath.Join(t.TempDir(), "p", "v1")
	bd := root + "+builddir"
	p := filepath.Join(root, "bin", "x")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(buildMachO(t, machoCmd{lcIDDylib, bd + "/lib/x.dylib"}))
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fixStagingData(root, bd, true, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, b) {
		t.Errorf("a Mach-O was rewritten by the data pass")
	}
	if err := checkNoBuilddir(root, bd, true); err != nil {
		t.Errorf("a Mach-O is judged by macho.go, not by this gate: %v", err)
	}
	if err := checkNoBuilddir(root, bd, false); err == nil {
		t.Errorf("off darwin the gate must report it")
	}
}

func TestPadRewriteHandlesTwoOccurrencesAndAnUnterminatedTail(t *testing.T) {
	in := []byte("x/v1+builddir/a\x00y/v1+builddir/b\x00z/v1+builddir/c")
	out := padRewrite(in, "/v1+builddir", "/v1")
	want := "x/v1/a\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00y/v1/b\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00z/v1/c\x00\x00\x00\x00\x00\x00\x00\x00\x00"
	if string(out) != want || len(out) != len(in) {
		t.Errorf("out = %q (len %d), want %q (len %d)", out, len(out), want, len(in))
	}
}

func TestFixStagingDataAndItsGateReportEveryFailingSeam(t *testing.T) {
	boom := errors.New("boom")
	build := func() (string, string) {
		root := filepath.Join(t.TempDir(), "p", "v1")
		bd := root + "+builddir"
		p := filepath.Join(root, "bin", "x")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("\x00"+bd+"\x00"), 0o755); err != nil {
			t.Fatal(err)
		}
		return root, bd
	}
	nop := func(string, ...any) {}
	cases := map[string]struct {
		set func() func()
		run func(root, bd string) error
	}{
		"readdir/fix": {func() func() {
			old := osReadDir
			osReadDir = func(string) ([]os.DirEntry, error) { return nil, boom }
			return func() { osReadDir = old }
		}, func(r, b string) error { return fixStagingData(r, b, false, nop) }},
		"readdir/gate": {func() func() {
			old := osReadDir
			osReadDir = func(string) ([]os.DirEntry, error) { return nil, boom }
			return func() { osReadDir = old }
		}, func(r, b string) error { return checkNoBuilddir(r, b, false) }},
		"readfile/fix": {func() func() {
			old := osReadFile
			osReadFile = func(string) ([]byte, error) { return nil, boom }
			return func() { osReadFile = old }
		}, func(r, b string) error { return fixStagingData(r, b, false, nop) }},
		"readfile/gate": {func() func() {
			old := osReadFile
			osReadFile = func(string) ([]byte, error) { return nil, boom }
			return func() { osReadFile = old }
		}, func(r, b string) error { return checkNoBuilddir(r, b, false) }},
		"stat": {func() func() {
			old := osStat
			osStat = func(string) (os.FileInfo, error) { return nil, boom }
			return func() { osStat = old }
		}, func(r, b string) error { return fixStagingData(r, b, false, nop) }},
		"write": {func() func() {
			old := osWriteFile
			osWriteFile = func(string, []byte, os.FileMode) error { return boom }
			return func() { osWriteFile = old }
		}, func(r, b string) error { return fixStagingData(r, b, false, nop) }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root, bd := build()
			defer c.set()()
			if err := c.run(root, bd); !errors.Is(err, boom) {
				t.Errorf("err = %v, want boom", err)
			}
		})
	}
}

func TestFixUpRefusesATreeStillNamingTheStagingPathUnlessKeepBuilddir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "p", "v1")
	bd := root + "+builddir"
	p := filepath.Join(root, "share", "data")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("\x00"+bd+"\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	// fix-patchelf stands for "the recipe opted out of the binary rewrite": the
	// data pass and the gate are both skipped, so the file is left as it was.
	for _, skip := range []string{"keep-builddir", "fix-patchelf"} {
		if err := FixUp(Options{Prefix: root, BuildInstall: bd, Platform: "linux", Skips: []string{skip}, Log: func(string) {}}); err != nil {
			t.Fatalf("skip %s: %v", skip, err)
		}
		if got, _ := os.ReadFile(p); !bytes.Contains(got, []byte(bd)) {
			t.Fatalf("skip %s: the file was rewritten", skip)
		}
	}
	fix := func() error {
		return FixUp(Options{Prefix: root, BuildInstall: bd, Platform: "linux", Log: func(string) {}})
	}
	old := osWriteFile
	defer func() { osWriteFile = old }()
	osWriteFile = func(string, []byte, os.FileMode) error { return errors.New("boom") }
	if err := fix(); err == nil || err.Error() != "boom" {
		t.Errorf("a failing rewrite = %v, want boom", err)
	}
	// A rewrite that wrote nothing leaves the name in place: the gate refuses,
	// naming the file.
	osWriteFile = func(string, []byte, os.FileMode) error { return nil }
	if err := fix(); err == nil || !strings.Contains(err.Error(), "share/data") {
		t.Errorf("the gate = %v, want it to name share/data", err)
	}
	osWriteFile = old
	// Without a skip the data pass rewrites it, so the gate has nothing to refuse.
	if err := FixUp(Options{Prefix: root, BuildInstall: bd, Platform: "linux", Log: func(string) {}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); bytes.Contains(got, []byte("+builddir")) {
		t.Errorf("not rewritten: %q", got)
	}
}

func TestCheckNoBuilddirIsSilentWhenThereIsNoStagingPrefix(t *testing.T) {
	root := writeTree(t, map[string][]byte{"a": []byte("x+builddir")})
	if err := checkNoBuilddir(root, "", false); err != nil {
		t.Errorf("empty staging prefix: %v", err)
	}
	if err := checkNoBuilddir(root, root, false); err != nil {
		t.Errorf("staging == prefix: %v", err)
	}
	if err := fixStagingData(root, "", false, func(string, ...any) {}); err != nil {
		t.Errorf("fix with empty staging prefix: %v", err)
	}
}
