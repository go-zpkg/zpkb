package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-zpkg/artifact"
)

// A seed has to CARRY THE CLOSURE OF WHAT IT SHIPS.
//
// Seed pass 1g's registry served artifacts that need a library the registry's
// own newest version no longer provides: gettext wants libxml2.so.2 while the
// newest libxml2 provides .so.16, libpsl wants ICU 71, zstd wants lz4 and xz.
// `--require-sonames` refuses such a tree, and rightly, but a refusal that has no
// way out is a deadlock: the pass that needs the seed cannot build the seed.
// So the staging step closes the gap itself, from the SAME registry — an older
// version of the provider whose files do contain the soname — and the refusal
// stays as the backstop for whatever this cannot close.

var (
	// carrySeed is true while a seed is being staged (--seed-from).
	carrySeed bool
	// seedLedgerPath is the ledger of the run, restored after a probe.
	seedLedgerPath string
	setSeedLedger  = artifact.SetSeedLedgerFile
)

// carryProbeCap bounds how many versions of one provider are tried for one
// soname: a registry carries sixty libxml2 and the answer is among the newest
// (libxml2.so.2 ended with 2.13, the thirteenth from the top).
const carryProbeCap = 24

// carryRounds bounds the carry itself: a carried library may need a library.
const carryRounds = 3

type sonameProvider struct{ prefix, project string }

// sonameProviders names, for a soname family, the project that ships it. A
// table, because the soname does not say which project it came from.
var sonameProviders = []sonameProvider{
	{"libpcre2-", "pcre.org/v2"},
	{"liblz4.so", "lz4.org"},
	{"liblzma.so", "tukaani.org/xz"},
	{"libxml2.so", "gnome.org/libxml2"},
	{"libicu", "unicode.org"},
}

// providerFor is the project that ships a soname, or "".
func providerFor(soname string) string {
	for _, p := range sonameProviders {
		if strings.HasPrefix(soname, p.prefix) {
			return p.project
		}
	}
	return ""
}

// carrySonames installs, for every NEEDED soname nothing provides and whose
// provider is known, the newest version of that provider that does provide it,
// with its closure. It logs each carry and each failure; it never refuses — the
// census that follows does.
func carrySonames(o stageOptions, zpkgDir string) {
	for round := 0; round < carryRounds; round++ {
		progressed := false
		provided, needed := scanSonames(zpkgDir)
		names := make([]string, 0, len(needed))
		for n := range needed {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, name := range names {
			proj := providerFor(name)
			if provided[name] || proj == "" {
				continue
			}
			ok, err := carryOne(o, zpkgDir, name, proj)
			if err != nil {
				o.Log(fmt.Sprintf("builder: carry %s for %s: %v", proj, name, err))
				continue
			}
			if ok {
				progressed = true
				provided, _ = scanSonames(zpkgDir)
			}
		}
		if !progressed {
			return
		}
	}
}

// carryOne probes versions of proj newest-first until one provides soname, then
// installs that version's closure into zpkgDir.
func carryOne(o stageOptions, zpkgDir, soname, proj string) (bool, error) {
	vs, _, err := versionsFor(proj, o.OS, o.Arch)
	if err != nil {
		return false, err
	}
	probe := filepath.Join(o.Root, ".carry-probe")
	defer os.RemoveAll(probe)
	probeLedger := filepath.Join(o.Root, ".carry-probe-ledger")
	defer os.Remove(probeLedger)
	// A probe is not part of the seed: keep it out of the ledger.
	defer setSeedLedger(seedLedgerPath)
	tried := 0
	for i := len(vs) - 1; i >= 0 && tried < carryProbeCap; i-- {
		ver := vs[i].Raw
		tried++
		clo, err := resolveClosureFor(map[string]string{proj: "=" + ver}, o.OS, o.Arch)
		if err != nil {
			continue
		}
		_ = os.RemoveAll(probe)
		setSeedLedger(probeLedger)
		got := false
		for _, r := range clo {
			if r.Project != proj {
				continue
			}
			if _, err := installFor(r, probe, o.OS, o.Arch); err != nil {
				break
			}
			p, _ := scanSonames(probe)
			got = p[soname]
		}
		setSeedLedger(seedLedgerPath)
		if !got {
			continue
		}
		for _, r := range clo {
			if _, err := installFor(r, zpkgDir, o.OS, o.Arch); err != nil {
				return false, fmt.Errorf("install %s %s: %w", r.Project, r.Version.Raw, err)
			}
		}
		o.Log(fmt.Sprintf("builder: carried %s %s (%d package(s)) — it provides %s", proj, ver, len(clo), soname))
		return true, nil
	}
	return false, fmt.Errorf("none of the %d newest version(s) provides %s", tried, soname)
}

// aliasLegacyPaths gives every staged <proj>/v<ver>-h<hash> the name
// /pkgx/<proj>/v<ver>. Artifacts built by the previous generation hold absolute
// paths of that shape (a loader, an RPATH), and the staged glibc lives under a
// hashed name, so those paths dangle: gzip, tar and xmllint were stubs that
// could not start. A relative symlink is the same file under the name the
// binary asks for.
func aliasLegacyPaths(root, zpkgDir string) (int, error) {
	n := 0
	err := filepath.WalkDir(zpkgDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || !legacyVersionDir(d.Name()) {
			return nil
		}
		rel, _ := filepath.Rel(zpkgDir, p)
		base := d.Name()[:strings.LastIndex(d.Name(), "-h")]
		link := filepath.Join(root, "pkgx", filepath.Dir(rel), base)
		if _, err := os.Lstat(link); err == nil {
			return fs.SkipDir
		}
		// A directory that cannot be made makes the symlink below fail, and that
		// error is the one returned: one refusal, not two for the same fault.
		_ = os.MkdirAll(filepath.Dir(link), 0o755)
		target, _ := filepath.Rel(filepath.Dir(link), p)
		if err := os.Symlink(target, link); err != nil {
			return err
		}
		n++
		return fs.SkipDir
	})
	return n, err
}

// legacyVersionDir is v<ver>-h<hash>: a version directory of the hashed layout.
func legacyVersionDir(name string) bool {
	i := strings.LastIndex(name, "-h")
	if !strings.HasPrefix(name, "v") || i < 2 || i+2 >= len(name) {
		return false
	}
	for _, c := range name[i+2:] {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
