package fixup

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// fixStagingData removes the +builddir staging prefix from every installed file
// the narrower passes left it in: the text under share/ and lib/ that
// fixStagingScripts never looked at, and the string literals inside ELF
// binaries and static archives.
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
// `make install` would then write straight into the store. Rewriting keeps
// that and costs nothing the recipe can see.
//
// Text is rewritten as text. A binary is rewritten IN PLACE AT FIXED WIDTH:
// the final prefix is the staging prefix minus its "+builddir" suffix, so the
// replacement is always shorter, and the rest of the NUL-terminated string is
// moved left with the freed bytes zeroed. No offset in the file changes, which
// is the reason a plain ReplaceAll is wrong for an ELF (stagingscripts.go). The
// one thing this cannot see is a second pointer into the MIDDLE of such a
// literal (tail merging of "…/share" into "…+builddir/share"); the gate below
// makes the remaining cases loud rather than silent.
func fixStagingData(prefix, buildInstall string, skipMachO bool, log func(string, ...any)) error {
	return eachFileNaming(prefix, buildInstall, func(p string, b []byte) error {
		if bytes.IndexByte(b, 0) < 0 {
			return rewriteFile(p, buildInstall, "", prefix, log)
		}
		if skipMachO && isMachO(p) {
			return nil // macho.go owns install names; the gate leaves them to it
		}
		log("fixing %s (in place, fixed width)", p)
		restore, err := ensureWritable(p)
		if err != nil {
			return err
		}
		defer restore()
		// The mode is only used when the file is created, and it exists.
		return osWriteFile(p, padRewrite(b, buildInstall, prefix), 0)
	})
}

// eachFileNaming calls fn for every regular file under dir whose bytes contain
// name, with those bytes. Nothing is called when name is empty or is dir itself
// (no staging prefix, or one equal to the final one).
func eachFileNaming(dir, name string, fn func(path string, b []byte) error) error {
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
		if !e.Type().IsRegular() {
			continue
		}
		b, err := osReadFile(p)
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(name)) {
			continue
		}
		if err := fn(p, b); err != nil {
			return err
		}
	}
	return nil
}

// padRewrite replaces every occurrence of from by to (never longer than from)
// inside b, keeping the length of b: the text after the occurrence, up to the
// string's terminating NUL, moves left and the freed bytes become NUL.
func padRewrite(b []byte, from, to string) []byte {
	// One NUL past the end, so every occurrence has a terminator to find.
	out := append(append([]byte(nil), b...), 0)
	for i := 0; ; {
		k := bytes.Index(out[i:], []byte(from))
		if k < 0 {
			return out[:len(b)]
		}
		at := i + k
		end := at + bytes.IndexByte(out[at:], 0)
		seg := strings.ReplaceAll(string(out[at:end]), from, to)
		n := copy(out[at:end], seg)
		clear(out[at+n : end])
		i = at + len(to)
	}
}

// checkNoBuilddir refuses a staged tree in which any file still names the
// +builddir path: it names a directory that is gone once the tree is installed.
// A Mach-O the rewrite could not fit (macho.go logs "skip macho") is tolerated
// there and not judged here.
func checkNoBuilddir(prefix, buildInstall string, skipMachO bool) error {
	var hits []string
	err := eachFileNaming(prefix, buildInstall, func(p string, _ []byte) error {
		if !(skipMachO && isMachO(p)) {
			hits = append(hits, relTo(p, prefix))
		}
		return nil
	})
	if err != nil || len(hits) == 0 {
		return err
	}
	sort.Strings(hits)
	shown := hits[:min(len(hits), 20)]
	return fmt.Errorf("%d installed file(s) still name the staging path %s, which does not exist once the tree is installed: %s (opt out with skip keep-builddir)",
		len(hits), buildInstall, strings.Join(shown, ", "))
}
