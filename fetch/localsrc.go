package fetch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Refusal codes of the local source store. They are stable: a script matches
// them, and docs/refusal-codes.md lists them.
const (
	// RefusalOfflineSourceMissing is a source an offline run needs and the
	// source directory does not hold (or whose project the source lock does not
	// know). It is refused before any build starts, never by a failed download.
	RefusalOfflineSourceMissing = "OFFLINE-SOURCE-MISSING"
	// RefusalSourceDigestMismatch is bytes that do not hash to the digest the
	// source lock recorded for their URL: a corrupt store, a re-cut upstream
	// tarball, or a tampered mirror.
	RefusalSourceDigestMismatch = "SOURCE-DIGEST-MISMATCH"
)

// ErrOfflineSourceMissing and ErrSourceDigestMismatch carry the codes above.
var (
	ErrOfflineSourceMissing  = errors.New(RefusalOfflineSourceMissing)
	ErrSourceDigestMismatch  = errors.New(RefusalSourceDigestMismatch)
	errSourceDirUnreadable   = errors.New("fetch: source directory")
	errSourceDigestNotHex256 = errors.New("fetch: not a lowercase hex SHA-256")
)

// LocalSources is the read path of a source store laid out as
// Dir/sha256/<hex> — Nix's fixed-output idea: a source is named by the hash of
// its bytes (https://nixos.org/manual/nix/stable/language/advanced-attributes.html#adv-attr-outputHash),
// so a store can be filled outside the sandbox and read inside it.
//
// Expect maps a URL to the sha256 the source lock recorded for it. A URL with
// an expected digest is served from Dir after the bytes are re-hashed, never
// trusted by name. With Offline set, download is NEVER called: a URL the lock
// does not know, or whose file Dir does not hold, is refused with
// ErrOfflineSourceMissing. Without Offline a miss falls back to the network,
// and what arrives must still match Expect.
type LocalSources struct {
	Dir     string
	Expect  map[string]string
	Offline bool
}

// Local, when set, is consulted by every fetch before the network.
var Local *LocalSources

// SourcePath is where the bytes of a digest live under dir.
func SourcePath(dir, sha256hex string) string {
	return filepath.Join(dir, "sha256", sha256hex)
}

