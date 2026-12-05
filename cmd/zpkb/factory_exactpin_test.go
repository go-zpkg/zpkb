package main

import (
	"bytes"
	"errors"
	"reflect"
	"testing"

	"github.com/go-zpkg/zpkb/pantry"
	"github.com/go-zpkg/zpkb/versions"
)

// noListing makes any upstream listing fail the test: an exact pin must never
// reach the network.
func noListing(t *testing.T) {
	t.Helper()
	oldL, oldR := factoryList, factoryResolve
	factoryList = func(any) ([]versions.VersionTag, error) {
		t.Error("factoryList called for an exact pin")
		return nil, errors.New("listing touched")
	}
	factoryResolve = func(any, string) (string, string, error) {
		t.Error("factoryResolve called for an exact pin")
		return "", "", errors.New("resolve touched")
	}
	t.Cleanup(func() { factoryList, factoryResolve = oldL, oldR })
}

func TestExactPin(t *testing.T) {
	for in, want := range map[string]string{"=1.2.3": "1.2.3", " =3.14.7 ": "3.14.7", "=2024.01": "2024.01", "=1.0-rc1": "1.0-rc1"} {
		if got, ok := exactPin(in); !ok || got != want {
			t.Errorf("exactPin(%q) = %q,%v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "=", "1.2.3", "^3", "~3.1", ">=2", "=1.2.*", "=1 =2", "=>1", "=1.0,<2", "=v1", "=1|2"} {
		if got, ok := exactPin(in); ok {
			t.Errorf("exactPin(%q) = %q; want not exact", in, got)
		}
	}
}

func TestVersionsForExactPinDoesNotList(t *testing.T) {
	noListing(t)
	var out bytes.Buffer
	f := &factory{wantPer: map[string]string{"gnu.org/m4": "=1.4.19"}, stdout: &out, stderr: &out}
	got, err := f.versionsFor(&pantry.Recipe{}, "gnu.org/m4", true, 0)
	if err != nil || !reflect.DeepEqual(got, []string{"1.4.19"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	// --versions "=X" with no per-project word is the same pin.
	f = &factory{want: "=2.0", stdout: &out, stderr: &out}
	if got, err = f.versionsFor(&pantry.Recipe{}, "x.org/y", true, 0); err != nil || !reflect.DeepEqual(got, []string{"2.0"}) {
		t.Fatalf("--versions pin: got %v, %v", got, err)
	}
}

func TestNewestSatisfyingExactDemandDoesNotList(t *testing.T) {
	noListing(t)
	f := &factory{demands: map[string][]string{"a.org/b": {"=2.5.1", "^2"}}, stdout: &bytes.Buffer{}}
	got, err := f.versionsFor(&pantry.Recipe{}, "a.org/b", false, 0)
	if err != nil || !reflect.DeepEqual(got, []string{"2.5.1"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestExactDemandThatContradictsAnotherStillLists(t *testing.T) {
	listed := 0
	old := factoryList
	factoryList = func(any) ([]versions.VersionTag, error) {
		listed++
		return []versions.VersionTag{{Version: "3.0"}, {Version: "2.5.1"}}, nil
	}
	t.Cleanup(func() { factoryList = old })
	f := &factory{demands: map[string][]string{"a.org/b": {"=2.5.1", "^3"}}, stdout: &bytes.Buffer{}}
	if _, err := f.versionsFor(&pantry.Recipe{}, "a.org/b", false, 0); err == nil {
		t.Fatal("want the unsatisfiable-demands error")
	}
	if listed != 1 {
		t.Fatalf("listed %d times, want 1", listed)
	}
}

func TestNonExactConstraintStillLists(t *testing.T) {
	listed := 0
	old := factoryList
	factoryList = func(any) ([]versions.VersionTag, error) {
		listed++
		return []versions.VersionTag{{Version: "3.1"}, {Version: "2.0"}}, nil
	}
	t.Cleanup(func() { factoryList = old })
	for _, w := range []string{"^2", "2.0", ">=2", ""} {
		listed = 0
		f := &factory{wantPer: map[string]string{"p": w}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
		if _, err := f.versionsFor(&pantry.Recipe{}, "p", true, 0); err != nil {
			t.Fatalf("%q: %v", w, err)
		}
		if listed != 1 {
			t.Errorf("%q: listed %d times, want 1", w, listed)
		}
	}
}
