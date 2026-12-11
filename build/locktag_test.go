package build

import (
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/target"
)

// failingResolve is the seam that must NOT be reached: an exact pin the lock
// holds with a tag is not listed upstream again.
func failingResolve(t *testing.T) func(any, string) (string, string, error) {
	return func(any, string) (string, string, error) {
		t.Helper()
		t.Error("ResolveVersion was called: the run reached for the network")
		return "", "", nil
	}
}

func tagRecipe(strip string) func() map[string]any {
	return func() map[string]any {
		return map[string]any{"github": "acme/tool", "strip": strip}
	}
}

func TestAnExactPinWithALockTagDoesNotListTheUpstream(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.ResolveVersion = failingResolve(t)
	r.LockTags = map[string]LockedTag{"acme.org/tool": {Version: "1.2.3", Tag: "tool-1.2.3"}}
	rec := okRecipe()
	rec.Versions = tagRecipe("/^tool-/")()
	p, err := r.Plan(rec, "acme.org/tool", "=1.2.3", tgt)
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "1.2.3" || p.Tag != "tool-1.2.3" {
		t.Errorf("plan = %q / %q, want 1.2.3 / tool-1.2.3", p.Version, p.Tag)
	}
}

func TestALockTagThatDoesNotDeriveToTheVersionIsRefused(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.ResolveVersion = failingResolve(t)
	// The tag names 9.9.9; the pin says 1.2.3.
	r.LockTags = map[string]LockedTag{"acme.org/tool": {Version: "1.2.3", Tag: "tool-9.9.9"}}
	rec := okRecipe()
	rec.Versions = tagRecipe("/^tool-/")()
	_, err := r.Plan(rec, "acme.org/tool", "=1.2.3", tgt)
	if err == nil || !strings.HasPrefix(err.Error(), RefusalLockTagMismatch+": ") {
		t.Fatalf("err = %v, want a %s refusal", err, RefusalLockTagMismatch)
	}
	if RefusalLockTagMismatch != "LOCK-TAG-MISMATCH" {
		t.Errorf("the documented code changed: %q", RefusalLockTagMismatch)
	}
	if !strings.Contains(err.Error(), "acme.org/tool") || !strings.Contains(err.Error(), "tool-9.9.9") {
		t.Errorf("the refusal does not name the project and the tag: %v", err)
	}
	// The factory's pre-flight says it with TagMismatch: same text as Plan's.
	if want := TagMismatch("acme.org/tool", "1.2.3", "tool-9.9.9"); err.Error() != want.Error() {
		t.Errorf("Plan says %q, TagMismatch says %q", err, want)
	}
}

// A strip rule that cannot be compiled leaves the tag unverifiable: refused with
// the same code, naming the project, and the upstream is not listed.
func TestALockTagCheckedAgainstAnInvalidStripRuleIsRefused(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	r.ResolveVersion = failingResolve(t)
	r.LockTags = map[string]LockedTag{"acme.org/tool": {Version: "1.2.3", Tag: "tool-1.2.3"}}
	rec := okRecipe()
	rec.Versions = tagRecipe("/(/")()
	_, err := r.Plan(rec, "acme.org/tool", "=1.2.3", tgt)
	if err == nil || !strings.HasPrefix(err.Error(), RefusalLockTagMismatch+": acme.org/tool: ") {
		t.Fatalf("err = %v, want a %s refusal naming the project", err, RefusalLockTagMismatch)
	}
}

func TestAnExactPinWithoutATagIsRefusedWhenRegistryOnly(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	for name, lt := range map[string]map[string]LockedTag{
		"no lock":          nil,
		"a lock, no tag":   {"acme.org/tool": {Version: "1.2.3"}},
		"a tag, other ver": {"acme.org/tool": {Version: "1.2.2", Tag: "tool-1.2.2"}},
	} {
		r := okRunner("acme.org/tool", tgt)
		r.ResolveVersion = failingResolve(t)
		r.RequireLockTag = true
		r.LockTags = lt
		_, err := r.Plan(okRecipe(), "acme.org/tool", "=1.2.3", tgt)
		if err == nil || !strings.HasPrefix(err.Error(), RefusalPinWithoutTag+": ") || !strings.Contains(err.Error(), "acme.org/tool") {
			t.Errorf("%s: err = %v, want a %s refusal naming the project", name, err, RefusalPinWithoutTag)
		}
	}
	if RefusalPinWithoutTag != "PASS2-PIN-WITHOUT-TAG" {
		t.Errorf("the documented code changed: %q", RefusalPinWithoutTag)
	}
}

// Outside a registry-only run nothing changes: no tag means a listing, and a
// range is never an exact pin.
func TestWithoutRegistryOnlyAPinWithoutATagStillResolves(t *testing.T) {
	tenv(t)
	tgt := target.Target{Platform: "linux", Arch: "x86-64"}
	r := okRunner("acme.org/tool", tgt)
	called := 0
	r.ResolveVersion = func(any, string) (string, string, error) { called++; return "1.2.3", "v1.2.3", nil }
	if _, err := r.Plan(okRecipe(), "acme.org/tool", "=1.2.3", tgt); err != nil {
		t.Fatal(err)
	}
	r.RequireLockTag = true
	if _, err := r.Plan(okRecipe(), "acme.org/tool", "^1", tgt); err != nil {
		t.Fatalf("a range was refused as a pin without a tag: %v", err)
	}
	if called != 2 {
		t.Errorf("ResolveVersion called %d times, want 2", called)
	}
}
