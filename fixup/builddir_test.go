package fixup

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var nopLog = func(string, ...any) {}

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

func stagingRoot(t *testing.T) (root, bd string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "p", "v1")
	return root, root + "+builddir"
}

func TestFixStagingDataRewritesTextAndNeverBinaries(t *testing.T) {
	root, bd := stagingRoot(t)
	elf := []byte("\x7fELF\x00head\x00" + bd + "/share/bison\x00tail\x00")
	for name, b := range map[string][]byte{
		"share/autoconf/autom4te.cfg": []byte("dir = " + bd + "/share/autoconf\n"),
		"bin/bison":                   elf,
		"share/clean.txt":             []byte("nothing here\n"),
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixStagingData(root, bd, nopLog); err != nil {
		t.Fatal(err)
	}
	cfg, _ := os.ReadFile(filepath.Join(root, "share/autoconf/autom4te.cfg"))
	if want := "dir = " + root + "/share/autoconf\n"; string(cfg) != want {
		t.Errorf("text = %q, want %q", cfg, want)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "bin/bison")); !bytes.Equal(got, elf) {
		t.Errorf("a binary was rewritten: %q", got)
	}
	err := checkNoBuilddir(root, bd, false)
	if err == nil || !strings.Contains(err.Error(), "bin/bison") ||
		strings.Contains(err.Error(), "autom4te.cfg") || strings.Contains(err.Error(), "clean.txt") ||
		!strings.Contains(err.Error(), "keep-builddir") {
		t.Fatalf("gate = %v, want it to refuse bin/bison alone and name the escape", err)
	}
}

func TestIsPlainText(t *testing.T) {
	cases := map[string]struct {
		in   string
		want bool
	}{
		"text":          {"prefix=/a/b\n", true},
		"utf8":          {"héllo\n", true},
		"nul":           {"a\x00b", false},
		"invalid utf8":  {"a\xffb", false},
		"php serialize": {`a:1:{s:7:"php_dir";s:5:"/a/bc";}`, false},
		"s: without n":  {`key s:x:"y"`, true},
	}
	for name, c := range cases {
		if got := isPlainText([]byte(c.in)); got != c.want {
			t.Errorf("%s: isPlainText = %v, want %v", name, got, c.want)
		}
	}
}

type pipeEntry struct{ fs.DirEntry }

func (pipeEntry) Name() string      { return "fifo" }
func (pipeEntry) IsDir() bool       { return false }
func (pipeEntry) Type() fs.FileMode { return fs.ModeNamedPipe }

