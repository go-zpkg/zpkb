package hcl

import (
	"fmt"
	"sort"
	"strings"

	hcllib "github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/go-zpkg/artifact"
)

// DuplicateKeys returns an error naming every object-constructor expression of
// a package.hcl that states one key twice.
//
// ⛔ AN HCL OBJECT CONSTRUCTOR KEEPS THE LAST VALUE OF A REPEATED KEY AND SAYS
// NOTHING. hclsyntax/spec.md makes a repeated attribute an error only for an
// object `for` expression ("it is an error if two input elements produce the
// same result from the attribute name expression"); for `{ k = 1, k = 2 }` the
// reference implementation (ObjectConsExpr.Value, `vals[keyStr] = val`) just
// overwrites. In go-zpkg/recipes#433 `distributable.sha256` held "1.27.5"
// twice: lint and CI stayed green, and had the two digests differed, a pin
// would have been overridden unseen. The items are read from the syntax tree
// (ObjectConsExpr.Items) BEFORE evaluation, because after it the first value
// no longer exists.
//
// Only keys that are constant are compared (a bare identifier or a literal
// string, which is every key a recipe writes); a key computed from a variable
// cannot be known here and is left alone.
func DuplicateKeys(src []byte, filename string) error {
	f, diags := hclsyntax.ParseConfig(src, filename, hcllib.InitialPos)
	if diags.HasErrors() {
		// The parse error belongs to the reader that is about to run; this
		// check says nothing about a file it cannot read.
		return nil
	}
	var dups []string
	_ = hclsyntax.VisitAll(f.Body.(*hclsyntax.Body), func(n hclsyntax.Node) hcllib.Diagnostics {
		obj, ok := n.(*hclsyntax.ObjectConsExpr)
		if !ok {
			return nil
		}
		dups = append(dups, repeatedKeys(obj, filename)...)
		return nil
	})
	if len(dups) == 0 {
		return nil
	}
	sort.Strings(dups)
	return fmt.Errorf("%s: an object states a key more than once, and HCL keeps only the last value: %s",
		filename, strings.Join(dups, "; "))
}

// repeatedKeys lists the constant keys one object states more than once.
func repeatedKeys(obj *hclsyntax.ObjectConsExpr, filename string) []string {
	var out []string
	seen := map[string]hcllib.Range{}
	for _, it := range obj.Items {
		k, ok := constantKey(it.KeyExpr)
		if !ok {
			continue
		}
		if first, dup := seen[k]; dup {
			out = append(out, fmt.Sprintf("%q at %s:%d (first at line %d)",
				k, filename, it.KeyExpr.Range().Start.Line, first.Start.Line))
			continue
		}
		seen[k] = it.KeyExpr.Range()
	}
	return out
}

// constantKey reads the key of an object item when it needs no variable.
func constantKey(e hclsyntax.Expression) (string, bool) {
	v, diags := e.Value(nil)
	// HCL turns every object key into a string (ObjectConsExpr.Value converts
	// with convert.Convert(key, cty.String)), so `1` and "1", or 1.27 and
	// "1.27", are ONE key. Compare after the same conversion.
	s, err := convert.Convert(v, cty.String)
	if diags.HasErrors() || err != nil || !s.IsKnown() || s.IsNull() {
		return "", false
	}
	return s.AsString(), true
}

// ToYAML is artifact.HCLToYAML behind the duplicate-key refusal: every reader
// of a recipe goes through it, so lint, load and the overrides check agree.
func ToYAML(src []byte, filename string) ([]byte, error) {
	if err := DuplicateKeys(src, filename); err != nil {
		return nil, err
	}
	return artifact.HCLToYAML(src, filename)
}
