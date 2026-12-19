package fetch

import (
	"bytes"
	"crypto"
	"crypto/dsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// gnuFixture serves a GNU source and its detached signature from a TLS "mirror"
// while ftp.gnu.org times out, with a keyring generated here (never the real
// one) installed as the committed keyring and its signer declared for grep.
type gnuFixture struct {
	signer  *openpgp.Entity
	tarball []byte
	sig     []byte
	served  map[string][]byte
	log     *strings.Builder
}

func mustEntity(t *testing.T, cfg *packet.Config) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity("GNU test maintainer", "", "m@example.org", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func fprOf(e *openpgp.Entity) string { return fmt.Sprintf("%X", e.PrimaryKey.Fingerprint) }

// installRing makes the entities the embedded keyring, pins its digest, and
// declares pin as the signer of grep. Everything is restored at cleanup.
func installRing(t *testing.T, pin string, ring ...*openpgp.Entity) {
	t.Helper()
	var b bytes.Buffer
	for _, e := range ring {
		if err := e.Serialize(&b); err != nil {
			t.Fatal(err)
		}
	}
	oldRing, oldSum, oldSigners := gnuKeyring, gnuKeyringSHA256, gnuSigners
	gnuKeyring, gnuKeyringSHA256 = b.Bytes(), sha256Hex(b.Bytes())
	gnuSigners = map[string][]string{"grep": {pin}}
	t.Cleanup(func() { gnuKeyring, gnuKeyringSHA256, gnuSigners = oldRing, oldSum, oldSigners })
}

// forceFallback makes the whole-ring parse fail, so readKeyring takes the walk
// that reads only the named entity (keyByFingerprint), as it must for the real
// GNU keyring, which does not parse whole.
func forceFallback(t *testing.T) {
	t.Helper()
	old := pgpReadKeyRing
	pgpReadKeyRing = func(io.Reader) (openpgp.EntityList, error) { return nil, errors.New("forced: not parseable whole") }
	t.Cleanup(func() { pgpReadKeyRing = old })
}

// eachRingMode runs body once reading the ring whole and once through the
// single-entity fallback.
func eachRingMode(t *testing.T, body func(t *testing.T)) {
	t.Run("whole ring", body)
	t.Run("fallback walk", func(t *testing.T) { forceFallback(t); body(t) })
}

func newGNUFixture(t *testing.T) *gnuFixture {
	t.Helper()
	return newGNUFixtureWith(t, mustEntity(t, nil), nil, nil)
}

// newGNUFixtureWith signs with e under signCfg, then lets mutate change e (revoke
// it, say), and installs e as the keyring and the declared signer.
func newGNUFixtureWith(t *testing.T, e *openpgp.Entity, signCfg *packet.Config, mutate func(*openpgp.Entity)) *gnuFixture {
	t.Helper()
	f := &gnuFixture{signer: e, tarball: []byte(gzMagic + "genuine source bytes")}
	f.sig = f.sign(t, e, f.tarball, signCfg)
	if mutate != nil {
		mutate(e)
	}
	installRing(t, fprOf(e), e)
	f.served = map[string][]byte{"/gnu/grep/grep-3.12.tar.gz": f.tarball, "/gnu/grep/grep-3.12.tar.gz.sig": f.sig}

	srv := tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := f.served[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	f.log = guardEnv(t, srv.URL)
	DeclarePin(gnuTarball, "") // discovery: nothing is pinned
	httpGet = func(string) (*http.Response, error) { return nil, dialTimeout() }
	return f
}

func (f *gnuFixture) sign(t *testing.T, e *openpgp.Entity, data []byte, cfg *packet.Config) []byte {
	t.Helper()
	var sig bytes.Buffer
	if err := openpgp.DetachSign(&sig, e, bytes.NewReader(data), cfg); err != nil {
		t.Fatal(err)
	}
	return sig.Bytes()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func wantRefusal(t *testing.T, f *gnuFixture, want string) {
	t.Helper()
	// A panic is reported as an assertion, so a guard whose removal crashes the
	// code after it is still held by a test that says what the guard is for.
	var (
		path, digest string
		err          error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("PANIC instead of a refusal mentioning %q: %v", want, r)
			}
		}()
		path, digest, err = DownloadChecked(gnuTarball)
	}()
	if err == nil {
		os.Remove(path)
		t.Fatalf("accepted, want a refusal mentioning %q", want)
	}
	if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), GNUSigUnverifiedCode) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED mentioning %q", err, want)
	}
	if path != "" || digest != "" {
		t.Errorf("a refused source returned path=%q digest=%q", path, digest)
	}
}

