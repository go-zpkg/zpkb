package versions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-zpkg/zpkb/httpretry"
)

// lsRefsTimeout bounds ONE request of the tag listing; a variable so a test can
// shrink it.
var lsRefsTimeout = 60 * time.Second

// lsRefsMaxBody bounds what a server may send back: tag names only, so this is
// generous and still finite.
var lsRefsMaxBody = 64 << 20

// lsRemoteTags is the default gitLsRemoteTags: protocol v2 (tags only), and
// go-git's full advertisement when the server does not speak it. Whichever
// path fails, a host that did not answer is a *TransientError.
func lsRemoteTags(repoURL string) ([]string, error) {
	tags, ok, err := lsRemoteTagsV2(repoURL)
	if err != nil {
		return nil, err
	}
	if ok {
		return tags, nil
	}
	tags, err = gogitLsRemoteTags(repoURL)
	return tags, transientListErr(repoURL, err)
}

// lsRemoteTagsV2 lists the tags of repoURL over Git protocol v2 (`ls-refs` with
// `ref-prefix refs/tags/`): the server sends the tags and nothing else. The v0
// advertisement go-git speaks is EVERY ref, and for a repository such as
// microsoft/vscode that is far more than a lint lane's deadline allows (the
// `context deadline exceeded` of go-zpkg/recipes run 47626809392).
//
// ok is false when the server does not speak v2 or answered something this
// client does not understand: the caller then falls back to go-git, which also
// words the "repository not found" and credentials cases. A host that never
// answered is an error (*TransientError), not a fallback: the fallback would
// ask the same host for more.
//
// Protocol: https://git-scm.com/docs/protocol-v2 (capability advertisement,
// command=ls-refs, ref-prefix).
func lsRemoteTagsV2(repoURL string) (tags []string, ok bool, err error) {
	if !strings.HasPrefix(repoURL, "https://") && !strings.HasPrefix(repoURL, "http://") {
		return nil, false, nil
	}
	base := strings.TrimSuffix(repoURL, "/")

	caps, err := lsRefsDo(base+"/info/refs?service=git-upload-pack", "", nil, repoURL)
	if err != nil || caps == nil {
		return nil, false, err
	}
	if !advertisesLsRefs(caps) {
		return nil, false, nil
	}

	var body bytes.Buffer
	pktLine(&body, "command=ls-refs\n")
	pktLine(&body, "agent="+userAgent+"\n")
	body.WriteString("0001")
	pktLine(&body, "ref-prefix refs/tags/\n")
	body.WriteString("0000")
	resp, err := lsRefsDo(base+"/git-upload-pack", "application/x-git-upload-pack-request", body.Bytes(), repoURL)
	if err != nil || resp == nil {
		return nil, false, err
	}
	lines, complete := parsePktLines(resp)
	if !complete {
		return nil, false, nil
	}
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.HasPrefix(f[1], "refs/tags/") && !strings.HasSuffix(f[1], "^{}") {
			tags = append(tags, strings.TrimPrefix(f[1], "refs/tags/"))
		}
	}
	return tags, true, nil
}

// lsRefsDo performs one v2 request. It returns (nil, nil) when the server's
// answer is not a usable 200 (the caller falls back), and a wrapped error when
// the host never answered.
func lsRefsDo(url, contentType string, body []byte, repoURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lsRefsTimeout)
	defer cancel()
	method := http.MethodGet
	var rd io.Reader
	if body != nil {
		method, rd = http.MethodPost, bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, nil
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Git-Protocol", "version=2")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", "application/x-git-upload-pack-result")
	}
	// Retries yes, the per-host breaker no: the breaker is per HOST, and one
	// repository of github.com that timed out says nothing about the next one;
	// opening the circuit would turn every later listing of the run into a
	// warning and hide real pin gaps.
	resp, err := httpDoRetryingAttempts(req)
	if err != nil {
		return nil, fmt.Errorf("versions: ls-remote %s: %w", repoURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(lsRefsMaxBody)+1))
	if err != nil {
		if httpretry.Transient(err, 0) {
			// A body that stopped arriving is the host not delivering its answer.
			return nil, fmt.Errorf("versions: ls-remote %s: %w", repoURL, &TransientError{Host: req.URL.Host, Attempts: 1, Err: err})
		}
		// A body that arrived but cannot be read (a corrupt gzip or flate
		// stream, an HTTP/2 stream error) is an answer: go-git is asked instead.
		return nil, nil
	}
	if len(data) > lsRefsMaxBody {
		return nil, nil
	}
	return data, nil
}

// advertisesLsRefs reads a capability advertisement: "version 2" and an
// `ls-refs` capability. A leading "# service=…" packet and its flush (what a v0
// server sends first) are skipped.
func advertisesLsRefs(adv []byte) bool {
	lines, _ := parsePktLines(adv)
	v2, ls := false, false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case l == "version 2":
			v2 = true
		case l == "ls-refs" || strings.HasPrefix(l, "ls-refs="):
			ls = true
		}
	}
	return v2 && ls
}

// pktLine writes s as one pkt-line.
func pktLine(b *bytes.Buffer, s string) {
	fmt.Fprintf(b, "%04x%s", len(s)+4, s)
}

// parsePktLines returns the data packets of b (flush, delim and response-end
// packets are skipped). complete is false when b is cut or malformed, or does
// not end on a flush: a listing that stopped half-way must not pass for the
// whole one.
func parsePktLines(b []byte) (lines []string, complete bool) {
	endedOnFlush := false
	for len(b) > 0 {
		if len(b) < 4 {
			return lines, false
		}
		n, err := strconv.ParseUint(string(b[:4]), 16, 16)
		if err != nil {
			return lines, false
		}
		switch {
		case n == 0:
			endedOnFlush = true
			b = b[4:]
			continue
		case n == 1 || n == 2:
			endedOnFlush = false
			b = b[4:]
			continue
		case n < 4 || int(n) > len(b):
			return lines, false
		}
		endedOnFlush = false
		lines = append(lines, string(b[4:n]))
		b = b[n:]
	}
	return lines, endedOnFlush
}

// transientListErr turns an ls-remote transport failure that is a host not
// answering (a deadline, a timeout, a reset) into a *TransientError, so lint
// reports it apart from a stale pin, as it does for the HTTP resolvers.
func transientListErr(repoURL string, err error) error {
	if err == nil || IsTransient(err) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || httpretry.Transient(err, 0) {
		host := repoURL
		if i := strings.Index(host, "://"); i >= 0 {
			host = host[i+3:]
		}
		if i := strings.IndexByte(host, '/'); i >= 0 {
			host = host[:i]
		}
		return &TransientError{Host: host, Attempts: 1, Err: err}
	}
	return err
}
