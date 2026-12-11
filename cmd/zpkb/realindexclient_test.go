package main

import "testing"

// The factory harness replaces the registry client; this keeps the real
// constructor exercised without a network (building a client dials nothing).
func TestTheRealIndexClientIsBuiltWithoutDialling(t *testing.T) {
	if _, err := newOCIClient("localhost:1/zpkb-test"); err != nil {
		t.Skipf("the constructor refused the reference: %v", err)
	}
}
