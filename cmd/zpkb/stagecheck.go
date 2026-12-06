package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// runStageCheck implements `zpkb stagecheck`: the REAL staging of `zpkb builder`
// (closure, loader, stubs, the soname census and, with --pass1-ledger-sha256,
// the seed glibc) into a scratch rootfs, with every post-staging check on and
// nothing built. It takes the flags of `builder`.
//
// Exit 0: the rootfs would be accepted. Exit 1: refused, one STAGE-… line per
// offender (code, file, expected, rule; docs/stagecheck.md explains each).
// Exit 2: usage.
//
// It exists because a seed pass is hours of runner time, and the three failures
// that cost one (no loader in the staged glibc; 193 of 257 stubs whose PT_INTERP
// was absent; a NEEDED soname nothing provides) are all decidable from the staged
// tree alone.
func runStageCheck(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "-help") {
		fmt.Fprintln(stdout, "usage: zpkb stagecheck [--out <dir>] [builder flags: --platform, --toolchain, --dist, --seed-from, --pass1-ledger-sha256, ...] [--seed-ledger-sha256 <hex>]\n"+
			"stages a scratch rootfs exactly as `zpkb builder` does, builds nothing, and refuses with STAGE-* codes (see docs/stagecheck.md). exit 0 ok, 1 refused, 2 usage")
		return 0
	}
	// ⛔ ONE parser. stagecheck judges the command line and the builder runs it:
	// they must read the same values. The line is parsed ONCE, with the builder's
	// own flag definitions (the last copy of a repeated flag wins), and the
	// builder is handed the values stagecheck judged, not the original words.
	fs := flag.NewFlagSet("stagecheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	bf := defineBuilderFlags(fs)
	// --seed-ledger-sha256 is stagecheck's own: the ledger the origin claims must
	// name. The builder does not know it.
	want := fs.String("seed-ledger-sha256", "", "the ledger digest origin must find in every seed claim (needs --pass1-ledger-sha256)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseStrayArgs(fs, stderr) {
		return 2
	}
	set := map[string]bool{}
	var bargs []string
	fs.Visit(func(f *flag.Flag) {
		set[f.Name] = true
		if f.Name != "seed-ledger-sha256" {
			bargs = append(bargs, "--"+f.Name+"="+f.Value.String())
		}
	})
	// A dry run stages nothing, so "ok" would be a pass for the wrong reason.
	if *bf.dryRun {
		fmt.Fprintln(stderr, "stagecheck: --dry-run stages nothing, so there is nothing to check; drop it")
		return 2
	}
	pass1, err := normalizePass1Ledger(*bf.pass1Flag)
	if err != nil {
		fmt.Fprintln(stderr, "stagecheck:", err)
		return 2
	}
	if *want != "" && pass1 == "" {
		fmt.Fprintln(stderr, "stagecheck: --seed-ledger-sha256 goes with --pass1-ledger-sha256: origin is only checked for a seed-pass rootfs")
		return 2
	}
	// The flags stagecheck adds go FIRST.
	var lead []string
	out := *bf.out
	if !set["out"] {
		dir, err := os.MkdirTemp("", "zpkb-stagecheck-")
		if err != nil {
			fmt.Fprintln(stderr, "stagecheck:", err)
			return 2
		}
		defer os.RemoveAll(dir)
		lead = append(lead, "--out", dir)
		out = dir
	}
	if !set["require-sonames"] {
		lead = append(lead, "--require-sonames")
	}
	code := stageBuild(append(lead, bargs...), stdout, stderr)
	if code != 0 {
		return code
	}
	// Pass 2 (a rootfs of seed-pass outputs): every installed artifact must carry
	// a verified seed claim whose bytes are the installed bytes. The same check as
	// `zpkb origin --seeded --root`, run here so one stagecheck covers staging,
	// origin and the soname census.
	if pass1 != "" {
		oargs := []string{"--seeded", "--root", filepath.Join(out, guestZpkgDir)}
		if set["platform"] {
			oargs = append(oargs, "--platform", *bf.platform)
		}
		if set["dist"] {
			oargs = append(oargs, "--dist", *bf.dist)
		}
		if *want != "" {
			oargs = append(oargs, "--seed-ledger-sha256", *want)
		}
		if rc := stageOriginCheck(oargs, stderr); rc != 0 {
			return rc
		}
	}
	fmt.Fprintln(stdout, "stagecheck: ok — the rootfs passes every post-staging check")
	return 0
}

// stageOriginCheck runs `origin` with oargs (--seeded --root <out>/zpkg …) and
// turns its refusal into one STAGE-ORIGIN-UNVERIFIED line per offender.
func stageOriginCheck(oargs []string, stderr io.Writer) int {
	var oerr bytes.Buffer
	rc := originSeeded(oargs, io.Discard, &oerr)
	if rc == 0 {
		return 0
	}
	var items []stageRefusal
	for _, l := range strings.Split(strings.TrimSpace(oerr.String()), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			items = append(items, stageRefusal{Code: codeOriginUnverified, File: guestZpkgDir, Expected: "a verified seed claim for every installed artifact", Detail: l})
		}
	}
	if len(items) == 0 {
		items = append(items, stageRefusal{Code: codeOriginUnverified, File: guestZpkgDir, Expected: "a verified seed claim for every installed artifact", Detail: "origin exited " + strconv.Itoa(rc) + " and said nothing"})
	}
	reportStageError(stderr, refuse("rootfs artifacts are not verifiably seed-built", items...))
	return 1
}

// stageBuild is `zpkb builder`; a seam so a test can stage without a registry.
var stageBuild = runBuilder

// originSeeded is `zpkb origin`; a seam so a test does not need a registry.
var originSeeded = runOrigin
