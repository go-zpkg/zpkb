package logical

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

// Digest is a deterministic fingerprint of the EFFECTIVE overrides: for each
// overridden project, in project order, the project name and the sha256 of its
// file's bytes. It is "" for an empty set.
//
// It is independent of directory listing order, of the spelling of the
// directory path, of file names and of mtimes: only the project names and the
// bytes of the files enter. A comment edit in an override DOES move it — the
// bytes are the content; parsing them to a canonical form would be a second
// definition of "the same override" that nothing else here uses.
func (s *Set) Digest() string {
	if s == nil || len(s.byProject) == 0 {
		return ""
	}
	projects := s.Projects()
	sort.Strings(projects)
	h := sha256.New()
	for _, p := range projects {
		sum := s.sums[p]
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write(sum[:])
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