func wantAccepted(t *testing.T, f *gnuFixture) {
	t.Helper()
	path, digest, err := DownloadChecked(gnuTarball)
	if err != nil {
		t.Fatalf("DownloadChecked: %v", err)
	}
	defer os.Remove(path)
	if digest != sha256Hex(f.tarball) {
		t.Errorf("digest %s, want the sha256 of the fetched bytes %s", digest, sha256Hex(f.tarball))
	}
}

// A source read from a mirror with no pin is accepted in discovery mode when its
// GNU signature verifies against the declared signer, and the digest returned is
// that of the bytes fetched.
func TestDiscoveryAcceptsAGoodSignature(t *testing.T) {
	eachRingMode(t, func(t *testing.T) { wantAccepted(t, newGNUFixture(t)) })
}

func TestDiscoveryRefusesTamperedBytes(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		f := newGNUFixture(t)
		f.served["/gnu/grep/grep-3.12.tar.gz"] = []byte(gzMagic + "EVIL source bytes")
		wantRefusal(t, f, "does not verify")
	})
}

func TestDiscoveryRefusesAMissingSignature(t *testing.T) {
	f := newGNUFixture(t)
	delete(f.served, "/gnu/grep/grep-3.12.tar.gz.sig")
	wantRefusal(t, f, "no detached signature")
}

// The mirror picks the .sig, so it picks the issuer: a signature by a key that is
// in the keyring but is not the DECLARED signer is refused, and so is one by a
// key the keyring does not hold.
func TestDiscoveryRefusesASignerThatIsNotTheDeclaredOne(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		f := newGNUFixture(t)
		other := mustEntity(t, nil)
		stranger := mustEntity(t, nil)
		installRing(t, fprOf(f.signer), f.signer, other) // the ring holds both, grep declares one
		f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = f.sign(t, other, f.tarball, nil)
		wantRefusal(t, f, "neither a declared signer")
		f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = f.sign(t, stranger, f.tarball, nil)
		wantRefusal(t, f, "neither a declared signer")
	})
}

// A declared fingerprint the keyring does not hold is a refusal that says so.
func TestDiscoveryRefusesADeclaredSignerMissingFromTheKeyring(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		f := newGNUFixture(t)
		installRing(t, strings.Repeat("AB", 20), f.signer)
		wantRefusal(t, f, "neither a declared signer")
	})
}

// No declared signer, no discovery: the code and the way out are named.
func TestDiscoveryRefusesAnUndeclaredPackage(t *testing.T) {
	f := newGNUFixture(t)
	_ = f
	gnuSigners = map[string][]string{}
	_, _, err := DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSignerUnpinned) || !strings.Contains(err.Error(), GNUSignerUnpinnedCode) ||
		!strings.Contains(err.Error(), "fetch/gnu-signers.go") {
		t.Fatalf("err = %v, want GNU-SIGNER-UNPINNED naming gnu-signers.go", err)
	}
	if errors.Is(err, ErrGNUSigUnverified) {
		t.Error("an unpinned signer is its own refusal")
	}
}

func TestGNUPackage(t *testing.T) {
	for url, want := range map[string]string{
		"https://ftp.gnu.org/gnu/autoconf/autoconf-2.73.tar.xz": "autoconf",
		"https://ftp.gnu.org/gnu/gcc/gcc-14.1.0/gcc.tar.xz":     "gcc",
		"https://example.org/gnu/grep/grep.tar.gz":              "",
		"http://ftp.gnu.org/gnu/grep/grep.tar.gz":               "",
	} {
		if got := gnuPackage(url); got != want {
			t.Errorf("gnuPackage(%q) = %q, want %q", url, got, want)
		}
	}
}

