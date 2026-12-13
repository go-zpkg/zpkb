package logical

import (
	"strings"
	"testing"
)

// An override file is read through the shared HCL reader, so a key it states
// twice (HCL keeps the last value, silently) must be refused here too — by
// assertion on the message, so reverting parse.go to the bare artifact reader
// is a red test.
func TestParseRefusesARepeatedKey(t *testing.T) {
	src := `project = "x.org"
why     = "w"
edits   = [{ path = "provides", set = ["bin/x"], path = "other" }]
`
	_, err := Parse([]byte(src), "x.hcl")
	if err == nil {
		t.Fatal("an override stating `path` twice in one edit must be refused")
	}
	if !strings.Contains(err.Error(), "more than once") || !strings.Contains(err.Error(), `"path"`) {
		t.Errorf("err = %v, want the repeated key named", err)
	}
}
