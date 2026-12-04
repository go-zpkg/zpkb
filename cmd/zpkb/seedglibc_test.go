package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/buildscript"
)

const (
	closureHash = "closureclosureclos"
	seedHash    = "seedseedseedseeds"
	closureSum  = "1111111111111111111111111111111111111111111111111111111111111111"
	seedSum     = "2222222222222222222222222222222222222222222222222222222222222222"
	otherSum    = "3333333333333333333333333333333333333333333333333333333333333333"
	ledgerHex   = "4444444444444444444444444444444444444444444444444444444444444444"
)

func provenanceJSON(deps ...[2]string) []byte {
	var b strings.Builder
	b.WriteString(`{"predicate":{"buildDefinition":{"resolvedDependencies":[`)
	for i, d := range deps {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"uri":"` + d[0] + `"`)
		if d[1] != "" {
			b.WriteString(`,"digest":{"sha256":"` + d[1] + `"}`)
		}
		b.WriteString("}")
	}
	b.WriteString(`]}}}`)
	return []byte(b.String())
}

func TestPickSeedGlibc(t *testing.T) {
	glibc := func(v, sum string) [2]string { return [2]string{"pkg:generic/gnu.org/glibc@" + v, sum} }
	t.Run("one seed glibc beside the closure's own", func(t *testing.T) {
		mats, err := parseSeedMaterials(provenanceJSON(
			[2]string{"pkg:generic/gnu.org/gcc@14.1.0", ""}, // environment: no digest
			glibc("2.44.0", closureSum),                     // the closure's own artifact
			glibc("2.44.0", seedSum),
			[2]string{"pkg:generic/gnu.org/bash@5.2", otherSum}, // another seed artifact
			[2]string{"https://example.org/glibc.tar.xz", otherSum},
		))
		if err != nil {
			t.Fatal(err)
		}
		m, err := pickSeedGlibc(mats, "sha256:"+closureSum)
		if err != nil || m.Digest != seedSum || m.Version != "2.44.0" {
			t.Fatalf("got %+v, %v", m, err)
		}
	})
	t.Run("none is a refusal", func(t *testing.T) {
		mats, _ := parseSeedMaterials(provenanceJSON(glibc("2.44.0", closureSum)))
		if _, err := pickSeedGlibc(mats, closureSum); err == nil || !strings.Contains(err.Error(), "no seed loader") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("two is a refusal that names both", func(t *testing.T) {
		mats, _ := parseSeedMaterials(provenanceJSON(glibc("2.43.0", seedSum), glibc("2.44.0", otherSum)))
		_, err := pickSeedGlibc(mats, closureSum)
		if err == nil || !strings.Contains(err.Error(), seedSum) || !strings.Contains(err.Error(), otherSum) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("bad JSON", func(t *testing.T) {
		if _, err := parseSeedMaterials([]byte("{")); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestNormalizePass1Ledger(t *testing.T) {
	if got, err := normalizePass1Ledger(""); got != "" || err != nil {
		t.Fatalf("empty: %q %v", got, err)
	}
	for _, in := range []string{ledgerHex, "sha256:" + ledgerHex} {
		if got, err := normalizePass1Ledger(in); got != ledgerHex || err != nil {
			t.Fatalf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"sha256:abc", strings.Repeat("A", 64), "sha512:" + ledgerHex, ledgerHex + "0"} {
		if _, err := normalizePass1Ledger(in); err == nil {
			t.Fatalf("%q was accepted", in)
		}
	}
}

// seedGlibcRig sets the seams so stageSeedGlibc runs against a temp store.
type seedGlibcRig struct {
	o       stageOptions
	zpkgDir string
	closure []artifact.Resolved
	// install is what the fake installer does; the default writes a marked prefix.
	installed  []string
	wantLedger string
}

func newSeedGlibcRig(t *testing.T) *seedGlibcRig {
	t.Helper()
	base := t.TempDir()
	r := &seedGlibcRig{zpkgDir: filepath.Join(base, "root", "zpkg")}
	r.o = stageOptions{Root: filepath.Join(base, "root"), OS: "linux", Arch: "x86_64",
		Dist: "oci://reg.example/packages", Pass1Ledger: ledgerHex, Log: func(string) {}}
	v := artifact.ParseVer("2.44.0")
	v.Variant = closureHash
	r.closure = []artifact.Resolved{{Project: artifact.GlibcProject, Version: v}}
	closurePrefix := filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+closureHash)
	touchFile(t, filepath.Join(closurePrefix, "lib", "ld-linux-x86-64.so.2"))

	oldProv, oldWith, oldPick, oldInstall, oldSet := seedProvenance, withSeedSource, pickSeedVersion, installFor, setSeedLedger
	t.Cleanup(func() {
		seedProvenance, withSeedSource, pickSeedVersion, installFor, setSeedLedger = oldProv, oldWith, oldPick, oldInstall, oldSet
	})
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		if dist != "oci://reg.example/packages" || project != artifact.GlibcProject || tag != "2.44.0-h"+closureHash || want != ledgerHex {
			t.Errorf("seedProvenance(%q, %q, %q, %q)", dist, project, tag, want)
		}
		return want, "sha256:" + closureSum, provenanceJSON(
			[2]string{"pkg:generic/gnu.org/glibc@2.44.0", closureSum},
			[2]string{"pkg:generic/gnu.org/glibc@2.44.0", seedSum}), nil
	}
	withSeedSource = func(from string, fn func() error) error {
		if from != artifact.SeedRegistry {
			t.Errorf("the seed was read from %q, not the one registry", from)
		}
		return fn()
	}
	pickSeedVersion = func(project string, cs []string, osn, arch string) (artifact.Ver, error) {
		if len(cs) != 1 || cs[0] != "=2.44.0" {
			t.Errorf("constraints = %v", cs)
		}
		v := artifact.ParseVer("2.44.0")
		v.Variant = seedHash
		return v, nil
	}
	installFor = func(res artifact.Resolved, dir, osn, arch string) (bool, error) {
		p := filepath.Join(dir, res.Project, "v"+res.Version.Raw+"-h"+res.Version.Variant)
		touchFile(t, filepath.Join(p, "lib", "glibc-2.44", "ld-linux-x86-64.so.2"))
		sum := seedSum
		if r.wantLedger != "" {
			sum = r.wantLedger
		}
		if err := os.WriteFile(filepath.Join(p, artifact.SeedMarkerName), []byte("sha256:"+sum+"\n"), 0o444); err != nil {
			return false, err
		}
		r.installed = append(r.installed, p)
		return true, nil
	}
	return r
}

func touchFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestStageSeedGlibc(t *testing.T) {
	r := newSeedGlibcRig(t)
	got, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+seedHash)
	if got != want {
		t.Errorf("seed prefix = %q, want %q", got, want)
	}
	// The record names the CLOSURE's glibc at its guest path, never the seed's.
	rec, err := os.ReadFile(filepath.Join(r.zpkgDir, buildscript.BuildGlibcRecord))
	if err != nil {
		t.Fatal(err)
	}
	if g := strings.TrimSpace(string(rec)); g != "/zpkg/gnu.org/glibc/v2.44.0-h"+closureHash {
		t.Errorf("record = %q", g)
	}
	// The seed's prefix is marked, so every gate treats it as a seed.
	if d, seeded, err := artifact.IsSeedPrefix(got); err != nil || !seeded || d != "sha256:"+seedSum {
		t.Errorf("IsSeedPrefix = %q %v %v", d, seeded, err)
	}
	// The closure's glibc is untouched and unmarked.
	if _, seeded, _ := artifact.IsSeedPrefix(filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+closureHash)); seeded {
		t.Error("the closure's glibc was marked as a seed")
	}
	// The scratch ledger directory is gone.
	ents, _ := os.ReadDir(filepath.Dir(r.o.Root))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".seed-glibc-") {
			t.Errorf("left %s behind", e.Name())
		}
	}
}

// $ZPKG_DIST is a list and a pass's own, empty destination leads it: the
// pass-1 glibc is read from whichever entry vouches for it, and when none does
// every refusal is in the error.
func TestStageSeedGlibcAsksEveryRegistryOfTheDistList(t *testing.T) {
	r := newSeedGlibcRig(t)
	good := seedProvenance
	var asked []string
	seedProvenance = func(dist, project, tag, osn, arch, want string) (string, string, []byte, error) {
		asked = append(asked, dist)
		if dist == "oci://empty.example/dest" {
			return "", "", nil, errors.New("not found here")
		}
		return good(dist, project, tag, osn, arch, want)
	}
	r.o.Dist = "oci://empty.example/dest, oci://reg.example/packages, oci://never.example/after"
	if _, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0] != "oci://empty.example/dest" || asked[1] != "oci://reg.example/packages" {
		t.Errorf("asked %v, want the first two in order and no more", asked)
	}

	r2 := newSeedGlibcRig(t)
	seedProvenance = func(dist, _, _, _, _, _ string) (string, string, []byte, error) {
		return "", "", nil, errors.New("no luck at " + dist)
	}
	r2.o.Dist = "oci://a.example/x oci://b.example/y"
	_, err := stageSeedGlibc(r2.o, r2.zpkgDir, r2.closure)
	if err == nil || !strings.Contains(err.Error(), "any of 2 registries") ||
		!strings.Contains(err.Error(), "no luck at oci://a.example/x") || !strings.Contains(err.Error(), "no luck at oci://b.example/y") {
		t.Fatalf("err = %v, want both refusals", err)
	}
	if len(r2.installed) != 0 {
		t.Errorf("installed %v after a refusal", r2.installed)
	}
}

func TestStageSeedGlibcWithoutALedgerDoesNothing(t *testing.T) {
	r := newSeedGlibcRig(t)
	r.o.Pass1Ledger = ""
	installFor = func(artifact.Resolved, string, string, string) (bool, error) {
		t.Fatal("installed with no pass-1 ledger")
		return false, nil
	}
	if p, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure); p != "" || err != nil {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := os.Stat(filepath.Join(r.zpkgDir, buildscript.BuildGlibcRecord)); err == nil {
		t.Error("a record was written, which would change every non-seed build")
	}
}

func TestStageSeedGlibcRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		arm  func(r *seedGlibcRig)
		want string
	}{
		{"no glibc in the closure", func(r *seedGlibcRig) { r.closure = nil }, "has no gnu.org/glibc"},
		{"no registry", func(r *seedGlibcRig) { r.o.Dist = "" }, "needs a registry"},
		{"the provenance is not vouched for", func(r *seedGlibcRig) {
			seedProvenance = func(string, string, string, string, string, string) (string, string, []byte, error) {
				return "", "", nil, errors.New("the signed seed ledger is another one")
			}
		}, "not vouched for"},
		{"the provenance names no seed glibc", func(r *seedGlibcRig) {
			seedProvenance = func(string, string, string, string, string, string) (string, string, []byte, error) {
				return ledgerHex, "sha256:" + closureSum, provenanceJSON([2]string{"pkg:generic/gnu.org/glibc@2.44.0", closureSum}), nil
			}
		}, "no seed loader"},
		{"the install is skipped (a prefix is already there)", func(r *seedGlibcRig) {
			installFor = func(artifact.Resolved, string, string, string) (bool, error) { return false, nil }
		}, "no gnu.org/glibc prefix"},
		{"the bytes are not the ones the provenance names", func(r *seedGlibcRig) { r.wantLedger = otherSum }, "fetched other bytes"},
		{"the installer fails", func(r *seedGlibcRig) {
			installFor = func(artifact.Resolved, string, string, string) (bool, error) {
				return false, errors.New("verify: no signature")
			}
		}, "no signature"},
		{"the seed cannot be picked", func(r *seedGlibcRig) {
			pickSeedVersion = func(string, []string, string, string) (artifact.Ver, error) {
				return artifact.Ver{}, errors.New("not in the registry")
			}
		}, "not in the registry"},
		{"the closure's glibc is itself a seed prefix", func(r *seedGlibcRig) {
			p := filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+closureHash, artifact.SeedMarkerName)
			if err := os.WriteFile(p, []byte("sha256:"+closureSum+"\n"), 0o444); err != nil {
				t.Fatal(err)
			}
		}, "carries the seed marker"},
		{"the closure's glibc is not on disk", func(r *seedGlibcRig) {
			if err := os.RemoveAll(filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+closureHash)); err != nil {
				t.Fatal(err)
			}
		}, "is not at"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSeedGlibcRig(t)
			c.arm(r)
			var err error
			noPanic(t, func() { _, err = stageSeedGlibc(r.o, r.zpkgDir, r.closure) })
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
			if _, e := os.Stat(filepath.Join(r.zpkgDir, buildscript.BuildGlibcRecord)); e == nil {
				t.Error("a build record was left after a refusal")
			}
		})
	}
}

// stageWithSeedStub drives the whole stageBuilder over the rig, with one stub in
// /usr/bin whose target exists ONLY once the seed glibc is staged (the seed's
// install lays it down), the way a first-pass binary's loader does.
func stageWithSeedStub(t *testing.T, pass1, mode string) (*seedGlibcRig, []string, error) {
	t.Helper()
	fakeStage(t)
	r := newSeedGlibcRig(t)
	if mode == "noprov" {
		seedProvenance = func(string, string, string, string, string, string) (string, string, []byte, error) {
			return "", "", nil, errors.New("not vouched for")
		}
	}
	seedInstall := installFor
	resolveClosureFor = func(map[string]string, string, string) ([]artifact.Resolved, error) { return r.closure, nil }
	installFor = func(res artifact.Resolved, dir, osn, arch string) (bool, error) {
		if res.Version.Variant == closureHash {
			return false, nil // already on disk
		}
		if mode != "notool" {
			touchFile(t, filepath.Join(dir, "seed-only", "bin", "tool"))
		}
		return seedInstall(res, dir, osn, arch)
	}
	findLoaderFor = func(dir, arch string) string {
		return filepath.Join(dir, "gnu.org/glibc", "v2.44.0-h"+closureHash, "lib", "ld-linux-x86-64.so.2")
	}
	stubBinsStaged = func([]artifact.Resolved, artifact.Stage) (int, error) {
		stub := stubScriptHead + "\"\nexec \"/zpkg/seed-only/bin/tool\" \"$@\"\n"
		if err := os.MkdirAll(filepath.Join(r.o.Root, "usr", "bin"), 0o755); err != nil {
			return 0, err
		}
		return 1, os.WriteFile(filepath.Join(r.o.Root, "usr", "bin", "tool"), []byte(stub), 0o755)
	}
	var log []string
	o := r.o
	o.Pass1Ledger = pass1
	o.Roots = map[string]string{"gnu.org/glibc": "*"}
	o.Log = func(s string) { log = append(log, s) }
	return r, log, stageBuilder(o)
}

func TestStageBuilderAuditsStubsAfterTheSeedGlibcIsStaged(t *testing.T) {
	_, _, err := stageWithSeedStub(t, ledgerHex, "")
	if err != nil {
		t.Fatalf("a stub whose loader is the seed's must pass once the seed is staged: %v", err)
	}
}

func TestStageBuilderWithoutALedgerStillRefusesAStubWhoseTargetIsAbsent(t *testing.T) {
	_, _, err := stageWithSeedStub(t, "", "")
	if err == nil || !strings.Contains(err.Error(), "stub targets") {
		t.Fatalf("err = %v, want the stub audit to refuse", err)
	}
}

func TestBuilderPass1LedgerFlag(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"not a digest":      {[]string{"--pass1-ledger-sha256", "sha256:xyz", "--dry-run"}, "not sha256"},
		"uppercase refused": {[]string{"--pass1-ledger-sha256", strings.Repeat("A", 64), "--dry-run"}, "not sha256"},
		"with --seed-from":  {[]string{"--pass1-ledger-sha256", "sha256:" + ledgerHex, "--seed-from", "oci://x/y", "--dry-run"}, "different passes"},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errb strings.Builder
			if rc := runBuilder(tc.args, &out, &errb); rc != 2 || !strings.Contains(errb.String(), tc.want) {
				t.Errorf("rc=%d stderr=%q, want 2 and %q", rc, errb.String(), tc.want)
			}
		})
	}
}

func TestStageBuilderStopsWhenTheSeedGlibcCannotBeStaged(t *testing.T) {
	_, _, err := stageWithSeedStub(t, ledgerHex, "noprov")
	if err == nil || !strings.Contains(err.Error(), "not vouched for") {
		t.Fatalf("err = %v, want the seed glibc refusal", err)
	}
}

func TestStageBuilderAuditsStubsAfterSeedingAndRefusesAnAbsentTarget(t *testing.T) {
	_, _, err := stageWithSeedStub(t, ledgerHex, "notool")
	if err == nil || !strings.Contains(err.Error(), "stub targets") {
		t.Fatalf("err = %v, want the stub audit to refuse after the seed is staged", err)
	}
}

// Each failure below must say what it is, not fall through to a later refusal
// that happens to fit: the message is what tells the next reader which step broke.
func TestStageSeedGlibcSaysWhichStepFailed(t *testing.T) {
	t.Run("provenance that is not JSON", func(t *testing.T) {
		r := newSeedGlibcRig(t)
		seedProvenance = func(string, string, string, string, string, string) (string, string, []byte, error) {
			return ledgerHex, "sha256:" + closureSum, []byte("not json"), nil
		}
		_, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
		if err == nil || !strings.Contains(err.Error(), "provenance") || strings.Contains(err.Error(), "no seed loader") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a closure marker that cannot be read", func(t *testing.T) {
		r := newSeedGlibcRig(t)
		marker := filepath.Join(r.zpkgDir, "gnu.org/glibc", "v2.44.0-h"+closureHash, artifact.SeedMarkerName)
		if err := os.WriteFile(marker, []byte("sha256:"+closureSum+"\n"), 0o444); err != nil {
			t.Fatal(err)
		}
		denied(t, marker)
		_, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
		if err == nil || strings.Contains(err.Error(), "install the seed") || len(r.installed) != 0 {
			t.Fatalf("err = %v, installed = %v", err, r.installed)
		}
	})
	t.Run("no scratch directory can be made", func(t *testing.T) {
		r := newSeedGlibcRig(t)
		parent := filepath.Dir(r.o.Root)
		if err := os.Chmod(parent, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
		if f, err := os.CreateTemp(parent, "probe"); err == nil {
			f.Close()
			t.Skip("permissions are not enforced here")
		}
		_, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
		if err == nil || len(r.installed) != 0 {
			t.Fatalf("err = %v, installed = %v", err, r.installed)
		}
	})
	t.Run("the seed resolves to the closure's own prefix", func(t *testing.T) {
		r := newSeedGlibcRig(t)
		pickSeedVersion = func(string, []string, string, string) (artifact.Ver, error) {
			v := artifact.ParseVer("2.44.0")
			v.Variant = closureHash
			return v, nil
		}
		_, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
		if err == nil || !strings.Contains(err.Error(), "resolved to the closure's own prefix") {
			t.Fatalf("err = %v", err)
		}
		if _, e := os.Stat(filepath.Join(r.zpkgDir, buildscript.BuildGlibcRecord)); e == nil {
			t.Error("a record was written")
		}
	})
	t.Run("the record cannot be written", func(t *testing.T) {
		r := newSeedGlibcRig(t)
		if err := os.MkdirAll(filepath.Join(r.zpkgDir, buildscript.BuildGlibcRecord), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := stageSeedGlibc(r.o, r.zpkgDir, r.closure)
		if err == nil || !strings.Contains(err.Error(), "record the build glibc") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestFindSeedPrefixSaysWhatItCouldNotRead(t *testing.T) {
	t.Run("a store whose name is a bad glob pattern", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "[zpkg")
		_, err := findSeedPrefix(dir, seedSum)
		if err == nil || strings.Contains(err.Error(), "no gnu.org/glibc prefix") {
			t.Fatalf("err = %v, want the glob's own error", err)
		}
	})
	t.Run("a marker that cannot be read", func(t *testing.T) {
		zpkgDir, seed, _ := seedRefsStore(t)
		denied(t, filepath.Join(seed, artifact.SeedMarkerName))
		_, err := findSeedPrefix(zpkgDir, seedSum)
		if err == nil || strings.Contains(err.Error(), "no gnu.org/glibc prefix") {
			t.Fatalf("err = %v, want the read error, not 'not found'", err)
		}
	})
}

func TestBuildTagOfAddsTheBuildHashOnlyWhenKnown(t *testing.T) {
	v := artifact.ParseVer("2.44.0")
	if got := buildTagOf(v); got != v.Raw {
		t.Errorf("without a variant: %q, want %q", got, v.Raw)
	}
	v.Variant = "abc"
	if got := buildTagOf(v); got != v.Raw+"-habc" {
		t.Errorf("with a variant: %q", got)
	}
}

func TestDefaultSeedProvenanceSaysWhereItFailed(t *testing.T) {
	old := sourceVerified
	t.Cleanup(func() { sourceVerified = old })
	sourceVerified = func(_, _, _, _, _ string) (string, [][]byte, []artifact.Referrer, error) {
		return "", nil, nil, errors.New("registry down")
	}
	_, _, _, err := seedProvenance("oci://x/y", "gnu.org/glibc", "2.44.0", "linux", "x86_64", ledgerHex)
	if err == nil || !strings.Contains(err.Error(), "cannot read or authenticate") || !strings.Contains(err.Error(), "registry down") {
		t.Fatalf("err = %v", err)
	}
	// A signed seed-built artifact: the ledger, the digest and the provenance bytes.
	o := seededOrigin()
	d, p, refs := signedFixture(t, o)
	sourceVerified = func(_, _, _, _, _ string) (string, [][]byte, []artifact.Referrer, error) {
		return d, p, refs, nil
	}
	ledger, digest, prov, err := seedProvenance("oci://x/y", "gnu.org/glibc", "2.44.0", "linux", "x86_64", o.Seed)
	if err != nil || ledger != o.Seed || digest != d || len(prov) == 0 {
		t.Fatalf("got %q %q %d bytes, %v", ledger, digest, len(prov), err)
	}
	// Read, but no signature vouches for it: a refusal, never an empty answer.
	sourceVerified = func(_, _, _, _, _ string) (string, [][]byte, []artifact.Referrer, error) {
		return "sha256:" + closureSum, nil, nil, nil
	}
	ledger, digest, prov, err = seedProvenance("oci://x/y", "gnu.org/glibc", "2.44.0", "linux", "x86_64", ledgerHex)
	if err == nil || !strings.Contains(err.Error(), "no signature vouches") || ledger != "" || digest != "" || prov != nil {
		t.Fatalf("got %q %q %q %v", ledger, digest, prov, err)
	}
}