// The embedded keyring must hash to the digest pinned in code.
func TestDiscoveryRefusesAKeyringThatIsNotThePinnedOne(t *testing.T) {
	f := newGNUFixture(t)
	gnuKeyringSHA256 = strings.Repeat("0", 64)
	wantRefusal(t, f, "pinned in fetch/gnudiscover.go")
}

func TestDiscoveryRefusesGarbageAndOversizeSignatures(t *testing.T) {
	f := newGNUFixture(t)
	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		"garbage":  {[]byte("not a signature"), "no OpenPGP signature packet"},
		"oversize": {bytes.Repeat([]byte{0x42}, maxGNUSig+1), "no detached signature could be read"},
	} {
		t.Run(name, func(t *testing.T) {
			f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = tc.body
			wantRefusal(t, f, tc.want)
		})
	}
}

// Key expiry is judged at the signature's time; a revocation is final at any date.
func TestDiscoveryPolicy(t *testing.T) {
	past := time.Now().Add(-2 * 365 * 24 * time.Hour)
	day := int64(24 * 60 * 60)
	for name, tc := range map[string]struct {
		entity *packet.Config
		sign   *packet.Config
		mutate func(*openpgp.Entity)
		want   string // "" = accepted
	}{
		// User decision 2026-12-19: expiry is judged at the signature's time. A key
		// that lapsed AFTER it signed still vouches; one that signed after the
		// lapse does not.
		"signed before the key expired, checked after": {
			entity: &packet.Config{Time: func() time.Time { return past }, KeyLifetimeSecs: uint32(day)},
			sign:   &packet.Config{Time: func() time.Time { return past.Add(time.Hour) }},
		},
		"revoked, no reason":   {mutate: revoker(packet.NoReason), want: "the key is revoked"},
		"revoked, superseded":  {mutate: revoker(packet.KeySuperseded), want: "the key is revoked"},
		"revoked, compromised": {mutate: revoker(packet.KeyCompromised), want: "the key is revoked"},
		"revoked, retired":     {mutate: revoker(packet.KeyRetired), want: "the key is revoked"},
		"RSA 1024":             {entity: &packet.Config{RSABits: 1024}, want: "under the 2048 required"},
		"dated in the future": {
			sign: &packet.Config{Time: func() time.Time { return time.Now().Add(48 * time.Hour) }},
			want: "in the future",
		},
		"EdDSA key":         {entity: &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519}},
		"SHA-512 signature": {sign: &packet.Config{DefaultHash: crypto.SHA512}},
	} {
		t.Run(name, func(t *testing.T) {
			eachRingMode(t, func(t *testing.T) {
				f := newGNUFixtureWith(t, mustEntity(t, tc.entity), tc.sign, tc.mutate)
				if tc.want == "" {
					wantAccepted(t, f)
					return
				}
				wantRefusal(t, f, tc.want)
			})
		})
	}
}

// go-crypto will not even make a SHA-1 signature, so the digest rule is judged
// directly: SHA-1 and MD5 are refused, the SHA-2 and SHA-3 family accepted.
func TestJudgeSignatureDigest(t *testing.T) {
	now := time.Now()
	for _, h := range []crypto.Hash{crypto.SHA1, crypto.MD5, crypto.RIPEMD160} {
		s := &packet.Signature{Hash: h, CreationTime: now}
		if err := judgeSignature(s, now); err == nil || !strings.Contains(err.Error(), "not collision resistant") {
			t.Errorf("%v: err = %v, want a refusal", h, err)
		}
	}
	for _, h := range []crypto.Hash{crypto.SHA224, crypto.SHA256, crypto.SHA384, crypto.SHA512, crypto.SHA3_256, crypto.SHA3_512} {
		if err := judgeSignature(&packet.Signature{Hash: h, CreationTime: now}, now); err != nil {
			t.Errorf("%v refused: %v", h, err)
		}
	}
}

