package versions

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func okResponse(req *http.Request, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

// refusingDialer plays the FSF network on 2026-12-17: ftp.gnu.org and
// ftpmirror.gnu.org time out; any other host answers with body. It counts the
// dials per host. Listings are fetched sequentially, so no lock is needed.
func refusingDialer(body string) map[string]int {
	dials := map[string]int{}
	httpDo = func(req *http.Request) (*http.Response, error) {
		dials[req.URL.Host]++
		switch req.URL.Host {
		case "ftp.gnu.org", "ftpmirror.gnu.org":
			return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
		}
		return okResponse(req, body), nil
	}
	return dials
}

// With the whole FSF network down, the default chain reaches mirrors.kernel.org,
// and a later listing does not dial the dead FSF hosts again.
func TestGNUListingDefaultChainLeavesTheFSFNetwork(t *testing.T) {
	logbuf := breakerEnv(t)
	osGetenv = func(string) string { return "" }
	dials := refusingDialer("bison-3.8.2.tar.xz")

	body, err := httpGet("https://ftp.gnu.org/gnu/bison/")
	if err != nil || body != "bison-3.8.2.tar.xz" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if dials["mirrors.kernel.org"] != 1 {
		t.Errorf("mirrors.kernel.org dialled %d times, want 1 (%v)", dials["mirrors.kernel.org"], dials)
	}
	if !strings.Contains(logbuf.String(), "mirrors.kernel.org") {
		t.Errorf("the mirror that served is not named: %q", logbuf.String())
	}
	before := dials["ftp.gnu.org"] + dials["ftpmirror.gnu.org"]
	if _, err := httpGet("https://ftp.gnu.org/gnu/sed/"); err != nil {
		t.Fatal(err)
	}
	if after := dials["ftp.gnu.org"] + dials["ftpmirror.gnu.org"]; after != before {
		t.Errorf("later listing dialled the dead FSF hosts %d more times", after-before)
	}
}

// A list in ZPKB_GNU_MIRROR is tried in order, keeping its path prefix.
func TestGNUListingListFormIsTriedInOrder(t *testing.T) {
	breakerEnv(t)
	osGetenv = func(k string) string {
		if k == GNUMirrorEnv {
			return "https://dead.example, https://second.example/pub"
		}
		return ""
	}
	var order []string
	httpDo = func(req *http.Request) (*http.Response, error) {
		order = append(order, req.URL.Host)
		if req.URL.Host == "second.example" {
			if req.URL.Path != "/pub/gnu/m4/" {
				t.Errorf("path %q, want /pub/gnu/m4/", req.URL.Path)
			}
			return okResponse(req, "ok"), nil
		}
		return nil, &net.OpError{Op: "dial", Err: timeoutErr{}}
	}
	if _, err := httpGet("https://ftp.gnu.org/gnu/m4/"); err != nil {
		t.Fatal(err)
	}
	seenDead := false
	for _, h := range order {
		if h == "dead.example" {
			seenDead = true
		}
		if h == "second.example" && !seenDead {
			t.Errorf("second mirror asked before the first: %v", order)
		}
	}
	if order[len(order)-1] != "second.example" {
		t.Errorf("order=%v, want the second mirror last", order)
	}
}

// off keeps the original failure and asks no mirror.
func TestGNUListingOffAsksNoMirror(t *testing.T) {
	breakerEnv(t)
	osGetenv = func(k string) string {
		if k == GNUMirrorEnv {
			return "off"
		}
		return ""
	}
	dials := refusingDialer("x")
	if _, err := httpGet("https://ftp.gnu.org/gnu/m4/"); err == nil {
		t.Fatal("listing succeeded with every FSF host down and the chain off")
	}
	if dials["mirrors.kernel.org"] != 0 || dials["ftpmirror.gnu.org"] != 0 {
		t.Errorf("a mirror was asked with the chain off: %v", dials)
	}
}
