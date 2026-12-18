package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/go-zpkg/zpkb/fetch"
)

// A poisoned tag, driven by the REAL puller against a registry that answers
// the tag of digest A with the manifest pushed for digest B. artifact's
// PullSource refuses it with a plain error (it has no typed one), and the
// reader must classify THAT error as a digest mismatch: not an outage that
// turns the store off and falls back to upstream.
func TestStoreReaderRealPullerPoisonedTagIsHard(t *testing.T) {
	m := newMiniOCI()
	defer m.close()
	good := []byte("the bytes that really hash to B")
	other := []byte("the bytes behind the poisoned tag")
	shaGood, shaPoisoned := osrcSHA(good), osrcSHA(other)
	if err := sourcePusher(m.base(), shaGood, good); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(m.srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// the tag of the poisoned digest answers with the good one's manifest
		r.URL.Path = strings.Replace(r.URL.Path, "sha256-"+shaPoisoned, "sha256-"+shaGood, 1)
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	base := "oci://" + strings.TrimPrefix(front.URL, "http://") + "/go-zpkg/artifacts"

	var log bytes.Buffer
	read := storeReader(base, &log)
	p, err := read(shaPoisoned)
	if p != "" {
		defer os.Remove(p)
	}
	if !errors.Is(err, fetch.ErrSourceDigestMismatch) {
		t.Fatalf("a poisoned tag was not a digest mismatch: path %q err %v", p, err)
	}
	if strings.Contains(log.String(), "UNREACHABLE") {
		t.Errorf("a poisoned tag was reported as an outage: %q", log.String())
	}
	// the store stays on: the good digest is still read after the refusal
	p, err = read(shaGood)
	if err != nil || p == "" {
		t.Fatalf("the store was turned off by a poisoned tag: %q %v", p, err)
	}
	defer os.Remove(p)
	if b, _ := os.ReadFile(p); !bytes.Equal(b, good) {
		t.Errorf("good digest read %q", b)
	}
}

// A create that loses a race (the tag exists once the push fails) is a success:
// it must not stop the fill for the rest of the run.
func TestSourcePusherAlreadyExistsIsSuccess(t *testing.T) {
	m := newMiniOCI()
	defer m.close()
	data := []byte("pushed by another runner meanwhile")
	sha := osrcSHA(data)
	target, _ := url.Parse(m.srv.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/manifests/sha256-"+sha) {
			// the other runner's create lands, ours is told it lost
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			w.WriteHeader(http.StatusConflict)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()
	ref := "oci://" + strings.TrimPrefix(front.URL, "http://") + "/go-zpkg/artifacts"
	if err := sourcePusher(ref, sha, data); err != nil {
		t.Fatalf("a lost create race was reported as a failure: %v", err)
	}
	if len(m.tags) == 0 {
		t.Fatal("the scenario never created the tag")
	}
	// and a push that fails with nothing stored is still an error
	other := []byte("nothing lands")
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/manifests/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer bad.Close()
	ref = "oci://" + strings.TrimPrefix(bad.URL, "http://") + "/go-zpkg/artifacts"
	if err := sourcePusher(ref, osrcSHA(other), other); err == nil {
		t.Error("a failed push with nothing stored was accepted")
	}
}
