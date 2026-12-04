package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// seedStore lays out a store with one seed prefix and one ordinary one.
func seedRefsStore(t *testing.T) (zpkgDir, seed, closure string) {
	t.Helper()
	zpkgDir = filepath.Join(t.TempDir(), "zpkg")
	seed = filepath.Join(zpkgDir, "gnu.org/glibc", "v2.44.0-hseedseedseedseeds")
	closure = filepath.Join(zpkgDir, "gnu.org/glibc", "v2.44.0-hclosureclosureclos")
	touchFile(t, filepath.Join(seed, "lib/glibc-2.44/ld-linux-x86-64.so.2"))
	touchFile(t, filepath.Join(closure, "lib/ld-linux-x86-64.so.2"))
	if err := os.WriteFile(filepath.Join(seed, artifact.SeedMarkerName), []byte("sha256:"+seedSum+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	return
}

func TestSeedPrefixesFindsOnlyMarkedOnes(t *testing.T) {
	zpkgDir, seed, _ := seedRefsStore(t)
	got, err := seedPrefixes(zpkgDir)
	if err != nil || len(got) != 1 || got[0] != seed {
		t.Fatalf("seedPrefixes = %v, %v; want [%s]", got, err, seed)
	}
	if got, err := seedPrefixes(filepath.Join(t.TempDir(), "absent")); err != nil || len(got) != 0 {
		t.Errorf("a missing store = %v, %v; want none", got, err)
	}
}

func TestRefuseSeedReferences(t *testing.T) {
	zpkgDir, seed, closure := seedRefsStore(t)
	prefixes := []string{seed}
	guestSeed := guestPath(seed, zpkgDir)

	for name, tc := range map[string]struct {
		write func(t *testing.T, p string)
		want  string // "" = accepted
	}{
		"interp is the seed's loader": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestSeed+"/lib/glibc-2.44/ld-linux-x86-64.so.2")
		}, "PT_INTERP"},
		"interp is the seed's loader by host path": {func(t *testing.T, p string) {
			writeELFInterp(t, p, seed+"/lib/glibc-2.44/ld-linux-x86-64.so.2")
		}, "PT_INTERP"},
		"runpath under the seed": {func(t *testing.T, p string) {
			writeELFRunpath(t, p, "$ORIGIN/../lib:"+guestSeed+"/lib", "libc.so.6")
		}, "RUNPATH"},
		"interp is the closure's loader": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestPath(closure, zpkgDir)+"/lib/ld-linux-x86-64.so.2")
		}, ""},
		"a sibling whose name merely starts like the seed's": {func(t *testing.T, p string) {
			writeELFInterp(t, p, guestSeed+"x/lib/ld.so")
		}, ""},
		"not an ELF": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"+guestSeed+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			install := t.TempDir()
			if err := os.MkdirAll(filepath.Join(install, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.write(t, filepath.Join(install, "bin", "tool"))
			err := refuseSeedReferences(install, zpkgDir, prefixes)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "bin/tool")):
				t.Errorf("err = %v, want a refusal naming bin/tool and %s", err, tc.want)
			}
		})
	}

	if err := refuseSeedReferences(t.TempDir(), zpkgDir, nil); err != nil {
		t.Errorf("no seed prefix, nothing to refuse: %v", err)
	}
}

func TestSeededPassIsNotGatedBySeedReferences(t *testing.T) {
	f := &factory{seeded: true}
	if err := f.refuseSeedRefs(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
