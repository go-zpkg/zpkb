package fetch

import (
	"errors"
	"fmt"
	"strings"
)

// GNUSignerUnpinnedCode is the code of the refusal to discover a GNU source for
// which no signer is declared.
const GNUSignerUnpinnedCode = "GNU-SIGNER-UNPINNED"

// ErrGNUSignerUnpinned matches (errors.Is) the refusal to discover the digest of
// a GNU package whose release signer is not declared in gnuSigners.
var ErrGNUSignerUnpinned = errors.New(GNUSignerUnpinnedCode)

// gnuSigners declares, per GNU package (the directory under
// https://ftp.gnu.org/gnu/), the FULL 40-hex fingerprint(s) of the primary key
// that signs its releases. Discovery accepts a signature only from one of
// these, never from "any key in the GNU keyring": the keyring is a pile of
// every maintainer's key, so on its own it answers "somebody in here signed it".
//
// An entry is added only from a GNU release announcement (or the project's own
// page) that someone opened, and the line above it quotes that URL. A signing
// subkey of a listed primary is accepted; any other key is not.
//
// It is a variable so a test can substitute its own table; nothing at run time
// writes it.
var gnuSigners = map[string][]string{
	// "autoconf-2.73 released [stable]", Zack Weinberg, 2026-03-20:
	// https://lists.gnu.org/archive/html/autotools-announce/2026-03/msg00000.html
	// (the 2.72 announcement, .../2023-12/msg00003.html, names the same key).
	"autoconf": {"82F854F3CE73174B8B63174091FCC32B6769AA64"},
}

// gnuPackage is the package directory of a https://ftp.gnu.org/gnu/<pkg>/...
// URL, or "" for any other URL.
func gnuPackage(url string) string {
	const prefix = "https://ftp.gnu.org/gnu/"
	rest, ok := strings.CutPrefix(url, prefix)
	if !ok {
		return ""
	}
	pkg, _, _ := strings.Cut(rest, "/")
	return pkg
}

func gnuSignerUnpinned(url, pkg string) error {
	return fmt.Errorf("%w: %s was read from a GNU mirror and its digest is NOT recorded: no signer is "+
		"declared for the GNU package %q. Add the full 40-hex fingerprint of its release key to gnuSigners "+
		"in fetch/gnu-signers.go, taken from the package's release announcement "+
		"(the mail that announces the release, which quotes the signing key's fingerprint), "+
		"or pin the sha256 in the recipe", ErrGNUSignerUnpinned, url, pkg)
}
