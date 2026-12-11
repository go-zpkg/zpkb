package main

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Every refusal of a staged rootfs carries a STABLE CODE, so a person (and a CI
// log search) reads the reason without reading Go. The codes, their rule and
// how to fix each are documented in docs/stagecheck.md; TestStageCodesAreDocumented
// asserts the codes emitted here and the codes documented there are the same set,
// in both directions.
//
// One implementation: `zpkb builder` and `zpkb stagecheck` run the same
// stageBuilder and emit the same lines.
const (
	codeClosureUnresolved = "STAGE-CLOSURE-UNRESOLVED"
	codeInstallFailed     = "STAGE-INSTALL-FAILED"
	codeLoaderNameUnknown = "STAGE-LOADER-NAME-UNKNOWN"
	codeLoaderAbsent      = "STAGE-LOADER-ABSENT"
	codeStubTargetAbsent  = "STAGE-STUB-TARGET-ABSENT"
	codeInterpAbsent      = "STAGE-INTERP-ABSENT"
	codeSonameUnresolved  = "STAGE-SONAME-UNRESOLVED"
	codeSeedGlibcUnstaged = "STAGE-SEED-GLIBC-UNSTAGED"
	codeSeedReference     = "STAGE-SEED-REFERENCE"
	codeOriginUnverified  = "STAGE-ORIGIN-UNVERIFIED"
	codeArgUnexpected     = "STAGE-ARGUMENT-UNEXPECTED"
	codeCensusUnreadable  = "STAGE-CENSUS-UNREADABLE"
	codeCensusBound       = "STAGE-CENSUS-BOUND"
)

// stageRules is the one-line rule of each code, printed on every refusal line.
// Keyed by code; the docs page carries the longer why/fix/example.
var stageRules = map[string]string{
	codeClosureUnresolved: "every toolchain root must resolve to a published artifact for the target platform",
	codeInstallFailed:     "every artifact of the closure must unpack completely into the store",
	codeLoaderNameUnknown: "the target architecture must have a known dynamic-loader name",
	codeLoaderAbsent:      "the staged gnu.org/glibc must contain the architecture's dynamic loader",
	codeStubTargetAbsent:  "a /usr/bin stub must exec a file that exists in the rootfs",
	codeInterpAbsent:      "an ELF a stub execs must have its PT_INTERP loader present in the rootfs",
	codeSonameUnresolved:  "every DT_NEEDED soname must resolve on the loader path of the binary that needs it",
	codeSeedGlibcUnstaged: "a rootfs built from a seed pass must hold the exact seed glibc that pass's provenance names",
	codeSeedReference:     "an output must not name a seed prefix in PT_INTERP, RUNPATH, RPATH, a symlink or its text",
	codeOriginUnverified:  "every artifact installed in a seed-pass rootfs must carry a verified seed claim and its installed bytes must be the signed artifact's",
	codeArgUnexpected:     "the command line must be flags only: a word after the flags is never read by the flag parser, so it is refused",
	codeCensusUnreadable:  "every directory and ELF of the staged rootfs must be readable by the soname census, which never skips what it cannot read",
	codeCensusBound:       "the soname census reads at most a bounded number of files and bytes per file; over the bound it refuses",
}

// emittedStageCodes is every code the program can print, sorted. The docs test
// compares it with the documented set.
func emittedStageCodes() []string {
	out := make([]string, 0, len(stageRules))
	for c := range stageRules {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// stageRefusal is one offender.
type stageRefusal struct {
	Code     string
	File     string // the file (or directory) that offends
	Expected string // what the rule wanted to find there
	Detail   string // the human sentence, when the three fields do not say it all
}

// Line is the one-line form: code, file, expected, rule.
func (r stageRefusal) Line() string {
	l := fmt.Sprintf("%s file=%s expected=%s rule=%q", r.Code, field(r.File), field(r.Expected), stageRules[r.Code])
	if r.Detail != "" {
		l += " detail=" + oneLine(r.Detail)
	}
	return l
}

// field quotes a value that holds a space or a quote, so a line splits on spaces.
func field(s string) string {
	if strings.ContainsAny(s, " \t\"\n\r") {
		return strconv.Quote(s)
	}
	return s
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
}

// stageRefusals is an error carrying one line per offender. Header is the
// sentence the program has always printed first.
type stageRefusals struct {
	Header string
	Items  []stageRefusal
}

func (e *stageRefusals) Error() string {
	var b strings.Builder
	b.WriteString(e.Header)
	for _, it := range e.Items {
		b.WriteString("\n")
		b.WriteString(it.Line())
	}
	return b.String()
}

// refuse builds a single-offender refusal.
func refuse(header string, items ...stageRefusal) error {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Code != items[j].Code {
			return items[i].Code < items[j].Code
		}
		return items[i].File < items[j].File
	})
	return &stageRefusals{Header: header, Items: items}
}

// reportStageError prints err the way every refusal reads: the header with the
// "builder:" prefix, then one STAGE-… line per offender, at the start of the line.
func reportStageError(w io.Writer, err error) {
	var r *stageRefusals
	if errors.As(err, &r) {
		fmt.Fprintln(w, "builder:", r.Header)
		for _, it := range r.Items {
			fmt.Fprintln(w, it.Line())
		}
		return
	}
	fmt.Fprintln(w, "builder:", err)
}
