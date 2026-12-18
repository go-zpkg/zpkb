package httpretry

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// maxRedirects is net/http's own bound on a redirect chain.
const maxRedirects = 10

// ErrDowngrade is the refusal of a redirect from https to a URL that is not.
var ErrDowngrade = errors.New("redirect from https to a non-https URL refused")

// Client is the HTTP client of every real fetch and version listing. It is
// http.DefaultClient plus RefuseDowngrade: "a GNU mirror must be https" covers
// the URL we were configured with, but ftpmirror.gnu.org answers 302 to a
// third-party mirror, and Go follows a redirect to plain http without a word.
// A listing has no digest, so those bytes would be read unauthenticated.
var Client = &http.Client{CheckRedirect: RefuseDowngrade}

// RefuseDowngrade is a CheckRedirect that stops a redirect whose target is not
// https when the request that was redirected was. It keeps net/http's limit of
// ten redirects, which a custom CheckRedirect replaces.
func RefuseDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	from := via[len(via)-1]
	if strings.EqualFold(from.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("%w: %s -> %s", ErrDowngrade, from.URL.Redacted(), req.URL.Redacted())
	}
	return nil
}
