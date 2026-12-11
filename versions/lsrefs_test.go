package versions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const lsOID = "0123456789abcdef0123456789abcdef01234567"

// v2Server speaks Git protocol v2: a capability advertisement on GET, then
// `ls-refs` on POST, answering only what the request's ref-prefix selects.
func v2Server(t *testing.T, refs []string) (*httptest.Server, *int32, *string) {
	t.Helper()
	var posts int32
	var lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Git-Protocol") != "version=2" {
			http.Error(w, "v0 only", http.StatusNotImplemented)
			return
		}
		var b bytes.Buffer
		if r.Method == http.MethodGet {
			if r.URL.Path != "/repo/info/refs" || r.URL.Query().Get("service") != "git-upload-pack" {
				http.NotFound(w, r)
				return
			}
			pktLine(&b, "# service=git-upload-pack\n")
			b.WriteString("0000")
			pktLine(&b, "version 2\n")
			pktLine(&b, "agent=test\n")
			pktLine(&b, "ls-refs=unborn\n")
			pktLine(&b, "fetch=shallow\n")
			b.WriteString("0000")
			_, _ = w.Write(b.Bytes())
			return
		}
		atomic.AddInt32(&posts, 1)
		body, _ := io.ReadAll(r.Body)
		lastBody = string(body)
		if !strings.Contains(lastBody, "command=ls-refs") || !strings.Contains(lastBody, "ref-prefix refs/tags/") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		for _, name := range refs {
			pktLine(&b, lsOID+" "+name+"\n")
		}
		b.WriteString("0000")
		_, _ = w.Write(b.Bytes())
	}))
	t.Cleanup(srv.Close)
	return srv, &posts, &lastBody
}

// Tags only, over one POST that asks for refs/tags/ and nothing else.
func TestLsRemoteTagsV2ListsTagsWithRefPrefix(t *testing.T) {
	srv, posts, body := v2Server(t, []string{"refs/tags/v1.0.0", "refs/tags/v1.1.0", "refs/tags/v1.1.0^{}", "refs/heads/main"})
	tags, ok, err := lsRemoteTagsV2(srv.URL + "/repo")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if want := []string{"v1.0.0", "v1.1.0"}; !reflect.DeepEqual(tags, want) {
		t.Errorf("tags=%v, want %v", tags, want)
	}
	if atomic.LoadInt32(posts) != 1 || !strings.Contains(*body, "0001") || !strings.HasSuffix(*body, "0000") {
		t.Errorf("posts=%d body=%q, want one ls-refs request with a delim and a flush", *posts, *body)
	}
}

// The real seam, end to end: gitLsRemoteTags reaches the v2 client first.
func TestGitLsRemoteTagsUsesV2(t *testing.T) {
	srv, posts, _ := v2Server(t, []string{"refs/tags/a"})
	tags, err := gitLsRemoteTags(srv.URL + "/repo")
	if err != nil || !reflect.DeepEqual(tags, []string{"a"}) || atomic.LoadInt32(posts) != 1 {
		t.Fatalf("tags=%v err=%v posts=%d", tags, err, *posts)
	}
}

// A server that does not speak v2 (it ignores Git-Protocol and sends the v0
// advertisement) is not an error: ok=false hands over to go-git.
func TestLsRemoteTagsV2FallsBackOnV0(t *testing.T) {
	var posts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			atomic.AddInt32(&posts, 1)
		}
		var b bytes.Buffer
		pktLine(&b, "# service=git-upload-pack\n")
		b.WriteString("0000")
		pktLine(&b, lsOID+" HEAD\x00multi_ack side-band-64k\n")
		b.WriteString("0000")
		_, _ = w.Write(b.Bytes())
	}))
	defer srv.Close()
	tags, ok, err := lsRemoteTagsV2(srv.URL + "/repo")
	if ok || err != nil || tags != nil || posts != 0 {
		t.Errorf("tags=%v ok=%v err=%v posts=%d, want a silent fallback", tags, ok, err, posts)
	}
}

// A listing cut before its flush must not pass for the whole one.
func TestLsRemoteTagsV2RefusesATruncatedListing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		if r.Method == http.MethodGet {
			pktLine(&b, "version 2\n")
			pktLine(&b, "ls-refs\n")
			b.WriteString("0000")
		} else {
			pktLine(&b, lsOID+" refs/tags/a\n")
		}
		_, _ = w.Write(b.Bytes())
	}))
	defer srv.Close()
	if tags, ok, err := lsRemoteTagsV2(srv.URL + "/repo"); ok || err != nil || tags != nil {
		t.Errorf("tags=%v ok=%v err=%v, want a fallback, not a partial list", tags, ok, err)
	}
}