// go-crypto will not make a signature after its key's expiry, so the rule is
// judged directly: the instant given is the signature's creation time.
func TestJudgeSignerExpiryIsJudgedAtTheSignatureTime(t *testing.T) {
	past := time.Now().Add(-2 * 365 * 24 * time.Hour)
	e := mustEntity(t, &packet.Config{Time: func() time.Time { return past }, KeyLifetimeSecs: 24 * 60 * 60})
	id := e.PrimaryKey.KeyId
	if err := judgeSigner(e, id, past.Add(time.Hour)); err != nil {
		t.Errorf("signed before the expiry: refused: %v", err)
	}
	if err := judgeSigner(e, id, past.Add(48*time.Hour)); err == nil || !strings.Contains(err.Error(), "the key is expired") {
		t.Errorf("signed after the expiry: err = %v, want the key is expired", err)
	}
	// A revocation is final whatever its date, even one made after the signature.
	r := mustEntity(t, &packet.Config{Time: func() time.Time { return past }})
	revoker(packet.KeyRetired)(r)
	if err := judgeSigner(r, r.PrimaryKey.KeyId, past.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "the key is revoked") {
		t.Errorf("revoked later than the signature: err = %v, want revoked", err)
	}
}

func revoker(reason packet.ReasonForRevocation) func(*openpgp.Entity) {
	return func(e *openpgp.Entity) {
		if err := e.RevokeKey(reason, "test", nil); err != nil {
			panic(err)
		}
	}
}

// A signing subkey of the declared primary is a valid signer.
func TestDiscoveryAcceptsASigningSubkeyOfTheDeclaredKey(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		e := mustEntity(t, nil)
		if err := e.AddSigningSubkey(nil); err != nil {
			t.Fatal(err)
		}
		f := newGNUFixtureWith(t, e, nil, nil)
		ss, err := parseDetachedSigs(f.sig)
		if err != nil {
			t.Fatal(err)
		}
		if *ss[0].IssuerKeyId == e.PrimaryKey.KeyId {
			t.Fatal("the fixture was signed by the primary key, not by the subkey it is meant to test")
		}
		wantAccepted(t, f)
	})
}

// A revoked signing subkey is refused, whatever its reason.
func TestDiscoveryRefusesARevokedSigningSubkey(t *testing.T) {
	e := mustEntity(t, nil)
	if err := e.AddSigningSubkey(nil); err != nil {
		t.Fatal(err)
	}
	f := newGNUFixtureWith(t, e, nil, func(e *openpgp.Entity) {
		// NewEntity gives an encryption subkey first; the signing one is last.
		if err := e.RevokeSubkey(&e.Subkeys[len(e.Subkeys)-1], packet.KeyRetired, "test", nil); err != nil {
			t.Fatal(err)
		}
	})
	wantRefusal(t, f, "the signing subkey is revoked")
}

// ⛔ The ACCEPTED LIMIT of the instant-of-signature decision, pinned end to end
// (review of #634, F3): a signing subkey that signed while valid and then lapsed
// is refused once the primary key was refreshed, because refreshedClock moves
// go-crypto's one clock past the lapse. It fails closed, and the message must not
// blame the mirror.
func TestDiscoveryRefusesALapsedSubkeyOnceThePrimaryWasRefreshed(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		past := time.Now().Add(-2 * 365 * 24 * time.Hour)
		at := func(d time.Duration) *packet.Config {
			return &packet.Config{Time: func() time.Time { return past.Add(d) }}
		}
		e := mustEntity(t, at(0))
		if err := e.AddSigningSubkey(&packet.Config{Time: func() time.Time { return past }, KeyLifetimeSecs: 3600}); err != nil {
			t.Fatal(err)
		}
		// THE CONTROL: the same key, never refreshed, is accepted.
		wantAccepted(t, newGNUFixtureWith(t, e, at(30*time.Minute), nil))
		f := newGNUFixtureWith(t, e, at(30*time.Minute), func(e *openpgp.Entity) {
			// The primary key is refreshed long after the subkey lapsed.
			for _, id := range e.Identities {
				id.SelfSignature.CreationTime = time.Now().Add(-time.Hour)
				if err := id.SelfSignature.SignUserId(id.UserId.Id, e.PrimaryKey, e.PrivateKey, nil); err != nil {
					t.Fatal(err)
				}
			}
		})
		ss, err := parseDetachedSigs(f.sig)
		if err != nil {
			t.Fatal(err)
		}
		if *ss[0].IssuerKeyId == e.PrimaryKey.KeyId {
			t.Fatal("the fixture was signed by the primary key, not by the subkey it is meant to test")
		}
		path, _, err := DownloadChecked(gnuTarball)
		if err == nil {
			os.Remove(path)
			t.Fatal("accepted: the refused limit is no longer refused (update the docs if this is deliberate)")
		}
		if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), "does not verify") {
			t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED, does not verify", err)
		}
		if strings.Contains(err.Error(), "A mirror may be serving") {
			t.Errorf("the refusal blames the mirror: %v", err)
		}
	})
}

