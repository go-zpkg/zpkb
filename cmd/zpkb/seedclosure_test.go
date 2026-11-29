package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// carryWorld is a registry in a map: which version of which project holds which
// library file, and what that file itself needs.
type carryWorld struct {
	versions     map[string][]string // project -> versions, oldest first
	provides     map[string]string   // project@version -> library file name
	needs        map[string][]string // project@version -> DT_NEEDED of that file
	badResolve   map[string]bool     // project@version -> resolve fails
	failProbe    bool                // installs into a probe dir fail
	failReal     bool                // installs into the real tree fail
	versionCalls int
	ledgerCalls  []string                       // every setSeedLedger path
	installed    []string                       // project@version, real tree only
	closureOf    map[string][]artifact.Resolved // project@version -> extra closure
}

func newCarryWorld(t *testing.T) *carryWorld {
	t.Helper()
	w := &carryWorld{
		versions:   map[string][]string{},
		provides:   map[string]string{},
		needs:      map[string][]string{},
		badResolve: map[string]bool{},
		closureOf:  map[string][]artifact.Resolved{},
	}
	oldV, oldR, oldI, oldL, oldP := versionsFor, resolveClosureFor, installFor, setSeedLedger, seedLedgerPath
	t.Cleanup(func() {
		versionsFor, resolveClosureFor, installFor, setSeedLedger, seedLedgerPath = oldV, oldR, oldI, oldL, oldP
	})
	seedLedgerPath = "/real/ledger"
	setSeedLedger = func(p string) {
		w.ledgerCalls = append(w.ledgerCalls, p)
		if strings.HasSuffix(p, ".carry-probe-ledger") { // the real ledger writes its file
			_ = os.WriteFile(p, []byte("{}"), 0o644)
		}
	}
	versionsFor = func(project, _, _ string) ([]artifact.Ver, bool, error) {
		w.versionCalls++
		vs, ok := w.versions[project]
		if !ok {
			return nil, false, errors.New("no such project " + project)
		}
		var out []artifact.Ver
		for _, v := range vs {
			out = append(out, artifact.ParseVer(v))
		}
		return out, true, nil
	}
	resolveClosureFor = func(roots map[string]string, _, _ string) ([]artifact.Resolved, error) {
		for p, c := range roots {
			key := p + "@" + strings.TrimPrefix(c, "=")
			if w.badResolve[key] {
				return nil, errors.New("cannot resolve " + key)
			}
			return append([]artifact.Resolved{{Project: p, Version: artifact.ParseVer(strings.TrimPrefix(c, "="))}}, w.closureOf[key]...), nil
		}
		return nil, nil
	}
	installFor = func(r artifact.Resolved, dir, _, _ string) (bool, error) {
		probe := strings.Contains(dir, ".carry-probe")
		if (probe && w.failProbe) || (!probe && w.failReal) {
			return false, errors.New("install refused")
		}
		key := r.Project + "@" + r.Version.Raw
		if !probe {
			w.installed = append(w.installed, key)
		}
		lib := filepath.Join(dir, r.Project, "v"+r.Version.Raw+"-hdead", "lib")
		if err := os.MkdirAll(lib, 0o755); err != nil {
			return false, err
		}
		if name := w.provides[key]; name != "" {
			writeELFNeeded(t, filepath.Join(lib, name), w.needs[key]...)
		}
		return true, nil
	}
	return w
}

