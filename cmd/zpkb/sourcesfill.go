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
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *lockFile == "" || *dir == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: zpkb sources --lock L --out DIR [--from oci://…]")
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
		if err := fillOne(*dir, sha, urlOf[sha], *from, stderr); err != nil {
			fmt.Fprintf(stderr, "sources: %s (%s): %v\n", sha, urlOf[sha], err)
			failed = true
			continue
		}
		fetched++
	}
	fmt.Fprintf(stdout, "sources: %d fetched, %d already in %s\n", fetched, have, *dir)
	if failed {
		return 1
	}
	return 0
}

// fillOne stores the source named by sha, from the mirror when it has it.
func fillOne(dir, sha, url, from string, stderr io.Writer) error {
	if from != "" {
		data, err := sourcePuller(from, sha)
		switch {
		case err == nil:
			return storeSource(dir, sha, bytes.NewReader(data))
		case errors.Is(err, artifact.ErrSourceAbsent):
			// Not mirrored: the upstream is the next place.
		case strings.Contains(err.Error(), "mirror returned bytes hashing to"):
			// A mirror that serves other bytes than its address says is
			// tampered or corrupt: that is a refusal, not a reason to quietly
			// ask the upstream instead.
			return fmt.Errorf("%w: the mirror %s answered with other bytes for %s: %v", fetch.ErrSourceDigestMismatch, from, sha, err)
		default:
			fmt.Fprintf(stderr, "sources: mirror read of %s failed (%v); trying the upstream\n", sha, err)
		}
	}
	path, got, err := sourceDownload(url)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	if got != sha {
		return fmt.Errorf("%w: the source lock recorded %s, the upstream now serves %s", fetch.ErrSourceDigestMismatch, sha, got)
	}
	return storeFromFile(dir, sha, path)
}
