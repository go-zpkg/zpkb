package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// The default seam of the tests: completion returns the closure the stubbed
// resolution gives, so a test that poses no completion sees the pre-completion
// behaviour and never reaches a registry.
func init() { completeClosureFor = identityCompletion }

func identityCompletion(roots map[string]string, _, osn, arch string) ([]artifact.Resolved, error) {
	return resolveClosureFor(roots, osn, arch)
}

const libcxxProject = "libcxx.llvm.org"

// ⛔ A BUILDER CLOSURE IS COMPLETED THE WAY A CONSUMER'S IS. Seed pass 1z
// published clang, ncurses++ and libasprintf NEEDing libc++.so.1 with no
// declared provider; the next pass resolves its builder closure from the recipes
// alone (resolveClosureFor), so libcxx.llvm.org never entered it and
// `--require-sonames` stopped before compiling. A consumer's install completes
// the closure with artifact.CompleteClosureFor, whose implicit roots add
// libcxx.llvm.org when a staged ELF NEEDs libc++.so.1.
//
// The seam stands for that completion: it reads the staged ELF and, like the
// real one, installs libcxx.llvm.org. The test fails without the call.
func TestStageBuilderCompletesTheClosureLikeAConsumer(t *testing.T) {
	t.Cleanup(func() { completeClosureFor = identityCompletion })
	calls := fakeStage(t)
	prevInstall := installFor
	installFor = func(r artifact.Resolved, zpkgDir, osn, arch string) (bool, error) {
		ok, err := prevInstall(r, zpkgDir, osn, arch)
		if err != nil {
			return ok, err
		}
		switch r.Project {
		case "gnu.org/bash":
			writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/bash/v5.3/bin/clang"), "libc++.so.1")
		case artifact.GlibcProject:
			// The one directory every process searches (loaderBase).
			if err := os.WriteFile(filepath.Join(zpkgDir, r.Project, "v"+r.Version.Raw, "lib", "glibc-2.44", "libc.so.6"), []byte("x"), 0o644); err != nil {
				return false, err
			}
		case libcxxProject:
			p := filepath.Join(zpkgDir, libcxxProject, "v19.1.0-hx", "lib", "libc++.so.1")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return false, err
			}
			writeELFNeeded(t, p)
		}
		return ok, nil
	}
	var completedWith string
	completeClosureFor = func(roots map[string]string, dir, osn, arch string) ([]artifact.Resolved, error) {
		completedWith = osn + "/" + arch
		clo, err := resolveClosureFor(roots, osn, arch)
		if err != nil {
			return nil, err
		}
		cxx := artifact.Resolved{Project: libcxxProject, Version: artifact.ParseVer("19.1.0")}
		if _, err := installFor(cxx, dir, osn, arch); err != nil {
			return nil, err
		}
		return append(clo, cxx), nil
	}

	o := stageOpts(t.TempDir())
	o.RequireSonames = true
	o.Carry = true // a seed: staged libraries are linked onto the loader path
	var logged []string
	o.Log = func(s string) { logged = append(logged, s) }
	if err := stageBuilder(o); err != nil {
		t.Fatalf("the completed closure must satisfy --require-sonames: %v", err)
	}
	if completedWith == "" {
		t.Fatal("the closure was never completed")
	}
	if completedWith != calls.resolvedFor {
		t.Errorf("completed for %q, resolved for %q: the target's platform must be the same", completedWith, calls.resolvedFor)
	}
	var stubbed []string
	for _, r := range calls.stubbed {
		stubbed = append(stubbed, r.Project)
	}
	if !strings.Contains(strings.Join(stubbed, " "), libcxxProject) {
		t.Errorf("the stubs were made from the uncompleted closure: %v", stubbed)
	}
}

// A completion that fails is a refusal with the closure code, not a silent
// fall-back to the recipes' closure.
func TestStageBuilderRefusesWhenTheClosureCannotBeCompleted(t *testing.T) {
	t.Cleanup(func() { completeClosureFor = identityCompletion })
	fakeStage(t)
	completeClosureFor = func(map[string]string, string, string, string) ([]artifact.Resolved, error) {
		return nil, errors.New("no libcxx for this platform")
	}
	err := stageBuilder(stageOpts(t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "complete closure") || !strings.Contains(err.Error(), "no libcxx") {
		t.Fatalf("a failed completion was not refused: %v", err)
	}
}
