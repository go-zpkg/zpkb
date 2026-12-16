package main

import (
	"io/fs"
	"path"
	"slices"
)

// The files a loader can reach are decided HERE, once, for the two sides that
// read them: the build-time audit (auditNeededFor, from the install tree) and
// the publish-side announcement (runtimeDepsFromTarball, from the tar headers).
// Each side lists its entries as they are (name, kind, mode, link as written)
// and reads the bytes of the answer itself; neither follows a link on its own
// (go-zpkg/zpkb#623: two implementations diverged twice).

// reachKind is the kind of an entry; anything else (directories, devices) is
// not listed.
type reachKind byte

const (
	reachFile reachKind = iota + 1 // a regular file
	reachSymlink
	reachHardlink
)

// reachEntry is one entry of an install tree or an archive.
type reachEntry struct {
	name string // slash-separated, relative to the install root
	kind reachKind
	mode fs.FileMode // meaningful for a regular file
	link string      // a link's target as written
	// keep marks a regular file whose mode could not be read: it is judged, so
	// the reader reports it.
	keep bool
}

// A chain longer than maxLinkHops (stubtargets.go), or a loop, reaches nothing.

// reachableFiles returns, sorted and without duplicates, the names of the
// regular files a loader can reach: those neededAuditReaches keeps (an execute
// bit anywhere, or under a lib dir), and the regular file at the end of every
// link under a lib dir, through any number of hops.
//
// A link is resolved by name inside the root: a relative target is joined to the
// link's directory, a hard link names its target from the root. An absolute
// target is not followed (the publish side does not know the install prefix, and
// an artifact that links into its own build prefix is not relocatable), nor is a
// target that leaves the root, is missing, or lies behind a symlinked
// directory: such a name is not an entry on either side. These are documented
// gaps (docs/refusal-codes.md), identical on both sides because there is one
// function.
func reachableFiles(entries []reachEntry) []string {
	idx := make(map[string]reachEntry, len(entries))
	for _, e := range entries {
		idx[path.Clean(e.name)] = e
	}
	set := map[string]bool{}
	for _, e := range entries {
		name := path.Clean(e.name)
		switch {
		case e.kind == reachFile:
			if e.keep || neededAuditReaches(name, e.mode) {
				set[name] = true
			}
		case inLibDir(name):
			if t := resolveLink(idx, name, e); t != "" {
				set[t] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// resolveLink follows the link entry e, named name, to a regular file and
// returns its name, or "".
func resolveLink(idx map[string]reachEntry, name string, e reachEntry) string {
	for hop := 0; hop < maxLinkHops; hop++ {
		t := path.Clean(e.link)
		if e.kind == reachSymlink {
			t = path.Join(path.Dir(name), e.link)
		}
		// An absolute target is no entry in idx (a hard link) or is read from the
		// link's own directory (a symlink), where every file is already reached:
		// it is never followed to the real path. Nor is a target that is empty,
		// "." or leaves the root, or a missing one: the zero kind ends the walk.
		n := idx[t]
		switch n.kind {
		case reachFile:
			return t
		case reachSymlink, reachHardlink:
			name, e = t, n
		default:
			return ""
		}
	}
	return ""
}