func TestEachFileNamingSkipsDevicesAndPipes(t *testing.T) {
	root, bd := stagingRoot(t)
	old := osReadDir
	defer func() { osReadDir = old }()
	osReadDir = func(string) ([]os.DirEntry, error) { return []os.DirEntry{pipeEntry{}}, nil }
	err := eachFileNaming(root, bd, func(string, []byte, bool) error {
		t.Error("fn called for a named pipe")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEachFileNamingReportsRegularFilesAndLinkTargets(t *testing.T) {
	root, bd := stagingRoot(t)
	real := filepath.Join(root, "bin", "real")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte(bd), 0o644); err != nil {
		t.Fatal(err)
	}
	// The link's target names the staging path; the file it points at is
	// the regular file above, which must be read once, as itself.
	if err := os.Symlink(bd+"/bin/real", filepath.Join(root, "bin", "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink("real", filepath.Join(root, "bin", "rel")); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	err := eachFileNaming(root, bd, func(p string, _ []byte, link bool) error {
		seen[filepath.Base(p)] = link
		return nil
	})
	if err != nil || len(seen) != 2 || seen["real"] || !seen["link"] {
		t.Fatalf("seen = %v, err = %v; want the regular file (link false) and the staging link (link true), not the relative link", seen, err)
	}
}

func TestFixStagingDataLeavesMachOToItsOwnPass(t *testing.T) {
	root, bd := stagingRoot(t)
	p := filepath.Join(root, "bin", "x")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(buildMachO(t, machoCmd{lcIDDylib, bd + "/lib/x.dylib"}))
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fixStagingData(root, bd, nopLog); err != nil {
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

func TestFixStagingDataAndItsGateReportEveryFailingSeam(t *testing.T) {
	boom := errors.New("boom")
	build := func() (string, string) {
		root, bd := stagingRoot(t)
		for name, b := range map[string]string{"share/t": "x=" + bd + "\n", "bin/x": "\x00" + bd + "\x00"} {
			p := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(b), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(bd+"/bin/x", filepath.Join(root, "bin", "l")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		return root, bd
	}
	fix := func(r, b string) error { return fixStagingData(r, b, nopLog) }
	gate := func(r, b string) error { return checkNoBuilddir(r, b, false) }
	cases := map[string]struct {
		set func() func()
		run func(root, bd string) error
	}{
		"readdir/fix": {func() func() {
			old := osReadDir
			osReadDir = func(string) ([]os.DirEntry, error) { return nil, boom }
			return func() { osReadDir = old }
		}, fix},
		"readdir/gate": {func() func() {
			old := osReadDir
			osReadDir = func(string) ([]os.DirEntry, error) { return nil, boom }
			return func() { osReadDir = old }
		}, gate},
		"readfile/fix": {func() func() {
			old := osReadFile
			osReadFile = func(string) ([]byte, error) { return nil, boom }
			return func() { osReadFile = old }
		}, fix},
		"readfile/gate": {func() func() {
			old := osReadFile
			osReadFile = func(string) ([]byte, error) { return nil, boom }
			return func() { osReadFile = old }
		}, gate},
		"readlink/fix": {func() func() {
			old := osReadlink
			osReadlink = func(string) (string, error) { return "", boom }
			return func() { osReadlink = old }
		}, fix},
		"readlink/gate": {func() func() {
			old := osReadlink
			osReadlink = func(string) (string, error) { return "", boom }
			return func() { osReadlink = old }
		}, gate},
		"stat": {func() func() {
			old := osStat
			osStat = func(string) (os.FileInfo, error) { return nil, boom }
			return func() { osStat = old }
		}, fix},
		"write": {func() func() {
			old := osWriteFile
			osWriteFile = func(string, []byte, os.FileMode) error { return boom }
			return func() { osWriteFile = old }
		}, fix},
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

func TestFixUpRewritesTextAndRefusesTheRestUnlessKeepBuilddir(t *testing.T) {
	root, bd := stagingRoot(t)
	txt := filepath.Join(root, "share", "conf")
	bin := filepath.Join(root, "share", "data")
	for p, b := range map[string]string{txt: "x=" + bd + "/y\n", bin: "\x00" + bd + "\x00"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts := func(skips ...string) Options {
		return Options{Prefix: root, BuildInstall: bd, Platform: "linux", Skips: skips, Log: func(string) {}}
	}
	// The recipe opted out of the pass (keep-builddir) or of the binary
	// rewrite (fix-patchelf): neither the pass nor the gate runs.
	for _, skip := range []string{"keep-builddir", "fix-patchelf"} {
		if err := FixUp(opts(skip)); err != nil {
			t.Fatalf("skip %s: %v", skip, err)
		}
		if got, _ := os.ReadFile(txt); !bytes.Contains(got, []byte(bd)) {
			t.Fatalf("skip %s: the text was rewritten", skip)
		}
	}
	// Otherwise the text is rewritten and the binary is refused, by name.
	err := FixUp(opts())
	if err == nil || !strings.Contains(err.Error(), "share/data") || strings.Contains(err.Error(), "share/conf") {
		t.Fatalf("FixUp = %v, want a refusal naming share/data alone", err)
	}
	if got, _ := os.ReadFile(txt); string(got) != "x="+root+"/y\n" {
		t.Errorf("text = %q", got)
	}
	if got, _ := os.ReadFile(bin); !bytes.Contains(got, []byte(bd)) {
		t.Errorf("the binary was rewritten: %q", got)
	}
	// A failing write is reported, not swallowed.
	old := osWriteFile
	defer func() { osWriteFile = old }()
	if err := os.WriteFile(txt, []byte("x="+bd+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	osWriteFile = func(string, []byte, os.FileMode) error { return errors.New("boom") }
	if err := FixUp(opts()); err == nil || err.Error() != "boom" {
		t.Errorf("a failing rewrite = %v, want boom", err)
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
	if err := fixStagingData(root, "", nopLog); err != nil {
		t.Errorf("fix with empty staging prefix: %v", err)
	}
}
