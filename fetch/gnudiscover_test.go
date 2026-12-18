package fetch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// gnuFixture serves a GNU source and its detached signature from a TLS "mirror"
// while ftp.gnu.org times out, with a keyring generated here (never the real
// one) installed as the committed keyring.
type gnuFixture struct {
	signer  *openpgp.Entity
	tarball []byte
	sig     []byte
	served  map[string][]byte
	log     *strings.Builder
}

func newGNUFixture(t *testing.T) *gnuFixture {
	t.Helper()
	e, err := openpgp.NewEntity("GNU test maintainer", "", "m@example.org", nil)
	if err != nil {
		t.Fatal(err)
	}
	var ring bytes.Buffer
	if err := e.Serialize(&ring); err != nil {
		t.Fatal(err)
	}
	oldKeyring := gnuKeyring
	gnuKeyring = ring.Bytes()
	t.Cleanup(func() { gnuKeyring = oldKeyring })

	f := &gnuFixture{signer: e, tarball: []byte(gzMagic + "genuine source bytes")}
	f.sig = f.sign(t, e, f.tarball)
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

func (f *gnuFixture) sign(t *testing.T, e *openpgp.Entity, data []byte) []byte {
	t.Helper()
	var sig bytes.Buffer
	if err := openpgp.DetachSign(&sig, e, bytes.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	return sig.Bytes()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// A source read from a mirror with no pin is accepted in discovery mode when its
// GNU signature verifies, and the digest returned is that of the bytes fetched.
func TestDiscoveryAcceptsAGoodSignature(t *testing.T) {
	f := newGNUFixture(t)
	path, digest, err := DownloadChecked(gnuTarball)
	if err != nil {
		t.Fatalf("DownloadChecked: %v", err)
	}
	defer os.Remove(path)
	if digest != sha256Hex(f.tarball) {
		t.Errorf("digest %s, want the sha256 of the fetched bytes %s", digest, sha256Hex(f.tarball))
	}
}

func TestDiscoveryRefusesTamperedBytes(t *testing.T) {
	f := newGNUFixture(t)
	f.served["/gnu/grep/grep-3.12.tar.gz"] = []byte(gzMagic + "EVIL source bytes")
	path, digest, err := DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), GNUSigUnverifiedCode) {
		t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED", err)
	}
	if path != "" || digest != "" {
		t.Errorf("a refused source returned path=%q digest=%q", path, digest)
	}
}

func TestDiscoveryRefusesAMissingSignature(t *testing.T) {
	f := newGNUFixture(t)
	delete(f.served, "/gnu/grep/grep-3.12.tar.gz.sig")
	_, _, err := DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), "no detached signature") {
		t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED about the missing signature", err)
	}
}

func TestDiscoveryRefusesAKeyOutsideTheKeyring(t *testing.T) {
	f := newGNUFixture(t)
	other, err := openpgp.NewEntity("stranger", "", "s@example.org", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = f.sign(t, other, f.tarball)
	_, _, err = DownloadChecked(gnuTarball)
	if !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), "not in the committed GNU keyring") {
		t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED naming the keyring", err)
	}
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
			if _, _, err := DownloadChecked(gnuTarball); !errors.Is(err, ErrGNUSigUnverified) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want GNU-SIG-UNVERIFIED mentioning %q", err, tc.want)
			}
		})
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
func TestSignatureIssuerRefusals(t *testing.T) {
	// A v4 binary-signature packet with empty subpacket areas: no issuer id.
	noIssuer := []byte{0x88, 0x13, 4, 0, 1, 8, 0, 6, 5, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 1}
	for name, tc := range map[string]struct {
		sig  []byte
		want string
	}{
		"garbage":    {[]byte("not a signature"), "no OpenPGP signature packet"},
		"bad armour": {[]byte("-----BEGIN PGP SIGNATURE-----"), "armour"},
		"no issuer":  {noIssuer, "no issuer key id"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := signatureIssuer(tc.sig); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// An ASCII-armoured signature names its issuer too, and discovery accepts it.
func TestDiscoveryAcceptsAnArmouredSignature(t *testing.T) {
	f := newGNUFixture(t)
	var armoured bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&armoured, f.signer, bytes.NewReader(f.tarball), nil); err != nil {
		t.Fatal(err)
	}
	id, err := signatureIssuer(armoured.Bytes())
	if err != nil {
		t.Fatalf("signatureIssuer: %v", err)
	}
	if want := fmt.Sprintf("%016X", f.signer.PrimaryKey.KeyId); id != want {
		t.Errorf("issuer %s, want %s", id, want)
	}
	f.served["/gnu/grep/grep-3.12.tar.gz.sig"] = armoured.Bytes()
	path, digest, err := DownloadChecked(gnuTarball)
	if err != nil {
		t.Fatalf("DownloadChecked: %v", err)
	}
	defer os.Remove(path)
	if digest != sha256Hex(f.tarball) {
		t.Errorf("digest %s, want %s", digest, sha256Hex(f.tarball))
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

// The embedded keyring is the file whose provenance gnu-keyring.SOURCE records.
func TestEmbeddedKeyringMatchesItsRecordedDigest(t *testing.T) {
	src, err := os.ReadFile("gnu-keyring.SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	// The embedded variable may be substituted by another test's cleanup order;
	// read the file itself.
	real, err := os.ReadFile("gnu-keyring.gpg")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "sha256: "+sha256Hex(real)) {
		t.Errorf("gnu-keyring.SOURCE does not record sha256 %s", sha256Hex(real))
	}
}
