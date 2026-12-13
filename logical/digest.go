package logical

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
)

// DigestOf is a deterministic fingerprint of the EFFECTIVE overrides of the
// named projects: for each of them that the set overrides, in project order,
// the project name and its parsed operations. It is "" when none of them is
// overridden, which is what a lock written without overrides says.
//
// Only the projects asked for enter. A lock's closure is a few projects out of
// the pantry, and one overrides directory is shared by every lock: hashing the
// whole directory would fail every lock's check on any edit to a project that
// lock never touches, without a single pin having moved.
//
// What enters is the parsed form, not the file's bytes: comments, layout and
// every `why` (a reason, not an effect) are left out, so editing the prose
// around an override does not read as a different override. The path, the verb
// and its operands, in order, do.
//
// It is independent of directory listing order, of the spelling of the
// directory path, of file names and of mtimes.
func (s *Set) DigestOf(projects []string) string {
	if s == nil || len(s.byProject) == 0 {
		return ""
	}
	names := append([]string(nil), projects...)
	sort.Strings(names)
	h := sha256.New()
	found := false
	prev := ""
	for i, p := range names {
		if i > 0 && p == prev {
			continue
		}
		prev = p
		o := s.byProject[p]
		if o == nil {
			continue
		}
		found = true
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(o.Ops))
		for _, op := range o.Ops {
			op.Why = ""
			// %#v prints maps in key order, so the text is deterministic.
			fmt.Fprintf(h, "%#v\x00", op)
		}
	}
	if !found {
		return ""
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
