package fetch

import (
	"bytes"
	"crypto"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// Discovery of the sha256 of an UNPINNED GNU source through the mirror chain
// (go-zpkg/zpkb#112: we verify nothing of what we build from).
//
// A mirror may serve a source only when something other than the mirror vouches
// for the bytes. A build has the recipe's pin. `zpkb lock -sources` is the one
// caller with no pin, since learning the digest is its job, so for the URLs it
// is downloading it may read a GNU source from a mirror ONLY IF
//
//   - the package's release signer is DECLARED (gnu-signers.go: the full
//     fingerprint, from the release announcement), else GNU-SIGNER-UNPINNED;
//   - the embedded keyring (gnu-keyring.gpg) hashes to the digest pinned in this
//     file, so a swapped keyring is refused at load;
//   - the GNU detached signature of those exact bytes verifies against THAT
//     signer. The KEY is judged at the instant the signature says it was made
//     (user decision 2026-12-19): a key that lapsed AFTER it signed still vouches
//     for the bytes, a signature dated before the key (or subkey) existed or
//     after it lapsed is refused. A revocation (key, subkey or user ID) is final
//     whatever its date, except one revoked user ID beside a sound one (below). A weak key (DSA, RSA under 2048 bits), a SHA-1/MD5
//     signature, a signature dated in the future and a signature whose OWN
//     lifetime has ended are refused. The mirror chooses the .sig it serves, so
//     its issuer names no signer (only the declared fingerprints do), but its
//     creation time DOES name the clock for the key's expiry.
//
// ⚠ ACCEPTED LIMITS of that decision, stated rather than hidden:
//   - a key stolen AFTER it lapsed can date a signature inside its validity and
//     have malicious bytes recorded, until the keyring carries a revocation or
//     the pin is removed (backdating needs the private key; a mirror alone gains
//     nothing);
//   - a signing SUBKEY that signed and then lapsed is refused once the primary
//     key is refreshed: refreshedClock moves go-crypto's one clock past the lapse
//     and it answers "key expired". It fails closed. go-crypto CAN verify without
//     a clock (Signature.PrepareVerify, PublicKey.VerifySignature), but that route
//     would have to repeat checkMessageSignatureDetails by hand (critical
//     notations, self-signature expiry, binding signature, cross-signature) and
//     keep revocation exactly as strict; it was judged not worth that surface for
//     a rare case that fails closed (review of #634, F3). A test pins the refusal.
//     The refusal is the KEY's, not the mirror's: retrying does not change it.
//   - one revoked user ID beside a sound one is accepted (the primary identity is
//     the one with the fewest revocations): current behaviour, under review.
//
// Only then does the digest of the bytes reach the sidecar. A plain build never
// gets this permission: it is granted per URL, by DownloadChecked, for the
// length of one download.

// GNUSigUnverifiedCode is the code of every refusal below.
const GNUSigUnverifiedCode = "GNU-SIG-UNVERIFIED"

// ErrGNUSigUnverified matches (errors.Is) every refusal to record a digest read
// from a GNU mirror because its signature could not be verified.
var ErrGNUSigUnverified = errors.New(GNUSigUnverifiedCode)

// maxGNUSig bounds the detached signature fetched next to a source: a real one
// is a few hundred bytes.
const maxGNUSig = 8 << 10

// MaxDiscoveredSource bounds an UNPINNED source read for discovery, so a mirror
// cannot fill the disk with a body nobody pinned. The largest GNU release
// tarballs are a few hundred MiB.
var MaxDiscoveredSource int64 = 1 << 30

// gnuKeyring is the GNU keyring, a binary OpenPGP key file. It is a variable so a
// test can substitute a keyring it generated; nothing at run time sets it.
//
//go:embed gnu-keyring.gpg
var gnuKeyring []byte

// gnuKeyringSHA256 is the digest the embedded keyring must have. It is checked
// at every discovery, so replacing the file without this line (or this line
// without a review of the file) is refused. gnu-keyring.SOURCE records where the
// bytes came from. A test substitutes it together with gnuKeyring.
var gnuKeyringSHA256 = "4ca09b53f83528ed6b73d2e212f03f659fedc7e16da6369f0ae7b6da5c0acf82"

// discoveryNow is the present: it bounds a signature dated in the future and
// caps a key refresh. Key expiry is judged at the signature's own creation time.
var discoveryNow = time.Now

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

// discoveryBounded caps the body of a download that runs under a discovery
// grant, one byte past the bound so the overrun is seen.
func discoveryBounded(url string, r io.Reader) io.Reader {
	if isDiscovering(url) {
		return io.LimitReader(r, MaxDiscoveredSource+1)
	}
	return r
}

func discoveryTooBig(url string, got int64) bool {
	return got > MaxDiscoveredSource && isDiscovering(url)
}

func gnuSigRefusal(url, why, todo string) error {
	return fmt.Errorf("%w: %s was read from a GNU mirror and its digest is NOT recorded: %s. %s",
		ErrGNUSigUnverified, url, why, todo)
}

func keyringDigest() string {
	d := sha256.Sum256(gnuKeyring)
	return hex.EncodeToString(d[:])
}

// verifyDiscovered judges the bytes of url, held at path, that came from a GNU
// mirror with no pin. Any failure is ErrGNUSigUnverified, or
// ErrGNUSignerUnpinned when no signer is declared for the package.
func verifyDiscovered(path, url string) error {
	const retry = "Run `zpkb lock -sources` from a host that reaches ftp.gnu.org, or pin the sha256 in the recipe"
	pkg := gnuPackage(url)
	fprs := gnuSigners[pkg]
	if len(fprs) == 0 {
		return gnuSignerUnpinned(url, pkg, signerSeen(url))
	}
	if got := keyringDigest(); got != gnuKeyringSHA256 {
		return gnuSigRefusal(url, "the embedded GNU keyring hashes to "+got+", not the "+gnuKeyringSHA256+
			" pinned in fetch/gnudiscover.go", "Review the keyring and update both files together")
	}
	_, sig, err := firstSignatureMax([]string{url + ".sig"}, maxGNUSig)
	if err != nil {
		return gnuSigRefusal(url, "no detached signature could be read ("+err.Error()+")", retry)
	}
	sigs, err := parseDetachedSigs(sig)
	if err != nil {
		return gnuSigRefusal(url, err.Error(), retry)
	}
	now := discoveryNow()
	signedAt := time.Time{}

	// Only the entity of a DECLARED fingerprint is loaded (readKeyring narrows
	// to it when the whole ring does not parse, which the real one does not), and
	// it alone is handed to the verifier: no other key, and no other key's
	// subkey, can be the signer. EVERY signature packet of the file is judged
	// and must be by such a signer: the verifier is free to act on any of them,
	// so a first packet that is sound must not vouch for a second that is not.
	var ring openpgp.EntityList
	for _, s := range sigs {
		if err := judgeSignature(s, now); err != nil {
			return gnuSigRefusal(url, err.Error(), retry)
		}
		issuer := *s.IssuerKeyId
		e, fpr, err := declaredOwner(fprs, issuer)
		if e == nil {
			detail := ""
			if err != nil {
				detail = "; " + err.Error()
			}
			return gnuSigRefusal(url, fmt.Sprintf("the signature was made by key %016X, which is neither a declared signer of "+
				"gnu/%s (%s) nor a subkey of one%s", issuer, pkg, strings.Join(fprs, ", "), detail),
				"If the maintainer changed, update gnuSigners from the release announcement")
		}
		// The key is judged at the instant THIS signature was made.
		if err := judgeSigner(e, issuer, s.CreationTime); err != nil {
			return gnuSigRefusal(url, "the signer "+fpr+" is refused: "+err.Error(), retry)
		}
		if s.CreationTime.After(signedAt) {
			signedAt = s.CreationTime
		}
		ring = append(ring, e)
	}
	// The verifier judges the data signature and the key's self-signatures at one
	// clock: the signature's instant, moved later when the key was refreshed
	// since (refreshedClock, go-zpkg/zpkb#512).
	return checkOverFile(path, url, sig, ring, refreshedClock(signedAt, sig, ring, now))
}

// declaredOwner is the entity, among the declared fingerprints, that owns the
// key id (as its primary or one of its subkeys), with the fingerprint it was
// declared under. When none does, the last keyring read error, if any.
func declaredOwner(fprs []string, issuer uint64) (*openpgp.Entity, string, error) {
	var readErr error
	for _, fpr := range fprs {
		keys, _, err := readKeyring(gnuKeyring, fpr)
		if err != nil {
			readErr = err
			continue
		}
		if e := entityByFingerprint(keys, fpr); e != nil && ownsKey(e, issuer) {
			return e, fpr, nil
		}
	}
	return nil, "", readErr
}

func checkOverFile(path, url string, sig []byte, ring openpgp.EntityList, now time.Time) error {
	f, err := osOpenFetched(path)
	if err != nil {
		return gnuSigRefusal(url, "the downloaded bytes cannot be reopened ("+err.Error()+")", "Retry")
	}
	defer f.Close()
	cfg := &packet.Config{Time: func() time.Time { return now }}
	if bytes.Contains(sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
		_, err = openpgp.CheckArmoredDetachedSignature(ring, f, bytes.NewReader(sig), cfg)
	} else {
		_, err = openpgp.CheckDetachedSignature(ring, f, bytes.NewReader(sig), cfg)
	}
	if err != nil {
		return gnuSigRefusal(url, "the signature does not verify over those bytes ("+err.Error()+")",
			"Read the cause above: other bytes (retry, or run from a host that reaches ftp.gnu.org) or a key judged expired at the check (a signing subkey that lapsed after it signed, once the primary key was refreshed; it fails closed and retrying does not change it)")
	}
	return nil
}

func entityByFingerprint(keys openpgp.EntityList, fpr string) *openpgp.Entity {
	for _, e := range keys {
		if strings.EqualFold(fmt.Sprintf("%X", e.PrimaryKey.Fingerprint), fpr) {
			return e
		}
	}
	return nil
}

// ownsKey reports whether id is the key id of e's primary key or of one of its
// subkeys.
func ownsKey(e *openpgp.Entity, id uint64) bool {
	if e.PrimaryKey.KeyId == id {
		return true
	}
	for _, sk := range e.Subkeys {
		if sk.PublicKey.KeyId == id {
			return true
		}
	}
	return false
}

// judgeSignature refuses what the signature itself states that a verifier must
// not accept: a digest that is not collision resistant, or a creation time in
// the future (an hour of clock skew is allowed), or whose OWN lifetime (the
// signature expiration time subpacket) has ended before now.
func judgeSignature(s *packet.Signature, now time.Time) error {
	switch s.Hash {
	case crypto.SHA224, crypto.SHA256, crypto.SHA384, crypto.SHA512, crypto.SHA3_256, crypto.SHA3_512:
	default:
		return fmt.Errorf("the signature uses the digest %v, which is not collision resistant", s.Hash)
	}
	if s.CreationTime.After(now.Add(time.Hour)) {
		return fmt.Errorf("the signature is dated %s, in the future", s.CreationTime.UTC().Format(time.RFC3339))
	}
	// The signature's OWN lifetime is judged against the present: the decision of
	// 2026-12-19 covers the KEY's expiry only (review of #634, F2).
	if s.SigLifetimeSecs != nil && *s.SigLifetimeSecs > 0 &&
		s.CreationTime.Add(time.Duration(*s.SigLifetimeSecs)*time.Second).Before(now) {
		return fmt.Errorf("the signature expired: made %s, valid for %d s",
			s.CreationTime.UTC().Format(time.RFC3339), *s.SigLifetimeSecs)
	}
	return nil
}

// judgeSigner judges, at the instant at (the signature's creation time), the key
// that made the signature: the pinned primary itself, or a valid signing subkey
// of it. Expiry is judged at the signature's instant (user decision 2026-12-19:
// a key that lapsed after it signed still vouches for it, and a signature made
// after the lapse is refused), a revocation of any reason and any date is
// final, and a key a modern verifier would not take is refused.
func judgeSigner(e *openpgp.Entity, issuer uint64, at time.Time) error {
	if len(e.Revocations) > 0 {
		return errors.New("the key is revoked")
	}
	id := e.PrimaryIdentity()
	if id == nil || id.SelfSignature == nil {
		return errors.New("the key has no usable self-signature")
	}
	// ⛔ A revoked user ID is final too, whatever its date (review of #634, F1):
	// go-crypto ignores a revocation dated after the clock it is given, and that
	// clock is now the signature's instant. PrimaryIdentity prefers the identity
	// with the FEWEST revocations, so this fires only when the best identity the
	// key has is itself revoked: one old revoked user ID beside a sound one does
	// not refuse a legitimate key.
	if len(id.Revocations) > 0 {
		return errors.New("the key's user ID is revoked")
	}
	if e.PrimaryKey.KeyExpired(id.SelfSignature, at) {
		return errors.New("the key is expired")
	}
	if err := strongKey(e.PrimaryKey); err != nil {
		return err
	}
	if e.PrimaryKey.KeyId == issuer {
		// A self-signature with no key-flags subpacket grants nothing: RFC 4880
		// section 5.2.3.21 says "If a list is shorter than an implementation
		// expects, the unstated flags are considered to be zero", and states no
		// default for a missing list. The sign bit is 0x02 (the same section).
		// gpg's habit of reading a flagless key as sign-capable has no line behind
		// it, so it is not followed here (see fetch/sigalgo.go).
		if !id.SelfSignature.FlagsValid {
			return errors.New("the primary key states no key flags, and unstated flags are zero (RFC 4880 5.2.3.21)")
		}
		if !id.SelfSignature.FlagSign {
			return errors.New("the primary key is not allowed to sign")
		}
		return nil
	}
	for _, sk := range e.Subkeys {
		if sk.PublicKey.KeyId != issuer {
			continue
		}
		switch {
		case len(sk.Revocations) > 0:
			return errors.New("the signing subkey is revoked")
		case sk.PublicKey.KeyExpired(sk.Sig, at):
			return errors.New("the signing subkey is expired")
		case !sk.Sig.FlagsValid || !sk.Sig.FlagSign:
			return errors.New("the subkey is not a signing subkey")
		}
		return strongKey(sk.PublicKey)
	}
	return errors.New("the signer is not a key of this entity")
}

// strongKey accepts RSA of at least 2048 bits and the elliptic-curve algorithms,
// and nothing else: DSA and short RSA keys are not a basis for recording a digest.
func strongKey(k *packet.PublicKey) error {
	switch k.PubKeyAlgo {
	case packet.PubKeyAlgoRSA, packet.PubKeyAlgoRSASignOnly:
		if bits, err := k.BitLength(); err != nil || bits < 2048 {
			return fmt.Errorf("the key is RSA of %d bits, under the 2048 required", bits)
		}
	case packet.PubKeyAlgoECDSA, packet.PubKeyAlgoEdDSA, packet.PubKeyAlgoEd25519, packet.PubKeyAlgoEd448:
	default:
		return fmt.Errorf("the key algorithm %d is not accepted (DSA and the like)", k.PubKeyAlgo)
	}
	return nil
}

// parseDetachedSigs is EVERY signature packet of a binary or ASCII-armoured
// detached signature, each of which must name an issuer key id. A verifier
// may act on any one of them, so a caller judges all and not the first.
func parseDetachedSigs(sig []byte) ([]*packet.Signature, error) {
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
	var sigs []*packet.Signature
	for {
		p, err := r.Next()
		if err != nil {
			break
		}
		if s, ok := p.(*packet.Signature); ok {
			if s.IssuerKeyId == nil {
				return nil, errors.New("a signature names no issuer key id")
			}
			sigs = append(sigs, s)
		}
	}
	if len(sigs) == 0 {
		return nil, why
	}
	return sigs, nil
}
