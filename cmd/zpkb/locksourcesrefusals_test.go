package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/pantry"
)

// One pass names EVERY refusal: a refusal of one package does not hide the next,
// so a person pins the signers of all of them from one run and not one per run.
func TestLockSourcesCollectsEveryRefusal(t *testing.T) {
	stubRecipes(t, map[string]*pantry.Recipe{
		"z.org":    {Distributable: "https://ftp.gnu.org/gnu/z/z.tgz"},
		"a.org":    {Distributable: "https://x/a.tgz"},
		"m.org":    {Distributable: "https://x/gone.tgz"},
		"b.org":    {Distributable: "https://ftp.gnu.org/gnu/b/b.tgz"},
		"down.org": {Distributable: []any{"https://down/1.tgz", "https://down/2.tgz"}},
		// Two sources of ONE package both refused: two lines, not one.
		"two.org": {Distributable: "https://ftp.gnu.org/gnu/t/t.tgz",
			Sources: []any{map[string]any{"url": "https://x/extra-gone.tgz", "sha256": hexN("1")}}},
	})
	prev := sourceDownload
	t.Cleanup(func() { sourceDownload = prev })
	var calls []string
	sourceDownload = func(url string) (string, string, error) {
		calls = append(calls, url)
		switch {
		case strings.Contains(url, "/gnu/z/"):
			return "", "", fmt.Errorf("signer: %w", fetch.ErrGNUSignerUnpinned)
		case strings.Contains(url, "/gnu/b/"), strings.Contains(url, "/gnu/t/"):
			return "", "", fmt.Errorf("signature: %w", fetch.ErrGNUSigUnverified)
		}
		return "", "", errors.New("404 " + url)
	}
	pins := []lockedPin{pin("z.org"), pin("a.org"), pin("m.org"), pin("b.org"), pin("down.org"), pin("two.org")}
	lk, err := lockSources(nil, "", "", "linux", "x86-64", pins)
	if err == nil {
		t.Fatal("no error although every source was refused")
	}
	if !errors.Is(err, fetch.ErrGNUSignerUnpinned) || !errors.Is(err, fetch.ErrGNUSigUnverified) {
		t.Errorf("errors.Is lost a refusal code: %v", err)
	}
	// Every source was asked: no refusal ended the pass.
	for _, want := range []string{"https://ftp.gnu.org/gnu/z/z.tgz", "https://x/a.tgz", "https://x/gone.tgz",
		"https://ftp.gnu.org/gnu/b/b.tgz", "https://down/1.tgz", "https://down/2.tgz",
		"https://ftp.gnu.org/gnu/t/t.tgz", "https://x/extra-gone.tgz"} {
		found := false
		for _, c := range calls {
			found = found || c == want
		}
		if !found {
			t.Errorf("%s was never asked; calls = %v", want, calls)
		}
	}
	lines := strings.Split(err.Error(), "\n")
	want := []string{
		"sources: a.org@1.2.3: https://x/a.tgz: 404 https://x/a.tgz",
		"sources: b.org@1.2.3: https://ftp.gnu.org/gnu/b/b.tgz: signature: GNU-SIG-UNVERIFIED",
		"sources: down.org@1.2.3: no mirror answered",
		"sources: m.org@1.2.3: https://x/gone.tgz: 404 https://x/gone.tgz",
		"sources: two.org@1.2.3: https://ftp.gnu.org/gnu/t/t.tgz: signature: GNU-SIG-UNVERIFIED",
		"sources: two.org@1.2.3: https://x/extra-gone.tgz: 404 https://x/extra-gone.tgz",
		"sources: z.org@1.2.3: https://ftp.gnu.org/gnu/z/z.tgz: signer: GNU-SIGNER-UNPINNED",
		"sources: 7 refusal(s); no sidecar and no lock written",
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(want), err)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d = %q, want prefix %q (sorted, one per line, then the count)", i, lines[i], w)
		}
	}
	// What was read before and after the refusals is still in the partial result,
	// but the caller never writes it: see TestLockWritesNothingWhileASourceIsRefused.
	if len(lk.Sources) != 0 {
		t.Errorf("sources recorded for refused pins: %+v", lk.Sources)
	}
}

// A pin whose sources all answer is recorded although others are refused; the
// count is the number of refusals, not of pins.
func TestLockSourcesRecordsWhatAnsweredBesideARefusal(t *testing.T) {
	stubRecipes(t, map[string]*pantry.Recipe{
		"a.org": {Distributable: "https://x/a.tgz"},
		"b.org": {Distributable: "https://x/gone.tgz"},
	})
	stubDownload(t, map[string][]byte{"https://x/a.tgz": []byte("a")})
	lk, err := lockSources(nil, "", "", "linux", "x86-64", []lockedPin{pin("a.org"), pin("b.org")})
	if err == nil || !strings.Contains(err.Error(), "1 refusal(s)") {
		t.Fatalf("err = %v, want one refusal", err)
	}
	if len(lk.Sources) != 1 || lk.Sources[0].Project != "a.org" {
		t.Errorf("sources = %+v, want a.org's", lk.Sources)
	}
}

// A refused source ends the command non-zero and writes NOTHING: neither the
// sidecar nor the lock. A partial file would claim a replayable lock it is not.
func TestLockWritesNothingWhileASourceIsRefused(t *testing.T) {
	p, written := lockbed(t, map[string]string{
		"lib.org":  lockableRecipe,
		"lib2.org": "versions:\n  - 1.2.3\n  - 1.2.4\ndistributable:\n  url: https://y/v{{version}}.tgz\nbuild:\n  script: [make]\n",
		"ok.org":   "versions:\n  - 1.2.3\n  - 1.2.4\ndistributable:\n  url: https://ok/v{{version}}.tgz\nbuild:\n  script: [make]\n",
	})
	stubDownload(t, map[string][]byte{"https://ok/v1.2.4.tgz": []byte("fine")})
	out := t.TempDir() + "/l.lock.hcl"
	var so, se bytes.Buffer
	code := runLock([]string{"--recipe-dir", p, "-sources", "-o", out, "lib.org", "lib2.org", "ok.org"}, &so, &se)
	if code != 1 {
		t.Fatalf("code %d, want 1: %s", code, se.String())
	}
	msg := se.String()
	i, j := strings.Index(msg, "sources: lib.org@"), strings.Index(msg, "sources: lib2.org@")
	if i < 0 || j < 0 || i > j {
		t.Errorf("both refusals must be printed, sorted:\n%s", msg)
	}
	if !strings.Contains(msg, "2 refusal(s)") {
		t.Errorf("no count in:\n%s", msg)
	}
	if len(*written) != 0 {
		t.Errorf("files were written although sources were refused: %v", *written)
	}
}
