package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetailSurvivesAnInternalPanic(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "a/config.log", "configure:1: checking x\nconfigure:2: error: boom\n", epoch0)
	l := tlim()
	l.MaxFiles = -1 // slicing found[:-1] panics: the recover must answer instead
	got := configLogDetail(root, l)
	if !strings.Contains(got, "NOT READABLE (internal error") {
		t.Fatalf("no notice of the internal error:\n%s", got)
	}
}

func TestFindRootThroughAFileIsAnError(t *testing.T) {
	root := t.TempDir()
	f := writeLog(t, root, "plain", "x", epoch0)
	found, _, err := findConfigLogs(filepath.Join(f, "sub"), tlim())
	if err == nil || len(found) != 0 {
		t.Fatalf("found=%v err=%v: a path through a file is not 'no tree'", found, err)
	}
}

func TestDescribeKeepsAPathItCannotMakeRelative(t *testing.T) {
	root := t.TempDir()
	p := writeLog(t, root, "config.log", "configure:1: checking x\nconfigure:2: error: boom\n", epoch0)
	// a relative root against an absolute path: filepath.Rel refuses
	got := describeConfigLog("relative-root", configLogFile{path: p, mod: epoch0}, tlim())
	if !strings.Contains(got, p) || !strings.Contains(got, "error: boom") {
		t.Fatalf("the absolute path was not used:\n%s", got)
	}
}

func TestDescribeAnEmptyFile(t *testing.T) {
	root := t.TempDir()
	p := writeLog(t, root, "config.log", "", epoch0)
	got := describeConfigLog(root, configLogFile{path: p, mod: epoch0}, tlim())
	if !strings.Contains(got, "nothing to show") {
		t.Fatalf("an empty file was not named as such:\n%s", got)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

func TestExtractWithTwoLinesAllowed(t *testing.T) {
	l := tlim()
	l.MaxLines = 2
	data := []byte("configure:1: checking x\nmiddle\nmore\nconfigure:9: error: verdict\n")
	got, _ := extractConfigLogFailure(data, l)
	if !strings.Contains(got, "lines omitted") || !strings.HasSuffix(got, "error: verdict\n") {
		t.Fatalf("MaxLines=2:\n%s", got)
	}
}
