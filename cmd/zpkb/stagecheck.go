package main

import (
	"bytes"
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
	args = append([]string(nil), args...)
	// A dry run stages nothing, so "ok" would be a pass for the wrong reason.
	// Read as Go's flag package reads a boolean: bare --dry-run is true and never
	// takes the next word (`--dry-run false` is true plus a stray word).
	if v, given := boolFlag(args, "dry-run"); given && v {
		fmt.Fprintln(stderr, "stagecheck: --dry-run stages nothing, so there is nothing to check; drop it")
		return 2
	}
	// The flags stagecheck adds go FIRST: Go's flag parser stops at the first
	// positional argument, so one added at the end would silently not apply.
	var lead []string
	if !hasFlag(args, "out") {
		dir, err := os.MkdirTemp("", "zpkb-stagecheck-")
		if err != nil {
			fmt.Fprintln(stderr, "stagecheck:", err)
			return 2
		}
		defer os.RemoveAll(dir)
		lead = append(lead, "--out", dir)
	}
	if !hasFlag(args, "require-sonames") {
		lead = append(lead, "--require-sonames")
	}
	args = append(lead, args...)
	// --seed-ledger-sha256 is stagecheck's own: the ledger the origin claims must
	// name. The builder does not know it.
	want, args := stripFlag(args, "seed-ledger-sha256")
	if pass1, _ := flagValue(args, "pass1-ledger-sha256"); want != "" && pass1 == "" {
		fmt.Fprintln(stderr, "stagecheck: --seed-ledger-sha256 goes with --pass1-ledger-sha256: origin is only checked for a seed-pass rootfs")
		return 2
	}
	code := stageBuild(args, stdout, stderr)
	if code != 0 {
		return code
	}
	// Pass 2 (a rootfs of seed-pass outputs): every installed artifact must carry
	// a verified seed claim whose bytes are the installed bytes. The same check as
	// `zpkb origin --seeded --root`, run here so one stagecheck covers staging,
	// origin and the soname census.
	if pass1, _ := flagValue(args, "pass1-ledger-sha256"); pass1 != "" {
		if rc := stageOriginCheck(args, want, stderr); rc != 0 {
			return rc
		}
	}
	fmt.Fprintln(stdout, "stagecheck: ok — the rootfs passes every post-staging check")
	return 0
}

// stageOriginCheck runs `origin --seeded --root <out>/zpkg` and turns its refusal
// into one STAGE-ORIGIN-UNVERIFIED line per offender.
func stageOriginCheck(args []string, want string, stderr io.Writer) int {
	out, _ := flagValue(args, "out")
	oargs := []string{"--seeded", "--root", filepath.Join(out, guestZpkgDir)}
	if p, ok := flagValue(args, "platform"); ok {
		oargs = append(oargs, "--platform", p)
	}
	if d, ok := flagValue(args, "dist"); ok {
		oargs = append(oargs, "--dist", d)
	}
	if want != "" {
		oargs = append(oargs, "--seed-ledger-sha256", want)
	}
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

// flagValue returns the value of --name (also -name, --name=v), and whether it
// was given, looking only before a "--".
func flagValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if a == "--" {
			return "", false
		}
		t := strings.TrimLeft(a, "-")
		if t == a {
			continue
		}
		if t == name && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(t, name+"=") {
			return strings.TrimPrefix(t, name+"="), true
		}
	}
	return "", false
}

// boolFlag reads a boolean flag the way Go's flag package does: --name and -name
// are true and never take the next word; --name=v is strconv.ParseBool(v), and a
// value that is not a boolean reads as true, so the caller refuses it (the flag
// parser would reject it too). It looks only before a "--".
func boolFlag(args []string, name string) (val, given bool) {
	for _, a := range args {
		if a == "--" {
			return false, false
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		t := strings.TrimLeft(a, "-")
		switch {
		case t == name:
			return true, true
		case strings.HasPrefix(t, name+"="):
			v, err := strconv.ParseBool(strings.TrimPrefix(t, name+"="))
			return err != nil || v, true
		}
	}
	return false, false
}

// stripFlag removes --name and its value from args and returns the value.
func stripFlag(args []string, name string) (string, []string) {
	var rest []string
	val := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := strings.TrimLeft(a, "-")
		switch {
		case a == "--":
			return val, append(rest, args[i:]...)
		case t != a && t == name && i+1 < len(args):
			val = args[i+1]
			i++
		case t != a && strings.HasPrefix(t, name+"="):
			val = strings.TrimPrefix(t, name+"=")
		default:
			rest = append(rest, a)
		}
	}
	return val, rest
}

// hasFlag reports whether args names the flag, as -name, --name or either with =.
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") {
			continue // a value or an argument, not a flag
		}
		a = strings.TrimLeft(a, "-")
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}
