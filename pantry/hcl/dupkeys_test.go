package hcl

import (
	"strings"
	"testing"
)

// ⛔ go-zpkg/recipes#433: `distributable.sha256` held "1.27.5" twice, HCL kept
// the last, and lint stayed green. A repeated key in ANY object is refused, by
// every reader of a recipe.
func TestDuplicateObjectKeyIsRefused(t *testing.T) {
	for name, src := range map[string]string{
		"sha256 map": `distributable {
  url    = "https://example.org/x-{{version}}.tar.gz"
  sha256 = {
    "1.27.5" = "aa"
    "1.27.4" = "bb"
    "1.27.5" = "aa"
  }
}
`,
		"identifier keys": "provides = [\"bin/x\"]\nbuild {\n  env = { A = \"1\", A = \"2\" }\n}\n",
		"nested object":   "build {\n  env = { OUTER = { k = 1, k = 2 } }\n}\n",
		"in a list":       "x = [{ a = 1, a = 2 }]\n",
		// HCL converts a number key to a string: these are repeats too.
		"numeric key twice":      "x = { 1 = \"a\", 1 = \"b\" }\n",
		"number and its string":  "x = { 1.27 = \"a\", \"1.27\" = \"b\" }\n",
		"integer and its string": "x = { 1 = \"a\", \"1\" = \"b\" }\n",
	} {
		src := []byte(src)
		err := DuplicateKeys(src, "package.hcl")
		if err == nil {
			t.Errorf("%s: DuplicateKeys accepted a repeated key", name)
			continue
		}
		if !strings.Contains(err.Error(), "more than once") || !strings.Contains(err.Error(), "package.hcl") {
			t.Errorf("%s: error %q names neither the problem nor the file", name, err)
		}
		if _, err := ToYAML(src, "package.hcl"); err == nil {
			t.Errorf("%s: ToYAML read a file with a repeated key", name)
		}
		if _, err := ToMap(src, "package.hcl"); err == nil {
			t.Errorf("%s: ToMap read a file with a repeated key", name)
		}
		if _, _, err := ParseWithDoc(src, "package.hcl"); err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Errorf("%s: ParseWithDoc err = %v, want the duplicate-key refusal", name, err)
		}
	}
}

func TestDuplicateKeyErrorNamesKeyAndLines(t *testing.T) {
	src := "sha256 = {\n  \"1.27.5\" = \"aa\"\n  \"1.27.5\" = \"bb\"\n}\n"
	err := DuplicateKeys([]byte(src), "p.hcl")
	if err == nil || !strings.Contains(err.Error(), `"1.27.5" at p.hcl:3 (first at line 2)`) {
		t.Errorf("err = %v", err)
	}
}

// A file that does not parse is the reader's to refuse: DuplicateKeys says
// nothing about it, even when a repeat sits in the part that did parse.
func TestDuplicateKeysLeavesAParseErrorToTheReader(t *testing.T) {
	src := []byte("a = { k = 1, k = 2 }\nb = {{{\n")
	if err := DuplicateKeys(src, "p.hcl"); err != nil {
		t.Errorf("DuplicateKeys = %v, want nil for a file that does not parse", err)
	}
	if _, err := ToMap(src, "p.hcl"); err == nil || strings.Contains(err.Error(), "more than once") {
		t.Errorf("ToMap err = %v, want the reader's own parse error", err)
	}
}

// Distinct keys, a key repeated in two DIFFERENT objects, a computed key and a
// file that does not parse are all left to the reader.
func TestDistinctObjectKeysAreAccepted(t *testing.T) {
	for name, src := range map[string]string{
		"distinct":      "sha256 = { \"1\" = \"a\", \"2\" = \"b\" }\n",
		"two objects":   "a = { k = 1 }\nb = { k = 2 }\n",
		"computed key":  "a = { (var.x) = 1, (var.x) = 2 }\n",
		"unparseable":   "a = {{{\n",
		"empty object":  "a = {}\n",
		"tuple repeats": "a = [\"x\", \"x\"]\n",
	} {
		if err := DuplicateKeys([]byte(src), "p.hcl"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
