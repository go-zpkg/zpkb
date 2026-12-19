package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-zpkg/artifact"
	"github.com/go-zpkg/zpkb/fetch"
	"github.com/go-zpkg/zpkb/sourcelock"
)

// storeSource writes r into dir/sha256/<want> through a temp file and a rename,
// after checking the bytes hash to want. A mismatch stores NOTHING: a store
// entry is only ever a file whose name is the hash of its bytes.
func storeSource(dir, want string, r io.Reader) error {
	sub := filepath.Join(dir, "sha256")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		return err
	}
	// os.CreateTemp opens with O_EXCL under a random name: a store shared with
	// a sandbox cannot plant a symlink at a predictable name and have the host
	// write through it.
	tmp, err := os.CreateTemp(sub, ".part-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	h := sha256.New()
	_, err = io.Copy(tmp, io.TeeReader(r, h))
	err = errors.Join(err, tmp.Close())
	if err == nil {
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			err = fmt.Errorf("%w: expected %s, the bytes hash to %s", fetch.ErrSourceDigestMismatch, want, got)
		}
	}
	if err == nil {
		err = os.Rename(name, fetch.SourcePath(dir, want))
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// storeFromFile stores the downloaded file at path.
func storeFromFile(dir, want, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return storeSource(dir, want, f)
}

// runSourcesFill implements `zpkb sources`: run on the HOST, where the network
// is, it fills a store laid out as DIR/sha256/<hex> with every source a source
// lock names, so a sandbox that sees no network (`zpkb factory --offline
// --source-dir DIR`) can read them.
//
// Each digest is looked for in the store, then in the source mirror (--from),
// then at the upstream URL the lock recorded for it. Whatever arrives is
// hashed and checked against the digest in the lock BEFORE it is stored; a
// mismatch is SOURCE-DIGEST-MISMATCH, exit 1, and the store is left as it was.
func runSourcesFill(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sources", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lockFile := fs.String("lock", "", "the lock whose <lock>.sources names what to fetch (written by `zpkb lock -sources -o`)")
	dir := fs.String("out", "", "the store directory to fill (DIR/sha256/<hex>)")
	from := fs.String("from", "", "a source mirror to read first, e.g. oci://ghcr.io/go-zpkg")
	to := fs.String("to", "", "a source mirror to FILL: a source that had to come from the upstream is pushed here, by its sha256 and only after it hashed to the lock's digest, so the next run reads it with --from. Create-only (never overwrites a tag), so it fits a registry whose ACL grants create and not update, e.g. oci://http://157.136.251.172:5111/seed-sources. An unreachable store is reported and never fails the run")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *lockFile == "" || *dir == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: zpkb sources --lock L --out DIR [--from oci://…] [--to oci://…]")
		return 2
	}
	lk, err := sourcelock.ReadFor(*lockFile)
	if err != nil {
		fmt.Fprintln(stderr, "sources:", err)
		return 2
	}
	// One entry per digest: two projects that build from the same tarball share
	// the object.
	urlOf := map[string]string{}
	var order []string
	for _, s := range lk.Sources {
		if _, ok := urlOf[s.SHA256]; !ok {
			urlOf[s.SHA256] = s.URL
			order = append(order, s.SHA256)
		}
	}
	fetched, have := 0, 0
	failed := false
	st := &mirrorHealth{}
	for _, sha := range order {
		ok, err := fetch.VerifyStored(*dir, sha)
		if err != nil {
			fmt.Fprintf(stderr, "sources: %s: %v\n", sha, err)
			failed = true
			continue
		}
		if ok {
			have++
			continue
		}
		if err := fillOneTo(*dir, sha, urlOf[sha], *from, *to, st, stderr); err != nil {
			fmt.Fprintf(stderr, "sources: %s (%s): %v\n", sha, urlOf[sha], err)
			failed = true
			continue
		}
		fetched++
	}
	fmt.Fprintf(stdout, "sources: %d fetched, %d already in %s\n", fetched, have, *dir)
	if *to != "" {
		fmt.Fprintf(stdout, "sources: %d stored in %s, %d not stored\n", st.pushed, *to, st.pushSkipped)
	}
	if st.readDown {
		fmt.Fprintf(stderr, "sources: WARNING the mirror %s was unreadable this run: everything it could have served came from the upstream\n", *from)
	}
	if failed {
		return 1
	}
	return 0
}

// mirrorHealth remembers, for one `zpkb sources` run, which mirror sides have
// answered with a transport error. After the first one the side is left alone:
// an unreachable registry would otherwise cost one connection timeout per
// source (hundreds), which is a stalled pass, not a degraded one. The failure
// is said once, loudly, when it happens, and again in the closing summary.
type mirrorHealth struct {
	readDown, writeDown bool
	pushed, pushSkipped int
}

// fillOne stores the source named by sha, from the mirror when it has it.
func fillOne(dir, sha, url, from string, stderr io.Writer) error {
	return fillOneTo(dir, sha, url, from, "", &mirrorHealth{}, stderr)
}

// fillOneTo is fillOne plus the filling half of the store: a source that had to
// come from the upstream is pushed to the mirror `to` afterwards, so the next
// run (and the next runner) finds it there.
//
// What reaches `to` is only ever bytes this function has just hashed to sha, the
// digest the lock recorded: a source whose digest does not match is refused
// above and never gets here. A failure of the store (unreachable, ACL, full) is
// reported and does NOT fail the fill: the bytes are already in dir.
func fillOneTo(dir, sha, url, from, to string, st *mirrorHealth, stderr io.Writer) error {
	if from != "" && !st.readDown {
		data, err := sourcePuller(from, sha)
		switch {
		case err == nil:
			return storeSource(dir, sha, bytes.NewReader(data))
		case errors.Is(err, artifact.ErrSourceAbsent):
			// Not mirrored: the upstream is next, and `to` is filled after it.
		case isMirrorDigestMismatch(err):
			// A mirror that serves other bytes than its address says is
			// tampered or corrupt: that is a refusal, not a reason to quietly
			// ask the upstream instead.
			return fmt.Errorf("%w: the mirror %s answered with other bytes for %s: %v", fetch.ErrSourceDigestMismatch, from, sha, err)
		default:
			st.readDown = true
			fmt.Fprintf(stderr, "sources: WARNING source mirror %s is unreadable (%v); trying the upstream, here and for the rest of this run\n", from, err)
		}
	}
	path, got, err := downloadPinned(url, sha)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	if got != sha {
		return fmt.Errorf("%w: the source lock recorded %s, the upstream now serves %s", fetch.ErrSourceDigestMismatch, sha, got)
	}
	if err := storeFromFile(dir, sha, path); err != nil {
		return err
	}
	if to != "" && !st.writeDown {
		fillMirror(to, sha, path, st, stderr)
	}
	return nil
}

// isMirrorDigestMismatch reports whether err is artifact.PullSource's refusal of
// bytes that do not hash to the address asked (source.go: "mirror returned
// bytes hashing to"). artifact has no sentinel for it, so the text is the
// contract; the test that drives the real puller breaks if it changes.
func isMirrorDigestMismatch(err error) bool {
	return err != nil && strings.Contains(err.Error(), "mirror returned bytes hashing to")
}

// overStoreBound reports whether the stat'd file is larger than what PullSource
// serves. A function so a test can hand it a FileInfo of any size without
// writing that many bytes.
func overStoreBound(fi os.FileInfo, err error) bool {
	return err == nil && fi.Size() > artifact.MaxSourceBytes
}

// statFile is a seam over os.Stat, so a test can report a size too big to write.
var statFile = os.Stat

// fillMirror pushes the file at path, already verified to hash to sha, to the
// source store `to`. Never fails the run.
func fillMirror(to, sha, path string, st *mirrorHealth, stderr io.Writer) {
	fi, err := statFile(path)
	if overStoreBound(fi, err) {
		// PullSource would refuse it, so storing it would only waste the push.
		st.pushSkipped++
		fmt.Fprintf(stderr, "sources: %s is %d bytes, over the %d the store serves; not stored\n", sha, fi.Size(), int64(artifact.MaxSourceBytes))
		return
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(path)
	}
	if err == nil {
		err = sourcePusher(to, sha, data)
	}
	switch {
	case err == nil:
		st.pushed++
		fmt.Fprintf(stderr, "sources: stored %s in %s\n", sha, to)
	default:
		st.writeDown = true
		st.pushSkipped++
		fmt.Fprintf(stderr, "sources: WARNING cannot fill the source store %s (%v); the build goes on, and nothing more is pushed this run\n", to, err)
	}
}

// sourcePusher is a seam, like sourcePuller. It stores data under its sha256
// in the mirror, once.
//
// ⛔ It checks HasSource first and pushes with NO uri. The store lives on a LAN
// zot whose ACL lets anonymous users CREATE under seed-* and never UPDATE
// (go-zpkg/packages#554, #593). PushSource with a uri would also write the
// `url-<hash>` pin tag, and PushSource would re-tag an existing source: both
// are updates, refused with `basic credential not found`. A source tag is a
// pure creation exactly when the digest is absent, so that is checked, and the
// pin (trust-on-first-use by URL) is not this store's job: the digest comes
// from the lock.
var sourcePusher = func(mirror, sha string, data []byte) error {
	if got := artifact.SourceDigest(data); got != sha {
		return fmt.Errorf("%w: refusing to store bytes hashing to %s under %s", fetch.ErrSourceDigestMismatch, got, sha)
	}
	c, err := artifact.NewOCIClient(mirror)
	if err != nil {
		return err
	}
	have, err := c.HasSource(sourceMirrorProject, sha)
	if err != nil {
		return err
	}
	if have {
		return nil
	}
	_, err = c.PushSource(sourceMirrorProject, data, "")
	if err != nil {
		// A concurrent run created the tag between HEAD and push: the store
		// holds it, which is what was asked.
		if have, herr := c.HasSource(sourceMirrorProject, sha); herr == nil && have {
			return nil
		}
	}
	return err
}