func TestParsePktLines(t *testing.T) {
	for _, tc := range []struct {
		in       string
		want     []string
		complete bool
	}{
		{"0007ab\n0000", []string{"ab\n"}, true},
		{"0007ab\n", []string{"ab\n"}, false},
		{"0007ab\n00", []string{"ab\n"}, false},
		{"zzzz", nil, false},
		{"0003", nil, false},
		{"0010ab\n0000", nil, false},
		{"0001" + "0007ab\n" + "0000", []string{"ab\n"}, true},
		{"0007ab\n0000" + "0007cd\n", []string{"ab\n", "cd\n"}, false},
	} {
		got, complete := parsePktLines([]byte(tc.in))
		if !reflect.DeepEqual(got, tc.want) || complete != tc.complete {
			t.Errorf("%q: got %q complete=%v, want %q complete=%v", tc.in, got, complete, tc.want, tc.complete)
		}
	}
}

// The failure in go-zpkg/recipes run 47626809392: ls-remote died on
// `context deadline exceeded`. A host that did not answer is a TransientError
// (lint's warning class), never the "source ANSWERED" class.
func TestTransientListErrClassifiesDeadlineExceeded(t *testing.T) {
	deadline := fmt.Errorf("Get %q: %w", "https://github.com/microsoft/vscode/info/refs?service=git-upload-pack", context.DeadlineExceeded)
	err := transientListErr("https://github.com/microsoft/vscode", deadline)
	var te *TransientError
	if !IsTransient(err) || !errors.As(err, &te) || te.Host != "github.com" {
		t.Fatalf("err=%v, want a TransientError for github.com", err)
	}
	wrapped := fmt.Errorf("versions: ls-remote x: %w", err)
	if !IsTransient(wrapped) {
		t.Error("a wrapped TransientError must stay transient")
	}
}

// A repository that is not there is an answer, and so is anything else.
func TestTransientListErrKeepsAnswersAsAnswers(t *testing.T) {
	for _, e := range []error{
		errors.New("authentication required: Repository not found."),
		errors.New("remote error: access denied"),
	} {
		if got := transientListErr("https://github.com/o/r", e); IsTransient(got) || got != e {
			t.Errorf("%v became %v", e, got)
		}
	}
	if transientListErr("https://h/x", nil) != nil {
		t.Error("nil must stay nil")
	}
}

// A host that accepts the connection and never answers: the per-request
// deadline fires, the retries are spent, and the error is TRANSIENT.
func TestLsRemoteTagsV2DeadlineIsTransient(t *testing.T) {
	saveSeams(t)
	oldSleep, oldTimeout := sleepFn, lsRefsTimeout
	sleepFn, lsRefsTimeout = func(time.Duration) {}, 20*time.Millisecond
	t.Cleanup(func() { sleepFn, lsRefsTimeout = oldSleep, oldTimeout })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	_, ok, err := lsRemoteTagsV2(srv.URL + "/repo")
	if ok || !IsTransient(err) {
		t.Fatalf("ok=%v err=%v, want a TransientError", ok, err)
	}
}

// v0 server (no "version 2"): lsRemoteTags falls back to go-git, and a go-git
// deadline becomes a TransientError while an answer keeps its own error.
func TestLsRemoteTagsFallbackClassifiesGoGitErrors(t *testing.T) {
	old := gogitLsRemoteTags
	t.Cleanup(func() { gogitLsRemoteTags = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "v0 only", http.StatusNotImplemented)
	}))
	defer srv.Close()
	url := srv.URL + "/repo"

	gogitLsRemoteTags = func(string) ([]string, error) { return []string{"t1"}, nil }
	if tags, err := lsRemoteTags(url); err != nil || !reflect.DeepEqual(tags, []string{"t1"}) {
		t.Fatalf("tags=%v err=%v, want the go-git listing", tags, err)
	}
	gogitLsRemoteTags = func(u string) ([]string, error) {
		return nil, fmt.Errorf("versions: ls-remote %s: %w", u, context.DeadlineExceeded)
	}
	if _, err := lsRemoteTags(url); !IsTransient(err) {
		t.Fatalf("err=%v, want a TransientError", err)
	}
	gogitLsRemoteTags = func(string) ([]string, error) { return nil, errors.New("repository not found") }
	if _, err := lsRemoteTags(url); err == nil || IsTransient(err) {
		t.Fatalf("err=%v, want an answer, not a TransientError", err)
	}
}

