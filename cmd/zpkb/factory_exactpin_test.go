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
	for _, in := range []string{"", "=", "1.2.3", "^3", "~3.1", ">=2", "=1.2.*", "=1 =2", "=>1", "=1.0,<2", "=v1", "=1|2", "=1.x", "=1.X.3"} {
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

// A global --versions "=X" is not a per-project pin, so --pin-to-dependents
// still holds it to its dependents: the shortcut must not accept what the
// listing path refused (reviewer probe on #596).
func TestExactPinStillHeldByPinToDependents(t *testing.T) {
	noListing(t)
	f := &factory{want: "=2.0", pinToDependents: true,
		demands: map[string][]string{"x.org/y": {"^3"}}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	_, err := f.versionsFor(&pantry.Recipe{}, "x.org/y", true, 0)
	if err == nil || err.Error() != "no version satisfies every dependent: ^3 (1 candidate(s))" {
		t.Fatalf("err = %v", err)
	}
	// A per-project pin is explicit and wins, as on main.
	f = &factory{wantPer: map[string]string{"x.org/y": "=2.0"}, pinToDependents: true,
		demands: map[string][]string{"x.org/y": {"^3"}}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	if got, err := f.versionsFor(&pantry.Recipe{}, "x.org/y", true, 0); err != nil || !reflect.DeepEqual(got, []string{"2.0"}) {
		t.Fatalf("per-project pin: %v, %v", got, err)
	}
	// A dependent the pin satisfies is accepted.
	f = &factory{want: "=3.1", pinToDependents: true,
		demands: map[string][]string{"x.org/y": {"^3"}}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	if got, err := f.versionsFor(&pantry.Recipe{}, "x.org/y", true, 0); err != nil || !reflect.DeepEqual(got, []string{"3.1"}) {
		t.Fatalf("satisfied: %v, %v", got, err)
	}
}

// --versions "=1.x" is a wildcard, not a pin: it lists the upstream.
func TestWildcardVersionsFlagIsNotAnExactPin(t *testing.T) {
	listed := 0
	old := factoryList
	factoryList = func(any) ([]versions.VersionTag, error) {
		listed++
		return []versions.VersionTag{{Version: "1.5"}, {Version: "2.0"}}, nil
	}
	t.Cleanup(func() { factoryList = old })
	f := &factory{want: "=1.x", stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	_, _ = f.versionsFor(&pantry.Recipe{}, "p", true, 0)
	if listed != 1 {
		t.Fatalf("listed %d times, want 1: =1.x was treated as an exact pin", listed)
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