// judgeSigner's remaining refusals, on entities built to carry exactly one defect.
func TestJudgeSigner(t *testing.T) {
	past := time.Now().Add(-2 * 365 * 24 * time.Hour)
	last := func(e *openpgp.Entity) uint64 { return e.Subkeys[len(e.Subkeys)-1].PublicKey.KeyId }
	expiredSub := mustEntity(t, nil)
	if err := expiredSub.AddSigningSubkey(&packet.Config{Time: func() time.Time { return past }, KeyLifetimeSecs: 3600}); err != nil {
		t.Fatal(err)
	}
	encOnly := mustEntity(t, nil)
	if err := encOnly.AddEncryptionSubkey(nil); err != nil {
		t.Fatal(err)
	}
	weakSub := mustEntity(t, nil)
	if err := weakSub.AddSigningSubkey(&packet.Config{RSABits: 1024}); err != nil {
		t.Fatal(err)
	}
	noSign := mustEntity(t, nil)
	for _, id := range noSign.Identities {
		id.SelfSignature.FlagsValid, id.SelfSignature.FlagSign = true, false
	}
	noID := mustEntity(t, nil)
	noID.Identities = nil
	now := time.Now().Add(time.Minute) // after every key above was made

	for name, tc := range map[string]struct {
		e      *openpgp.Entity
		issuer uint64
		want   string
	}{
		"expired subkey":       {expiredSub, last(expiredSub), "the signing subkey is expired"},
		"encryption subkey":    {encOnly, last(encOnly), "not a signing subkey"},
		"weak subkey":          {weakSub, last(weakSub), "under the 2048 required"},
		"primary may not sign": {noSign, noSign.PrimaryKey.KeyId, "not allowed to sign"},
		"no identity":          {noID, noID.PrimaryKey.KeyId, "no usable self-signature"},
		"other key":            {mustEntity(t, nil), 42, "not a key of this entity"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := judgeSigner(tc.e, tc.issuer, now); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// DSA is refused whatever its size.
func TestStrongKeyRefusesDSA(t *testing.T) {
	var k dsa.PrivateKey
	if err := dsa.GenerateParameters(&k.Parameters, rand.Reader, dsa.L1024N160); err != nil {
		t.Fatal(err)
	}
	if err := dsa.GenerateKey(&k, rand.Reader); err != nil {
		t.Fatal(err)
	}
	if err := strongKey(packet.NewDSAPublicKey(time.Now(), &k.PublicKey)); err == nil || !strings.Contains(err.Error(), "DSA") {
		t.Fatalf("err = %v, want a DSA refusal", err)
	}
}

// If the downloaded file cannot be reopened the refusal says so.
func TestDiscoveryRefusesAFileThatCannotBeReopened(t *testing.T) {
	newGNUFixture(t)
	err := verifyDiscovered(t.TempDir()+"/missing", gnuTarball)
	if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), "cannot be reopened") {
		t.Fatalf("err = %v", err)
	}
}

// An unpinned source above the bound is refused while it downloads.
func TestDiscoveryBoundsTheUnpinnedSource(t *testing.T) {
	f := newGNUFixture(t)
	old := MaxDiscoveredSource
	MaxDiscoveredSource = int64(len(f.tarball)) - 1
	t.Cleanup(func() { MaxDiscoveredSource = old })
	wantRefusal(t, f, "larger than")
	MaxDiscoveredSource = int64(len(f.tarball))
	wantAccepted(t, f)
}

// Outside a discovery grant a body is NOT capped: the same reader comes back,
// so a pinned download of any size is never cut short.
func TestDiscoveryBoundLeavesOtherDownloadsAlone(t *testing.T) {
	r := strings.NewReader("body")
	if got := discoveryBounded("https://example.invalid/none", r); got != io.Reader(r) {
		t.Fatalf("a download with no grant was wrapped: %T", got)
	}
	end := beginDiscovery("https://example.invalid/granted")
	defer end()
	if _, ok := discoveryBounded("https://example.invalid/granted", r).(*io.LimitedReader); !ok {
		t.Fatal("a granted download was not bounded")
	}
}

// A build has no discovery grant: an unpinned GNU URL is still never read from
// a mirror, whatever the mirror holds.
func TestBuildStillRefusesAnUnpinnedMirrorRead(t *testing.T) {
	f := newGNUFixture(t)
	if resp, err := httpGetGuarded(gnuTarball, 0); err == nil {
		resp.Body.Close()
		t.Fatal("an unpinned URL was served by the mirror")
	}
	if !strings.Contains(f.log.String(), "is not read from a GNU mirror") {
		t.Errorf("the refusal is not logged: %q", f.log.String())
	}
	if _, err := download(gnuTarball); err == nil {
		t.Fatal("a plain download of an unpinned GNU URL was served by the mirror")
	}
}

// The discovery grant lasts one download: afterwards the URL is refused again.
func TestDiscoveryGrantEnds(t *testing.T) {
	newGNUFixture(t)
	end := beginDiscovery(gnuTarball)
	if !isDiscovering(gnuTarball) {
		t.Fatal("grant not recorded")
	}
	end()
	if isDiscovering(gnuTarball) {
		t.Fatal("grant outlived its download")
	}
}

// A PINNED source read from a mirror is judged by its pin, not its signature.
func TestDownloadCheckedPinnedMirrorDigestMismatch(t *testing.T) {
	newGNUFixture(t)
	DeclarePin(gnuTarball, placeholderPin)
	if _, _, err := DownloadChecked(gnuTarball); !errors.Is(err, ErrMirrorDigestMismatch) {
		t.Fatalf("err = %v, want ErrMirrorDigestMismatch", err)
	}
}

// Each unreadable signature is refused for its own reason, so the refusal that
// names it cannot be dropped without a test noticing.
func TestParseDetachedSigRefusals(t *testing.T) {
	// A v4 binary-signature packet with empty subpacket areas: no issuer id.
	noIssuer := []byte{0x88, 0x13, 4, 0, 1, 8, 0, 6, 5, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 1}
	for name, tc := range map[string]struct {
		sig  []byte
		want string
	}{
		"garbage":    {[]byte("not a signature"), "no OpenPGP signature packet"},
		"bad armour": {[]byte("-----BEGIN PGP SIGNATURE-----"), "armour"},
		"no issuer":  {noIssuer, "no issuer key id"},
		// A valid-looking packet with an issuer is not enough: a LATER packet
		// without one is refused too, whatever the first said.
		"second has no issuer": {append(append([]byte{}, mustSigPacket(t)...), noIssuer...), "no issuer key id"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDetachedSigs(tc.sig); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// mustSigPacket is one real binary signature packet by a throwaway key.
func mustSigPacket(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := openpgp.DetachSign(&b, mustEntity(t, nil), strings.NewReader("x"), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// F1 of the zpkb#632 review: the verifier may act on ANY signature packet of the
// file, so every one is judged. A sound first packet must not vouch for a
// second made by a key that is not a declared signer, in either order.
func TestDiscoveryJudgesEverySignaturePacket(t *testing.T) {
	eachRingMode(t, func(t *testing.T) {
		f := newGNUFixture(t)
		stranger := mustEntity(t, nil)
		bad := f.sign(t, stranger, f.tarball, nil)
		good := f.sig
		both := func(a, b []byte) []byte { return append(append([]byte{}, a...), b...) }
		for name, sig := range map[string][]byte{"good then stranger": both(good, bad), "stranger then good": both(bad, good)} {
			t.Run(name, func(t *testing.T) {
				f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = sig
				wantRefusal(t, f, "neither a declared signer")
			})
		}
		// Two sound signatures by the declared signer are accepted.
		f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = both(good, f.sign(t, f.signer, f.tarball, nil))
		wantAccepted(t, f)
	})
}

// Each packet's own defects are judged too: a second signature dated in the
// future is refused although the first is sound.
func TestDiscoveryJudgesTheSecondPacketsDate(t *testing.T) {
	f := newGNUFixture(t)
	future := f.sign(t, f.signer, f.tarball, &packet.Config{Time: func() time.Time { return time.Now().Add(48 * time.Hour) }})
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = append(append([]byte{}, f.sig...), future...)
	wantRefusal(t, f, "in the future")
}

// F1, second half: a primary key whose self-signature carries no key-flags
// subpacket is refused as a signer. RFC 4880 section 5.2.3.21 (opened
// 2026-12-18): "If a list is shorter than an implementation expects, the
// unstated flags are considered to be zero", and no default is stated for a
// missing list, so a flagless key is granted no sign bit.
func TestJudgeSignerRefusesAPrimaryWithoutKeyFlags(t *testing.T) {
	e := mustEntity(t, nil)
	for _, id := range e.Identities {
		id.SelfSignature.FlagsValid = false
	}
	err := judgeSigner(e, e.PrimaryKey.KeyId, time.Now().Add(time.Minute))
	if err == nil || !strings.Contains(err.Error(), "no key flags") {
		t.Fatalf("err = %v, want a refusal naming the missing key flags", err)
	}
}

// The refusal for a package with no declared signer names who the .sig says
// signed it, so the release announcement can be found; it declares nothing.
func TestUnpinnedRefusalNamesTheSignatureIssuer(t *testing.T) {
	f := newGNUFixture(t)
	gnuSigners = map[string][]string{}
	_, _, err := DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSignerUnpinned) {
		t.Fatalf("err = %v, want ErrGNUSignerUnpinned", err)
	}
	ss, perr := parseDetachedSigs(f.sig)
	if perr != nil {
		t.Fatal(perr)
	}
	if want := fmt.Sprintf("key id %016X", *ss[0].IssuerKeyId); !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to name %s", err, want)
	}
	// An unreadable .sig leaves the message without that clause, and still refuses.
	delete(f.served, "/gnu/grep/grep-3.12.tar.gz.sig")
	_, _, err = DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSignerUnpinned) || strings.Contains(err.Error(), "its .sig names") {
		t.Fatalf("err = %v", err)
	}
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = []byte("not a signature")
	_, _, err = DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSignerUnpinned) || strings.Contains(err.Error(), "its .sig names") {
		t.Fatalf("err = %v", err)
	}
}

// An ASCII-armoured signature names its issuer too, and discovery accepts it.
func TestDiscoveryAcceptsAnArmouredSignature(t *testing.T) {
	f := newGNUFixture(t)
	var armoured bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&armoured, f.signer, bytes.NewReader(f.tarball), nil); err != nil {
		t.Fatal(err)
	}
	ss, err := parseDetachedSigs(armoured.Bytes())
	if err != nil || len(ss) != 1 {
		t.Fatalf("parseDetachedSigs: %d signature(s), %v", len(ss), err)
	}
	if *ss[0].IssuerKeyId != f.signer.PrimaryKey.KeyId {
		t.Errorf("issuer %016X, want %016X", *ss[0].IssuerKeyId, f.signer.PrimaryKey.KeyId)
	}
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = armoured.Bytes()
	wantAccepted(t, f)
}

// The REAL committed keyring and a REAL release signature (grep-3.12.tar.xz.sig,
// made by Jim Meyering's key 155D3FC500C834486D1EEA677FD9FCCB000BEEEE on
// 2025-04-10), end to end through verifyDiscovered. The real keyring does not
// parse whole, so this is the path keyByFingerprint exists for. The tarball is
// not committed (1.8 MiB; its sha256 is 2649b27c0e90e632eadcd757be06c6e9a4f48d941de51e7c0f83ff76408a07b9),
// so bytes that do not match it must be REFUSED as not verifying - which proves
// the real key was found, judged acceptable and used, since an unknown signer
// would be refused for a different reason.
func TestRealKeyringAndRealSignature(t *testing.T) {
	const fpr = "155D3FC500C834486D1EEA677FD9FCCB000BEEEE"
	f := newGNUFixture(t)
	ring, err := os.ReadFile("gnu-keyring.gpg")
	if err != nil {
		t.Fatal(err)
	}
	real, err := os.ReadFile("testdata/grep-3.12.tar.xz.sig")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := parseDetachedSigs(real)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%d signature(s), %v", len(ss), err)
	}
	s := ss[0]
	if got := fmt.Sprintf("%016X", *s.IssuerKeyId); got != "7FD9FCCB000BEEEE" {
		t.Fatalf("issuer %s", got)
	}
	gnuKeyring, gnuKeyringSHA256 = ring, sha256Hex(ring)
	gnuSigners = map[string][]string{"grep": {fpr}}
	// The clock is the signature's day, so a key that expires later never
	// turns this test red.
	oldNow := discoveryNow
	discoveryNow = func() time.Time { return s.CreationTime.Add(24 * time.Hour) }
	t.Cleanup(func() { discoveryNow = oldNow })

	keys, scanned, err := readKeyring(ring, fpr)
	if err != nil || len(keys) != 1 || scanned < 100 {
		t.Fatalf("the real keyring: %d key(s), %d scanned, err %v; want one key reached by the walk", len(keys), scanned, err)
	}
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = real
	wantRefusal(t, f, "does not verify")

	// The same signature declared for a DIFFERENT signer is refused as such.
	gnuSigners = map[string][]string{"grep": {"82F854F3CE73174B8B63174091FCC32B6769AA64"}}
	wantRefusal(t, f, "neither a declared signer")
}

