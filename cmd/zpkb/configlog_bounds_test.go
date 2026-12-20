package main

import (
	"reflect"
	"strings"
	"testing"
)

// A path that cannot be made relative to its root is refused with the error
// filepath.Rel gives, not by whatever the open says afterwards.
func TestReadLogTailInRefusesAPathItCannotMakeRelative(t *testing.T) {
	_, _, err := readLogTailIn(t.TempDir(), "relative/config.log", 100)
	if err == nil || !strings.Contains(err.Error(), "Rel:") {
		t.Fatalf("err = %v, want filepath.Rel's refusal", err)
	}
}

// Inside both bounds the section is returned whole, whatever the position of
// the error line; one line or one byte over either bound it is cut.
func TestCutSectionKeepsASectionInsideBothBounds(t *testing.T) {
	sel := []string{"aaa", "bbb", "ccc", "ddd"} // 4 lines, 16 bytes
	cases := []struct {
		name         string
		maxLines     int
		maxBytes     int
		wantUnchaged bool
	}{
		{"lines exactly at the bound", 4, 0, true},
		{"bytes exactly at the bound", 0, 16, true},
		{"both exactly at their bounds", 4, 16, true},
		{"one line over", 3, 0, false},
		{"one byte over", 0, 15, false},
		{"lines fit, bytes over", 4, 15, false},
		{"bytes fit, lines over", 3, 16, false},
	}
	for _, c := range cases {
		got := cutSection(sel, 0, c.maxLines, c.maxBytes)
		if same := reflect.DeepEqual(got, sel); same != c.wantUnchaged {
			t.Errorf("%s: unchanged = %v, want %v (got %q)", c.name, same, c.wantUnchaged, got)
		}
	}
}
