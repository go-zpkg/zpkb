package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-zpkg/artifact"
)

// stageWithUnresolvedSoname poses the pass-1f seed: a staged tool (grep) whose
// DT_NEEDED names a library (libpcre2-8.so.0) that no staged artifact provides.
func stageWithUnresolvedSoname(t *testing.T) {
	t.Helper()
	fakeStage(t)
	prev := installFor
	installFor = func(r artifact.Resolved, zpkgDir, osn, arch string) (bool, error) {
		ok, err := prev(r, zpkgDir, osn, arch)
		if err != nil || r.Project != "gnu.org/bash" {
			return ok, err
		}
		writeELFNeeded(t, filepath.Join(zpkgDir, "gnu.org/grep/v3.12.0/bin/grep"), "libpcre2-8.so.0")
		return ok, nil
	}
}

// The seed's runtime closure must be complete BEFORE a build runs its tools:
// with --require-sonames an unresolved DT_NEEDED is a refusal that names the
// library and the tool, not an exit 127 hours into pass 1.
func TestStageBuilderRequireSonamesRefusesAnIncompleteClosure(t *testing.T) {
	stageWithUnresolvedSoname(t)
	var logged []string
	o := stageOpts(t.TempDir())
	o.RequireSonames = true
	o.Log = func(s string) { logged = append(logged, s) }

	err := stageBuilder(o)
	if err == nil || !strings.Contains(err.Error(), "--require-sonames: 1 soname(s)") {
		t.Fatalf("an unresolved soname was not refused: %v", err)
	}
	if got := strings.Join(logged, "\n"); !strings.Contains(got, "libpcre2-8.so.0 <- gnu.org/grep/v3.12.0/bin/grep") {
		t.Errorf("the refusal does not name the library and its asker:\n%s", got)
	}
}

// Without the flag the census stays advisory: the same tree stages.
func TestStageBuilderReportsButStagesWithoutRequireSonames(t *testing.T) {
	stageWithUnresolvedSoname(t)
	if err := stageBuilder(stageOpts(t.TempDir())); err != nil {
		t.Fatalf("the report must stay non-fatal by default: %v", err)
	}
}

// A closed closure passes the flag.
func TestStageBuilderRequireSonamesPassesACompleteClosure(t *testing.T) {
	fakeStage(t)
	o := stageOpts(t.TempDir())
	o.RequireSonames = true
	if err := stageBuilder(o); err != nil {
		t.Fatal(err)
	}
}

func TestAuditStagedSonamesCountCountsDistinctNames(t *testing.T) {
	dir := t.TempDir()
	writeELFNeeded(t, filepath.Join(dir, "a/v1/bin/a"), "libx.so.1", "liby.so.2")
	writeELFNeeded(t, filepath.Join(dir, "b/v1/bin/b"), "libx.so.1")
	if _, n := auditStagedSonamesCount(dir); n != 2 {
		t.Fatalf("got %d missing, want 2 distinct", n)
	}
}

// The flag is wired through the command line.
func TestBuilderCommandKnowsRequireSonames(t *testing.T) {
	var out, errb strings.Builder
	if code := runBuilder([]string{"--seed-ledger", "x", "--require-sonames"}, &out, &errb); code != 2 {
		t.Fatalf("code %d, stderr %q", code, errb.String())
	}
	if strings.Contains(errb.String(), "flag provided but not defined") {
		t.Fatalf("--require-sonames is not a flag: %s", errb.String())
	}
}