// ValidSHA256 reports whether s is a lowercase hex SHA-256, the only shape a
// store path or a lock line may carry (it is also what keeps a digest from
// being a path traversal).
func ValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// VerifyStored re-hashes the file a store holds for sha256hex and says whether
// it is present and correct. A missing file is (false, nil); a present file
// whose bytes hash to something else is ErrSourceDigestMismatch.
func VerifyStored(dir, sha256hex string) (bool, error) {
	if !ValidSHA256(sha256hex) {
		return false, fmt.Errorf("%w: %q", errSourceDigestNotHex256, sha256hex)
	}
	p := SourcePath(dir, sha256hex)
	src, err := openStored(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("%w: %v", errSourceDirUnreadable, err)
	}
	defer src.Close()
	h := sha256.New()
	if err := copyBounded(h, src, p); err != nil {
		return false, fmt.Errorf("%w: %v", errSourceDirUnreadable, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sha256hex {
		return false, fmt.Errorf("%w: %s holds bytes hashing to %s", ErrSourceDigestMismatch, p, got)
	}
	return true, nil
}

// localToTemp serves url from the store into a temp file and returns the path
// and digest. handled is false when the caller should download instead.
func (l *LocalSources) localToTemp(url string) (path, digest string, handled bool, err error) {
	want, known := l.Expect[url]
	if !known {
		if l.Offline {
			return "", "", false, fmt.Errorf("%w: %s is not in the source lock, and an offline run never downloads", ErrOfflineSourceMissing, url)
		}
		return "", "", false, nil
	}
	if !ValidSHA256(want) {
		return "", "", false, fmt.Errorf("%w: %q recorded for %s", errSourceDigestNotHex256, want, url)
	}
	src, err := openStored(SourcePath(l.Dir, want))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", false, fmt.Errorf("%w: %v", errSourceDirUnreadable, err)
		}
		if l.Offline {
			return "", "", false, fmt.Errorf("%w: %s (%s) is not in %s, and an offline run never downloads", ErrOfflineSourceMissing, url, want, l.Dir)
		}
		return "", "", false, nil
	}
	defer src.Close()
	tmp, err := osCreateTemp("", "bk-fetch-*")
	if err != nil {
		return "", "", false, fmt.Errorf("fetch: temp file: %w", err)
	}
	// Hashed WHILE copied: the digest is of the bytes the build will read, and
	// bytes that do not hash to the recorded digest are refused, not trusted by
	// their name.
	h := sha256.New()
	err = copyBounded(io.MultiWriter(tmp, h), src, SourcePath(l.Dir, want))
	tmp.Close()
	if err != nil {
		osRemove(tmp.Name())
		return "", "", false, fmt.Errorf("fetch: read %s: %w", SourcePath(l.Dir, want), err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		osRemove(tmp.Name())
		return "", "", false, fmt.Errorf("%w: %s holds bytes hashing to %s", ErrSourceDigestMismatch, SourcePath(l.Dir, want), got)
	}
	return tmp.Name(), want, true, nil
}

// checkDownloaded refuses a download whose digest is not the one the source
// lock recorded for its URL.
func (l *LocalSources) checkDownloaded(url, digest string) error {
	if want, ok := l.Expect[url]; ok && want != digest {
		return fmt.Errorf("%w: %s\n  recorded in the source lock: %s\n  actually arrived:            %s",
			ErrSourceDigestMismatch, url, want, digest)
	}
	return nil
}

// Download fetches url to a temp file the caller removes, and returns its path
// and sha256.
func Download(url string) (path, digest string, err error) {
	path, err = download(url)
	if err != nil {
		return "", "", err
	}
	digest, err = sha256File(path)
	if err != nil {
		osRemove(path)
		return "", "", fmt.Errorf("fetch: digest %s: %w", url, err)
	}
	return path, digest, nil
}

// DownloadChecked is Download for `zpkb lock` and `zpkb sources`, which learn
// and fill: it is the SAME fetcher a recipe author digests with (digestKept), so
// a body whose magic bytes are not its archive's (a page served with 200) is
// refused rather than recorded as the source's truth.
//
// It is also the one place an UNPINNED GNU source may be read from a mirror
// (gnudiscover.go): the bytes are accepted only if their GNU detached signature
// verifies against the package's DECLARED signer (gnu-signers.go) in the
// committed GNU keyring, otherwise ErrGNUSigUnverified (or ErrGNUSignerUnpinned
// when no signer is declared).
func DownloadChecked(url string) (path, digest string, err error) {
	end := beginDiscovery(url)
	path, digest, _, err = digestKept(url)
	end()
	if err != nil {
		return "", "", err
	}
	if mirror, viaMirror := takeViaMirror(url); viaMirror {
		if want, pinned := pinFor(url); pinned {
			if want != digest {
				osRemove(path)
				return "", "", fmt.Errorf("%w: %s read from %s hashes to %s, pinned %s",
					ErrMirrorDigestMismatch, url, mirror, digest, want)
			}
		} else if err := verifyDiscovered(path, url); err != nil {
			osRemove(path)
			return "", "", err
		}
	}
	return path, digest, nil
}

// MaxStoredSource bounds one file read from a source store: a store is shared
// with the sandbox, so a link to an endless device must not fill the disk.
var MaxStoredSource int64 = 8 << 30

// OfflineActive reports whether a source store is installed in strict (offline)
// mode: nothing may touch the network, whatever the fetcher.
func OfflineActive() bool { return Local != nil && Local.Offline }

// openStored opens a store entry that must be a regular file. A FIFO would
// block the run, a device would never end, and a link is how a store shared
// with the sandbox points the host elsewhere.
func openStored(p string) (*os.File, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (%s)", p, fi.Mode().Type())
	}
	f, err := osOpen(p)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return f, nil
}

// copyBounded copies src to dst and refuses more than MaxStoredSource bytes.
func copyBounded(dst io.Writer, src io.Reader, name string) error {
	n, err := io.Copy(dst, io.LimitReader(src, MaxStoredSource+1))
	if err != nil {
		return err
	}
	if n > MaxStoredSource {
		return fmt.Errorf("%s is larger than the %d bytes a source may be", name, MaxStoredSource)
	}
	return nil
}
