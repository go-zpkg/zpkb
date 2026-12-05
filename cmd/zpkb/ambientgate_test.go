package main

import (
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/buildscript"
)

func TestCheckAmbientPresent(t *testing.T) {
	all := buildscript.ZpkxAmbientProjects()
	if err := checkAmbientPresent(append([]string{"llvm.org"}, all...), nil); err != nil {
		t.Fatalf("complete list refused: %v", err)
	}
	// What an earlier chunk of the same stage holds counts.
	if err := checkAmbientPresent([]string{"zlib.net"}, all); err != nil {
		t.Fatalf("stage-held projects refused: %v", err)
	}
	// Pass 1z: every member but libcxx.llvm.org.
	err := checkAmbientPresent([]string{"gnu.org/glibc", "kernel.org/linux-headers", "gnu.org/binutils", "llvm.org"}, nil)
	if err == nil {
		t.Fatal("list without libcxx.llvm.org accepted")
	}
	msg := err.Error()
	for _, want := range []string{refusalAmbientMissing, "lacks libcxx.llvm.org", "in order after llvm.org", "docs/refusal-codes.md"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "lacks gnu.org") {
		t.Errorf("message names a project that is present: %q", msg)
	}
	// Several missing are all named.
	err = checkAmbientPresent(nil, nil)
	for _, p := range all {
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("empty list: %v does not name %s", err, p)
		}
	}
}

func TestAmbientGateApplies(t *testing.T) {
	cases := []struct {
		name                                          string
		libc, platform                                string
		ledger, boot, require, mirror, testOnly, want bool
	}{
		{"seed ledger", "zpkx", "linux", true, false, false, false, false, true},
		{"bootstrap", "zpkx", "linux", false, true, false, false, false, true},
		{"explicit", "zpkx", "linux", false, false, true, false, false, true},
		{"ordinary run", "zpkx", "linux", false, false, false, false, false, false},
		{"system libc", "", "linux", true, true, true, false, false, false},
		{"not linux", "zpkx", "darwin", true, true, true, false, false, false},
		{"mirror", "zpkx", "linux", true, true, true, true, false, false},
		{"test only", "zpkx", "linux", true, true, true, false, true, false},
	}
	for _, c := range cases {
		if got := ambientGateApplies(c.libc, c.platform, c.ledger, c.boot, c.require, c.mirror, c.testOnly); got != c.want {
			t.Errorf("%s: applies = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestStageHas(t *testing.T) {
	if got := stageHas(nil); got != nil {
		t.Errorf("nil plan: %v", got)
	}
	p := &stagePlan{Artifacts: []stageEntry{{Project: "a.org"}, {Project: "b.org"}}}
	if got := strings.Join(stageHas(p), " "); got != "a.org b.org" {
		t.Errorf("stageHas = %q", got)
	}
}

// TestRunFactoryRefusesSeedWithoutAmbient is the end to end refusal: nothing is
// built, the code and the missing project are on stderr.
func TestRunFactoryRefusesSeedWithoutAmbient(t *testing.T) {
	h := newFactoryHarness(t)
	for _, p := range []string{"lib.org", "gnu.org/glibc", "kernel.org/linux-headers", "gnu.org/binutils", "llvm.org", "libcxx.llvm.org"} {
		writeClosureRecipe(t, h.pantry, p, "versions:\n  github: a/lib/tags\nbuild: make\n")
	}
	code := h.run(t, "--libc", "zpkx", "--require-ambient", "--max-versions", "1", "--no-closure",
		"--recipes", "lib.org gnu.org/glibc kernel.org/linux-headers gnu.org/binutils llvm.org")
	if code != 2 {
		t.Fatalf("code = %d, want 2; stderr = %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), refusalAmbientMissing) || !strings.Contains(h.errb.String(), "lacks libcxx.llvm.org") {
		t.Fatalf("stderr = %s", h.errb.String())
	}
	if len(h.built) != 0 {
		t.Fatalf("built %v before refusing", h.built)
	}
	// The same list with the runtime added starts.
	code = h.run(t, "--libc", "zpkx", "--require-ambient", "--max-versions", "1", "--no-closure",
		"--recipes", "lib.org gnu.org/glibc kernel.org/linux-headers gnu.org/binutils llvm.org libcxx.llvm.org")
	if code != 0 {
		t.Fatalf("complete list: code = %d; stderr = %s", code, h.errb.String())
	}
}
