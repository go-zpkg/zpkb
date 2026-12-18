package fetch

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// Discovery of the sha256 of an UNPINNED GNU source through the mirror chain
// (go-zpkg/zpkb#112: we verify nothing of what we build from).
//
// A mirror may serve a source only when something other than the mirror vouches
// for the bytes. A build has the recipe's pin. `zpkb lock -sources` is the one
// caller with no pin, since learning the digest is its job, so for the URLs it
// is downloading it may read a GNU source from a mirror ONLY IF the GNU detached
// signature of those exact bytes verifies against the GNU keyring committed in
// this repository (gnu-keyring.gpg, provenance in gnu-keyring.SOURCE). Only then
// does the digest of the bytes reach the sidecar. A plain build never gets this
// permission: it is granted per URL, by DownloadChecked, for the length of one
// download.

// GNUSigUnverifiedCode is the code of every refusal below.
const GNUSigUnverifiedCode = "GNU-SIG-UNVERIFIED"

// ErrGNUSigUnverified matches (errors.Is) every refusal to record a digest read
// from a GNU mirror because its signature could not be verified.
var ErrGNUSigUnverified = errors.New(GNUSigUnverifiedCode)

// maxGNUSig bounds the detached signature fetched next to a source: a real one
// is a few hundred bytes.
const maxGNUSig = 8 << 10

// gnuKeyring is the GNU keyring, a binary OpenPGP key file. It is a variable so a
// test can substitute a keyring it generated; nothing at run time sets it.
//
//go:embed gnu-keyring.gpg
var gnuKeyring []byte

var (
	discMu      sync.Mutex
	discovering = map[string]int{}
)

// beginDiscovery grants url the right to be read, unpinned, from a GNU mirror
// until the returned function is called.
func beginDiscovery(url string) (end func()) {
	discMu.Lock()
	discovering[url]++
	discMu.Unlock()
	return func() {
		discMu.Lock()
		if discovering[url]--; discovering[url] <= 0 {
			delete(discovering, url)
		}
		discMu.Unlock()
	}
}

func isDiscovering(url string) bool {
	discMu.Lock()
	defer discMu.Unlock()
	return discovering[url] > 0
}

func gnuSigRefusal(url, why, todo string) error {
	return fmt.Errorf("%w: %s was read from a GNU mirror and its digest is NOT recorded: %s. %s",
		ErrGNUSigUnverified, url, why, todo)
}

// verifyDiscovered judges the bytes of url, held at path, that came from a GNU
// mirror with no pin. Any failure is ErrGNUSigUnverified.
func verifyDiscovered(path, digest string, size int64, url string) error {
	const retry = "Run `zpkb lock -sources` from a host that reaches ftp.gnu.org, or pin the sha256 in the recipe"
	_, sig, err := firstSignatureMax([]string{url + ".sig"}, maxGNUSig)
	if err != nil {
		return gnuSigRefusal(url, "no detached signature could be read ("+err.Error()+")", retry)
	}
	issuer, err := signatureIssuer(sig)
	if err != nil {
		return gnuSigRefusal(url, err.Error(), retry)
	}
	keys, scanned, err := readKeyring(gnuKeyring, issuer)
	if id, perr := strconv.ParseUint(issuer, 16, 64); err == nil && perr == nil && len(keys.KeysById(id)) == 0 {
		err = errors.New("the keyring holds no key with that id")
	}
	if err != nil {
		return gnuSigRefusal(url, "the signing key "+issuer+" is not in the committed GNU keyring ("+err.Error()+")",
			"If it is a new maintainer, refresh fetch/gnu-keyring.gpg (see gnu-keyring.SOURCE)")
	}
	if _, err := verifyKept(path, digest, size, url, url+".sig", sig, keys, scanned, issuer, CoversServed); err != nil {
		return gnuSigRefusal(url, "the signature does not verify over those bytes ("+err.Error()+")",
			"A mirror may be serving other bytes: retry, or run from a host that reaches ftp.gnu.org")
	}
	return nil
}

// signatureIssuer is the 16-digit key id the signature names as its signer.
func signatureIssuer(sig []byte) (string, error) {
	var body io.Reader = bytes.NewReader(sig)
	why := errors.New("the file holds no OpenPGP signature packet")
	if bytes.Contains(sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
		block, err := armor.Decode(bytes.NewReader(sig))
		if err == nil {
			body = block.Body
		} else {
			body = bytes.NewReader(nil)
			why = fmt.Errorf("the signature is not readable armour: %v", err)
		}
	}
	r := packet.NewReader(body)
	for {
		p, err := r.Next()
		if err != nil {
			break
		}
		if s, ok := p.(*packet.Signature); ok {
			if id := s.IssuerKeyId; id != nil {
				return fmt.Sprintf("%016X", *id), nil
			}
			why = errors.New("the signature names no issuer key id")
		}
	}
	return "", why
}