func carryOpts(t *testing.T) (stageOptions, string, *[]string) {
	t.Helper()
	root := t.TempDir()
	var logs []string
	o := stageOptions{Root: root, OS: "linux", Arch: "x86-64", Log: func(s string) { logs = append(logs, s) }}
	zpkgDir := filepath.Join(root, guestZpkgDir)
	if err := os.MkdirAll(filepath.Join(zpkgDir, "t.org", "v1-hbeef", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	return o, zpkgDir, &logs
}

func needing(t *testing.T, zpkgDir string, names ...string) {
	t.Helper()
	writeELFNeeded(t, filepath.Join(zpkgDir, "t.org", "v1-hbeef", "bin", "tool"), names...)
}

func TestProviderFor(t *testing.T) {
	for soname, want := range map[string]string{
		"libpcre2-8.so.0": "pcre.org/v2",
		"liblz4.so.1":     "lz4.org",
		"liblzma.so.5":    "tukaani.org/xz",
		"libxml2.so.2":    "gnome.org/libxml2",
		"libicuuc.so.71":  "unicode.org",
		"libunknown.so.3": "",
		"":                "",
	} {
		if got := providerFor(soname); got != want {
			t.Errorf("providerFor(%q) = %q, want %q", soname, got, want)
		}
	}
}

// The carry takes the NEWEST version that provides the soname, skips the ones
// that do not, and installs that version's whole closure into the real tree
// under the real ledger — never a probe.
func TestCarryTakesTheNewestVersionThatProvidesTheSoname(t *testing.T) {
	w := newCarryWorld(t)
	w.versions["gnome.org/libxml2"] = []string{"2.12.0", "2.13.9", "2.14.0", "2.15.0"}
	w.provides["gnome.org/libxml2@2.13.9"] = "libxml2.so.2"
	w.provides["gnome.org/libxml2@2.12.0"] = "libxml2.so.2"
	w.provides["gnome.org/libxml2@2.15.0"] = "libxml2.so.16"
	w.badResolve["gnome.org/libxml2@2.14.0"] = true
	w.closureOf["gnome.org/libxml2@2.13.9"] = []artifact.Resolved{{Project: "dep.org", Version: artifact.ParseVer("1")}}
	o, zpkgDir, logs := carryOpts(t)
	needing(t, zpkgDir, "libxml2.so.2")

	carrySonames(o, zpkgDir)

	if got := strings.Join(w.installed, " "); got != "gnome.org/libxml2@2.13.9 dep.org@1" {
		t.Fatalf("installed %q", got)
	}
	if !strings.Contains(strings.Join(*logs, "\n"), "carried gnome.org/libxml2 2.13.9 (2 package(s)) — it provides libxml2.so.2") {
		t.Errorf("no carry line in %q", *logs)
	}
	if n := len(w.ledgerCalls); n < 2 || w.ledgerCalls[n-1] != "/real/ledger" {
		t.Errorf("the ledger was left at %q", w.ledgerCalls)
	}
	if _, err := os.Stat(filepath.Join(o.Root, ".carry-probe")); !os.IsNotExist(err) {
		t.Errorf("the probe directory was left behind: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.Root, ".carry-probe-ledger")); !os.IsNotExist(err) {
		t.Errorf("the probe ledger file was left in the rootfs (zpkb#568): %v", err)
	}
	if _, needed := scanSonames(zpkgDir); len(needed) == 0 {
		t.Error("the tool no longer needs anything")
	}
	if p, _ := scanSonames(zpkgDir); !p["libxml2.so.2"] {
		t.Error("the soname is still provided by nothing")
	}
}

// A carried library may itself need a library: three rounds, then it stops.
func TestCarryFollowsAChainAndStopsAtTheRoundBound(t *testing.T) {
	w := newCarryWorld(t)
	for _, p := range []string{"lz4.org", "tukaani.org/xz", "gnome.org/libxml2", "unicode.org"} {
		w.versions[p] = []string{"1"}
	}
	w.provides["lz4.org@1"], w.needs["lz4.org@1"] = "liblz4.so.1", []string{"liblzma.so.5"}
	w.provides["tukaani.org/xz@1"], w.needs["tukaani.org/xz@1"] = "liblzma.so.5", []string{"libxml2.so.2"}
	w.provides["gnome.org/libxml2@1"], w.needs["gnome.org/libxml2@1"] = "libxml2.so.2", []string{"libicuuc.so.71"}
	w.provides["unicode.org@1"] = "libicuuc.so.71"
	o, zpkgDir, _ := carryOpts(t)
	needing(t, zpkgDir, "liblz4.so.1")

	carrySonames(o, zpkgDir)

	// lz4, xz and libxml2 are carried in three rounds; ICU would be the fourth.
	if got := strings.Join(w.installed, " "); got != "lz4.org@1 tukaani.org/xz@1 gnome.org/libxml2@1" {
		t.Fatalf("installed %q", got)
	}
}

func TestCarryLeavesWhatItCannotNameAndWhatIsProvided(t *testing.T) {
	w := newCarryWorld(t)
	o, zpkgDir, logs := carryOpts(t)
	needing(t, zpkgDir, "libunknown.so.3", "liblz4.so.1")
	w.versions["lz4.org"] = []string{"1"}
	w.provides["lz4.org@1"] = "liblz4.so.1"
	// liblz4 is provided by the tree itself: nothing to carry.
	lib := filepath.Join(zpkgDir, "lz4.org", "v1-hbeef", "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "liblz4.so.1"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	carrySonames(o, zpkgDir)

	if len(w.installed) != 0 || len(*logs) != 0 {
		t.Errorf("carried %v, logged %q", w.installed, *logs)
	}
}

func TestCarryNamesEveryFailure(t *testing.T) {
	w := newCarryWorld(t)
	o, zpkgDir, logs := carryOpts(t)
	needing(t, zpkgDir, "liblz4.so.1", "liblzma.so.5", "libxml2.so.2", "libicuuc.so.71")
	// lz4: the registry has no such project.
	// xz: no version provides it.
	w.versions["tukaani.org/xz"] = []string{"1", "2"}
	// libxml2: the probe cannot install.
	w.versions["gnome.org/libxml2"] = []string{"1"}
	w.failProbe = true
	// unicode: the winner cannot be installed into the real tree.
	w.versions["unicode.org"] = []string{"1"}
	w.provides["unicode.org@1"] = "libicuuc.so.71"

	carrySonames(o, zpkgDir)

	got := strings.Join(*logs, "\n")
	for _, want := range []string{
		"carry lz4.org for liblz4.so.1: no such project lz4.org",
		"carry tukaani.org/xz for liblzma.so.5: none of the 2 newest version(s) provides liblzma.so.5",
		"carry gnome.org/libxml2 for libxml2.so.2: none of the 1 newest version(s)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	w.failProbe, w.failReal = false, true
	*logs = nil
	carrySonames(o, zpkgDir)
	if !strings.Contains(strings.Join(*logs, "\n"), "install unicode.org 1: install refused") {
		t.Errorf("the real install failure was not named: %q", *logs)
	}
}

func TestCarryProbesAtMostTheCapAndSkipsNothingElse(t *testing.T) {
	w := newCarryWorld(t)
	o, zpkgDir, logs := carryOpts(t)
	needing(t, zpkgDir, "libxml2.so.2")
	for i := 0; i < carryProbeCap+5; i++ {
		w.versions["gnome.org/libxml2"] = append(w.versions["gnome.org/libxml2"], fmt.Sprintf("2.%d.0", i))
	}
	w.provides["gnome.org/libxml2@2.0.0"] = "libxml2.so.2" // beyond the cap

	carrySonames(o, zpkgDir)

	want := fmt.Sprintf("none of the %d newest version(s)", carryProbeCap)
	if !strings.Contains(strings.Join(*logs, "\n"), want) || len(w.installed) != 0 {
		t.Errorf("logs %q installed %v", *logs, w.installed)
	}
	// A round that carried nothing is the last one: the registry is asked once.
	if w.versionCalls != 1 {
		t.Errorf("the registry was asked %d times, want 1", w.versionCalls)
	}
}

func TestLegacyVersionDir(t *testing.T) {
	for name, want := range map[string]bool{
		"v2.44.0-huygmob6pipxqlppx": true,
		"v1-h0":                     true,
		"v2.44.0":                   false,
		"2.44.0-habc":               false,
		"v-habc":                    false,
		"v1-h":                      false,
		"v1-hAB":                    false,
		"v1-h{":                     false,
		"v1-h/":                     false,
		"v1-h:":                     false,
		"":                          false,
	} {
		if got := legacyVersionDir(name); got != want {
			t.Errorf("legacyVersionDir(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestAliasLegacyPathsPointsTheOldNameAtTheHashedOne(t *testing.T) {
	root := t.TempDir()
	zpkgDir := filepath.Join(root, "zpkg")
	glibc := filepath.Join(zpkgDir, "gnu.org", "glibc", "v2.44.0-habc", "lib")
	other := filepath.Join(zpkgDir, "gnu.org", "gcc", "libstdcxx", "v16.2.0-hdef", "lib")
	plain := filepath.Join(zpkgDir, "plain.org", "v1", "lib")
	for _, d := range []string{glibc, other, plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(glibc, "ld.so"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An alias that already exists is left alone.
	taken := filepath.Join(root, "pkgx", "gnu.org", "gcc", "libstdcxx", "v16.2.0")
	if err := os.MkdirAll(taken, 0o755); err != nil {
		t.Fatal(err)
	}

	n, err := aliasLegacyPaths(root, zpkgDir)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "pkgx", "gnu.org", "glibc", "v2.44.0", "lib", "ld.so")); err != nil || string(b) != "x" {
		t.Errorf("the legacy path does not reach the file: %v", err)
	}
	target, err := os.Readlink(filepath.Join(root, "pkgx", "gnu.org", "glibc", "v2.44.0"))
	if err != nil || filepath.IsAbs(target) {
		t.Errorf("link target %q (%v) must be relative", target, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "pkgx", "plain.org")); !os.IsNotExist(err) {
		t.Errorf("an unhashed directory was aliased: %v", err)
	}
	// A tree that is not there is an empty answer, not an error.
	if n, err := aliasLegacyPaths(root, filepath.Join(root, "absent")); n != 0 || err != nil {
		t.Errorf("absent tree: n=%d err=%v", n, err)
	}
}

func TestAliasLegacyPathsReportsWhatItCannotCreate(t *testing.T) {
	root := t.TempDir()
	zpkgDir := filepath.Join(root, "zpkg")
	if err := os.MkdirAll(filepath.Join(zpkgDir, "a.org", "v1-hab"), 0o755); err != nil {
		t.Fatal(err)
	}
	// <root>/pkgx is a file: its subdirectories cannot be made.
	if err := os.WriteFile(filepath.Join(root, "pkgx"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := aliasLegacyPaths(root, zpkgDir); err == nil {
		t.Error("a pkgx that is a file was accepted")
	}
	// The parent exists and cannot be written: the symlink is refused.
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	if err := os.Remove(filepath.Join(root, "pkgx")); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "pkgx", "a.org")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := aliasLegacyPaths(root, zpkgDir); err == nil {
		t.Error("a read-only parent was accepted")
	}
}

// stageBuilder carries and aliases for a seed, and only for a seed.
func TestStageBuilderCarriesOnlyWhenSeeded(t *testing.T) {
	for _, carry := range []bool{false, true} {
		fakeStage(t)
		var logs []string
		o := stageOpts(t.TempDir())
		o.Carry = carry
		o.Log = func(s string) { logs = append(logs, s) }
		if err := stageBuilder(o); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(logs, "\n"), "legacy /pkgx path alias"); got != carry {
			t.Errorf("carry=%v: alias line present=%v", carry, got)
		}
	}
}

func TestStageBuilderRefusesAnAliasItCannotMake(t *testing.T) {
	fakeStage(t)
	inner := installFor
	installFor = func(r artifact.Resolved, dir, osn, arch string) (bool, error) {
		if err := os.MkdirAll(filepath.Join(dir, "x.org", "v1-hab"), 0o755); err != nil {
			return false, err
		}
		return inner(r, dir, osn, arch)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pkgx"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	o := stageOpts(root)
	o.Carry = true
	err := stageBuilder(o)
	if err == nil || !strings.Contains(err.Error(), "alias legacy /pkgx paths") {
		t.Errorf("err = %v", err)
	}
}
