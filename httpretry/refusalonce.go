package httpretry

import "sync"

var refusalsSeen sync.Map

// NewGNUMirrorRefusals is GNUMirrorRefusals without the messages already
// returned in this process: a refused entry is a property of the configuration,
// said once, not on every fallback of a seed pass that makes thousands.
func NewGNUMirrorRefusals(getenv func(string) string) []string {
	var out []string
	for _, r := range GNUMirrorRefusals(getenv) {
		if _, dup := refusalsSeen.LoadOrStore(r, struct{}{}); !dup {
			out = append(out, r)
		}
	}
	return out
}

// ForgetGNUMirrorRefusals makes NewGNUMirrorRefusals say everything again; for
// tests that assert on the message.
func ForgetGNUMirrorRefusals() {
	refusalsSeen.Clear()
}
