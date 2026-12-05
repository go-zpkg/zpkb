package main

import (
	"fmt"
	"io"
	"os"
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
		fmt.Fprintln(stdout, "usage: zpkb stagecheck [--out <dir>] [builder flags: --platform, --toolchain, --dist, --seed-from, --pass1-ledger-sha256, ...]\n"+
			"stages a scratch rootfs exactly as `zpkb builder` does, builds nothing, and refuses with STAGE-* codes (see docs/stagecheck.md). exit 0 ok, 1 refused, 2 usage")
		return 0
	}
	args = append([]string(nil), args...)
	if !hasFlag(args, "out") {
		dir, err := os.MkdirTemp("", "zpkb-stagecheck-")
		if err != nil {
			fmt.Fprintln(stderr, "stagecheck:", err)
			return 2
		}
		defer os.RemoveAll(dir)
		args = append(args, "--out", dir)
	}
	if !hasFlag(args, "require-sonames") {
		args = append(args, "--require-sonames")
	}
	code := runBuilder(args, stdout, stderr)
	if code == 0 {
		fmt.Fprintln(stdout, "stagecheck: ok — the rootfs passes every post-staging check")
	}
	return code
}

// hasFlag reports whether args names the flag, as -name, --name or either with =.
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		a = strings.TrimLeft(a, "-")
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}
