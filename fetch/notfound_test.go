package fetch

import (
	"errors"
	"net/http"
	"testing"
)

// A 404 or 410 means the URL names nothing, and says so with ErrNotFound; any
// other refusal status (403, 500) must not claim that.
func TestDownloadReportsNotFoundOnly404And410(t *testing.T) {
	for _, tc := range []struct {
		code     int
		status   string
		notFound bool
	}{
		{404, "404 Not Found", true},
		{410, "410 Gone", true},
		{403, "403 Forbidden", false},
		{400, "400 Bad Request", false},
	} {
		func() {
			defer restoreHTTPGet(httpGet)
			httpGet = func(string) (*http.Response, error) {
				return &http.Response{StatusCode: tc.code, Status: tc.status, Body: http.NoBody}, nil
			}
			_, err := download("https://example.invalid/x.tar.gz")
			if err == nil {
				t.Fatalf("%d: expected a failure", tc.code)
			}
			if got := errors.Is(err, ErrNotFound); got != tc.notFound {
				t.Errorf("%d: errors.Is(ErrNotFound)=%v, want %v (%v)", tc.code, got, tc.notFound, err)
			}
		}()
	}
}
