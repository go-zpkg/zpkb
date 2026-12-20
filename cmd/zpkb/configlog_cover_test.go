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
	if !strings.Contains(got, p) || !strings.Contains(got, "NOT READABLE") {
		t.Fatalf("the absolute path was not used, or the failure not said:\n%s", got)
	}
}

// the root that is gone: os.OpenRoot fails, and the file is reported unread
func TestDescribeARootThatIsGone(t *testing.T) {
	root := filepath.Join(t.TempDir(), "gone")
	got := describeConfigLog(root, configLogFile{path: filepath.Join(root, "config.log"), mod: epoch0}, tlim())
	if !strings.Contains(got, "NOT READABLE") {
		t.Fatalf("got:\n%s", got)
	}
}

// readLogTail reads a file by its own directory: what a test without a tree
// needs.
func readLogTail(p string, max int64) ([]byte, bool, error) {
	return readLogTailIn(filepath.Dir(p), p, max)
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

// no error line and a bound smaller than the usual three-line tail: the tail
// shrinks with it, and the bound holds
func TestExtractNoErrorLineTinyBound(t *testing.T) {
	l := tlim()
	l.MaxLines = 2
	got, _ := extractConfigLogFailure([]byte("configure:1: checking x\nmiddle\nlast words\n"), l)
	if strings.Count(got, "\n") > 2 || !strings.HasSuffix(got, "last words\n") {
		t.Fatalf("MaxLines=2, no error line:\n%s", got)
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