// The autoconf signer declared in gnu-signers.go is a key of the committed
// keyring: a 4096-bit RSA primary, neither expired nor revoked, with no
// signing subkey (its only subkey is an encryption one), so a release it signs
// is signed by the primary itself.
func TestDeclaredAutoconfSignerIsInTheKeyring(t *testing.T) {
	fprs := gnuSigners["autoconf"]
	if len(fprs) != 1 {
		t.Fatalf("autoconf declares %d signers", len(fprs))
	}
	keys, _, err := readKeyring(gnuKeyring, fprs[0])
	if err != nil || len(keys) != 1 {
		t.Fatalf("the declared key is not in the keyring: %d keys, %v", len(keys), err)
	}
	e := keys[0]
	if err := judgeSigner(e, e.PrimaryKey.KeyId, time.Now()); err != nil {
		t.Errorf("the declared autoconf signer is not acceptable now: %v", err)
	}
	if fmt.Sprintf("%016X", e.PrimaryKey.KeyId) != "91FCC32B6769AA64" {
		t.Errorf("key id %016X", e.PrimaryKey.KeyId)
	}
}

// The signature cap is a bound with an edge: max bytes pass, max+1 is refused.
func TestFirstSignatureMaxEdge(t *testing.T) {
	guardEnv(t, "off")
	for n, wantErr := range map[int]bool{maxGNUSig - 1: false, maxGNUSig: false, maxGNUSig + 1: true} {
		body := strings.Repeat("x", n)
		httpGet = func(string) (*http.Response, error) { return okBody(body), nil }
		_, got, err := firstSignatureMax([]string{gnuTarball + ".sig"}, maxGNUSig)
		if (err != nil) != wantErr || (err == nil && len(got) != n) {
			t.Errorf("len %d: err=%v got %d bytes, wantErr=%v", n, err, len(got), wantErr)
		}
	}
}

// The embedded keyring is the file whose digest the code pins and whose
// provenance gnu-keyring.SOURCE records.
func TestEmbeddedKeyringIsThePinnedOne(t *testing.T) {
	real, err := os.ReadFile("gnu-keyring.gpg")
	if err != nil {
		t.Fatal(err)
	}
	const pinned = "4ca09b53f83528ed6b73d2e212f03f659fedc7e16da6369f0ae7b6da5c0acf82"
	if got := sha256Hex(real); got != pinned {
		t.Fatalf("gnu-keyring.gpg hashes to %s; this test and gnuKeyringSHA256 pin %s", got, pinned)
	}
	if gnuKeyringSHA256 != pinned {
		t.Errorf("gnuKeyringSHA256 = %s, want %s", gnuKeyringSHA256, pinned)
	}
	src, err := os.ReadFile("gnu-keyring.SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "sha256: "+pinned) {
		t.Errorf("gnu-keyring.SOURCE does not record sha256 %s", pinned)
	}
}