// v2Adv is a capability advertisement a v2 server sends.
func v2Adv() []byte {
	var b bytes.Buffer
	pktLine(&b, "version 2\n")
	pktLine(&b, "ls-refs=unborn\n")
	b.WriteString("0000")
	return b.Bytes()
}

func noFallbackWithErr(t *testing.T, url string) {
	t.Helper()
	tags, ok, err := lsRemoteTagsV2(url)
	if tags != nil || ok || err != nil {
		t.Fatalf("%s: tags=%v ok=%v err=%v, want a silent fallback", url, tags, ok, err)
	}
}

// Only http(s) URLs are asked over HTTP; anything else is go-git's business.
func TestLsRemoteTagsV2LeavesOtherSchemesToGoGit(t *testing.T) {
	noFallbackWithErr(t, "git://127.0.0.1:1/x")
	noFallbackWithErr(t, "ssh://127.0.0.1:1/x")
	noFallbackWithErr(t, "/some/local/path")
}

// A URL that cannot even become a request falls back.
func TestLsRemoteTagsV2BadURLFallsBack(t *testing.T) {
	noFallbackWithErr(t, "http://[bad")
}

// A refused or missing advertisement is an answer: fall back, never parse it.
func TestLsRemoteTagsV2NonOKAdvertisementFallsBack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(v2Adv())
	}))
	defer srv.Close()
	noFallbackWithErr(t, srv.URL+"/repo")
}

// The POST is refused: fall back.
func TestLsRemoteTagsV2NonOKListingFallsBack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusForbidden)
			var b bytes.Buffer
			pktLine(&b, lsOID+" refs/tags/a\n")
			b.WriteString("0000")
			_, _ = w.Write(b.Bytes())
			return
		}
		_, _ = w.Write(v2Adv())
	}))
	defer srv.Close()
	noFallbackWithErr(t, srv.URL+"/repo")
}

// The listing request itself never answered: transient, and the go-git
// fallback (a bigger request to the same host) is NOT attempted.
func TestLsRemoteTagsListingDeadlineIsTransientWithoutFallback(t *testing.T) {
	saveSeams(t)
	oldSleep, oldTimeout, oldGogit := sleepFn, lsRefsTimeout, gogitLsRemoteTags
	sleepFn, lsRefsTimeout = func(time.Duration) {}, 50*time.Millisecond
	gogitLsRemoteTags = func(string) ([]string, error) {
		t.Error("go-git fallback ran after the host did not answer")
		return nil, nil
	}
	t.Cleanup(func() { sleepFn, lsRefsTimeout, gogitLsRemoteTags = oldSleep, oldTimeout, oldGogit })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = w.Write(v2Adv())
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	if _, err := lsRemoteTags(srv.URL + "/repo"); !IsTransient(err) {
		t.Fatalf("err=%v, want a TransientError", err)
	}
}

// A connection cut mid-body is the host failing to answer.
func TestLsRemoteTagsV2CutBodyIsTransient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("0007ab\n"))
		w.(http.Flusher).Flush() // the headers and 7 bytes are out, 993 are not
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	_, ok, err := lsRemoteTagsV2(srv.URL + "/repo")
	if ok || !IsTransient(err) {
		t.Fatalf("ok=%v err=%v, want a TransientError", ok, err)
	}
}

// What a server may send is bounded.
func TestLsRemoteTagsV2BoundsTheBody(t *testing.T) {
	old := lsRefsMaxBody
	lsRefsMaxBody = 10
	t.Cleanup(func() { lsRefsMaxBody = old })
	srv, _, _ := v2Server(t, []string{"refs/tags/a"})
	noFallbackWithErr(t, srv.URL+"/repo")
	lsRefsMaxBody = old
	if _, ok, err := lsRemoteTagsV2(srv.URL + "/repo"); !ok || err != nil {
		t.Fatalf("ok=%v err=%v, want the listing once the bound allows it", ok, err)
	}
}

