package fixup

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// fixStagingData removes the +builddir staging prefix from the installed TEXT
// the narrower passes left it in: the files under share/ and lib/ that
// fixStagingScripts never looked at.
//
// Seed pass 1i measured what it costs to leave it:
//
//	bison:    …/v3.8.2-h3arj…+builddir/share/bison/m4sugar/m4sugar.m4: cannot open
//	autoconf: m4sugar.m4 not found (autom4te.cfg under share/)
//	automake: the same, through its libdir
//
// A recipe configures with the staging prefix, the build bakes it into data the
// tool reads at run time, and the directory is renamed away the moment the tree
// is staged onto its final prefix.
//
// THE CHOICE, and why not the other one. The alternative is to build with
// --prefix equal to the final prefix, so nothing is baked wrong. It was
// declined: the staging suffix exists so a build that fails, or two that run
// at once, never write into a directory a consumer can already resolve (the
// runner renames the finished tree into place), and every recipe's
// `make install` would then write straight into the store.
//
// WHAT IS REWRITTEN, and what is not (v0.127.0). v0.126.0 also rewrote
// binaries in place at fixed width. An adversarial review showed that this
// silently corrupts a Go binary (strings are pointer+length, packed back to
// back, so the shift moves the neighbours), a stored zip member and a gzip
// stream (their CRC-32), and a second pointer into the middle of a merged
// literal, and that the gate still passed. A binary is therefore NEVER
// rewritten here: only a file that is valid UTF-8, holds no NUL byte and is not
// length-prefixed text (PHP serialize, as in PEAR's .registry) is edited as
// text. Anything else that names the staging path is left as it is and the gate
// below refuses it, listing the file; `skip keep-builddir` is the recipe's
// explicit escape.
func fixStagingData(prefix, buildInstall string, log func(string, ...any)) error {
	return eachFileNaming(prefix, buildInstall, func(p string, b []byte, link bool) error {
		if link || !isPlainText(b) {
			return nil
		}
		return rewriteFile(p, buildInstall, "", prefix, log)
	})
}

// serialized matches the length prefix of PHP serialize (s:12:"…"): editing the
// text inside it without recomputing the count leaves a file PHP rejects.
var serialized = regexp.MustCompile(`s:[0-9]+:"`)

// isPlainText reports whether b can be edited as text without breaking a format
// that counts its bytes: valid UTF-8, no NUL, no length-prefixed strings.
func isPlainText(b []byte) bool {
	return bytes.IndexByte(b, 0) < 0 && utf8.Valid(b) && !serialized.Match(b)
}

// eachFileNaming calls fn for every regular file under dir whose bytes contain
// name, with those bytes (link false), and for every symbolic link whose target
// contains name, with the target (link true). Nothing is called when name is
// empty or is dir itself (no staging prefix, or one equal to the final one).
func eachFileNaming(dir, name string, fn func(path string, b []byte, link bool) error) error {
	if name == "" || name == dir {
		return nil
	}
	ents, err := osReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := eachFileNaming(p, name, fn); err != nil {
				return err
			}
			continue
		}
		var b []byte
		link := e.Type()&os.ModeSymlink != 0
		switch {
		case link:
			t, err := osReadlink(p)
			if err != nil {
				return err
			}
			b = []byte(t)
		case e.Type().IsRegular():
			if b, err = osReadFile(p); err != nil {
				return err
			}
		default:
			continue
		}
		if !bytes.Contains(b, []byte(name)) {
			continue
		}
		if err := fn(p, b, link); err != nil {
			return err
		}
	}
	return nil
}

// checkNoBuilddir refuses a staged tree in which any file, or the target of any
// symbolic link, still names the +builddir path: it names a directory that is
// gone once the tree is installed. A Mach-O (macho.go owns its install names
// and logs "skip macho" for one it could not fit) is tolerated on darwin and
// not judged here.
func checkNoBuilddir(prefix, buildInstall string, skipMachO bool) error {
	var hits []string
	err := eachFileNaming(prefix, buildInstall, func(p string, _ []byte, link bool) error {
		switch {
		case link:
			hits = append(hits, relTo(p, prefix)+" (symlink)")
		case !(skipMachO && isMachO(p)):
			hits = append(hits, relTo(p, prefix))
		}
		return nil
	})
	if err != nil || len(hits) == 0 {
		return err
	}
	sort.Strings(hits)
	shown := hits[:min(len(hits), 20)]
	return fmt.Errorf("%d installed file(s) still name the staging path %s, which does not exist once the tree is installed (binaries, archives, compressed or length-prefixed files are never rewritten): %s (opt out with skip keep-builddir)",
		len(hits), buildInstall, strings.Join(shown, ", "))
}