// A 200 whose body cannot be decoded (a corrupt gzip stream) is an answer, not
// a host that failed to deliver: it falls back to go-git and is NOT transient.
func TestLsRemoteTagsV2CorruptGzipFallsBackAndIsNotTransient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write([]byte("this is not a gzip stream"))
			return
		}
		_, _ = w.Write(v2Adv())
	}))
	defer srv.Close()
	tags, ok, err := lsRemoteTagsV2(srv.URL + "/repo")
	if tags != nil || ok || err != nil || IsTransient(err) {
		t.Fatalf("tags=%v ok=%v err=%v, want a silent fallback", tags, ok, err)
	}
	saveSeams(t)
	old := gogitLsRemoteTags
	t.Cleanup(func() { gogitLsRemoteTags = old })
	gogitLsRemoteTags = func(string) ([]string, error) { return []string{"v1"}, nil }
	got, err := lsRemoteTags(srv.URL + "/repo")
	if err != nil || len(got) != 1 || got[0] != "v1" {
		t.Fatalf("got %v err=%v, want go-git's listing", got, err)
	}
}

// One repository of a host that timed out must not turn every other repository
// of that host into a warning: the listing does not use the per-host breaker.
func TestLsRemoteTagsATimedOutRepoDoesNotSilenceItsNeighbour(t *testing.T) {
	breakerEnv(t)
	saveSeams(t)
	old := gogitLsRemoteTags
	t.Cleanup(func() { gogitLsRemoteTags = old })
	gogitLsRemoteTags = func(string) ([]string, error) {
		t.Error("go-git ran")
		return nil, nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/a/") {
			<-r.Context().Done() // never answers
			return
		}
		if r.Method == http.MethodPost {
			var b bytes.Buffer
			pktLine(&b, lsOID+" refs/tags/v2\n")
			b.WriteString("0000")
			_, _ = w.Write(b.Bytes())
			return
		}
		_, _ = w.Write(v2Adv())
	}))
	defer srv.Close()
	oldTimeout := lsRefsTimeout
	lsRefsTimeout = 50 * time.Millisecond
	t.Cleanup(func() { lsRefsTimeout = oldTimeout })
	if _, err := lsRemoteTags(srv.URL + "/a/repo"); !IsTransient(err) {
		t.Fatalf("repo A: err=%v, want a TransientError", err)
	}
	lsRefsTimeout = oldTimeout
	tags, err := lsRemoteTags(srv.URL + "/b/repo")
	if err != nil || len(tags) != 1 || tags[0] != "v2" {
		t.Fatalf("repo B: tags=%v err=%v, want its own listing", tags, err)
	}
}

// An error that is already a TransientError is returned as it is, not wrapped
// again (its Host and Attempts say what happened).
func TestTransientListErrKeepsAnExistingTransientError(t *testing.T) {
	te := &TransientError{Host: "h", Attempts: 5, Err: context.DeadlineExceeded}
	if got := transientListErr("https://other/x", te); got != error(te) {
		t.Errorf("got %v, want the same error", got)
	}
	wrapped := fmt.Errorf("ctx: %w", te)
	if got := transientListErr("https://other/x", wrapped); got != wrapped {
		t.Errorf("got %v, want the same error", got)
	}
}

// The v2 error reaches the caller unchanged in class.
func TestLsRemoteTagsReturnsV2Tags(t *testing.T) {
	srv, _, _ := v2Server(t, []string{"refs/tags/x", "refs/tags/y"})
	tags, err := lsRemoteTags(srv.URL + "/repo")
	if err != nil || !reflect.DeepEqual(tags, []string{"x", "y"}) {
		t.Fatalf("tags=%v err=%v", tags, err)
	}
}

// A listing whose first 61 bytes are a COMPLETE one (tag a, flush) while the
// body goes on: the bound must refuse it, not hand back what fits.
func TestLsRemoteTagsV2RefusesAListingTruncatedByTheBound(t *testing.T) {
	old := lsRefsMaxBody
	lsRefsMaxBody = 60
	t.Cleanup(func() { lsRefsMaxBody = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		if r.Method == http.MethodGet {
			_, _ = w.Write(v2Adv())
			return
		}
		pktLine(&b, lsOID+" refs/tags/a\n")
		b.WriteString("0000")
		pktLine(&b, lsOID+" refs/tags/b\n")
		b.WriteString("0000")
		_, _ = w.Write(b.Bytes())
	}))
	defer srv.Close()
	noFallbackWithErr(t, srv.URL+"/repo")
}
