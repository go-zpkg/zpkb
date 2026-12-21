package fetch

import (
	"crypto"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// A user ID revoked after the signature is refused whatever its date (#634 F1),
// but an old revoked user ID beside a sound one does not refuse the key:
// go-crypto chooses the identity with the fewest revocations.
func TestJudgeSignerUserIDRevocation(t *testing.T) {
	past := time.Now().Add(-2 * 365 * 24 * time.Hour)
	at := past.Add(time.Hour)
	sole := mustEntity(t, &packet.Config{Time: func() time.Time { return past }})
	for _, id := range sole.Identities {
		id.Revocations = append(id.Revocations, &packet.Signature{})
	}
	if err := judgeSigner(sole, sole.PrimaryKey.KeyId, at); err == nil || !strings.Contains(err.Error(), "user ID is revoked") {
		t.Errorf("only user ID revoked after the signature: err = %v, want a refusal", err)
	}

	both := mustEntity(t, &packet.Config{Time: func() time.Time { return past }})
	var sound *openpgp.Identity
	for _, id := range both.Identities {
		sound = id
	}
	both.Identities["old"] = &openpgp.Identity{Name: "old", SelfSignature: sound.SelfSignature,
		Revocations: []*packet.Signature{{}}}
	both.Identities["other"] = &openpgp.Identity{Name: "other", SelfSignature: sound.SelfSignature}
	for i := 0; i < 20; i++ { // map order differs from walk to walk
		if err := judgeSigner(both, both.PrimaryKey.KeyId, at); err != nil {
			t.Fatalf("one revoked user ID beside a sound one: refused: %v", err)
		}
	}
}

// A signature whose own lifetime has ended is refused (#634 F2); the KEY's
// expiry is the only one judged at the signature's instant.
func TestJudgeSignatureOwnLifetime(t *testing.T) {
	now := time.Now()
	hour, zero := uint32(3600), uint32(0)
	old := now.Add(-2 * 365 * 24 * time.Hour)
	for name, tc := range map[string]struct {
		s       *packet.Signature
		refused bool
	}{
		"lifetime ended":    {&packet.Signature{Hash: crypto.SHA256, CreationTime: old, SigLifetimeSecs: &hour}, true},
		"still valid":       {&packet.Signature{Hash: crypto.SHA256, CreationTime: now.Add(-time.Minute), SigLifetimeSecs: &hour}, false},
		"zero is no expiry": {&packet.Signature{Hash: crypto.SHA256, CreationTime: old, SigLifetimeSecs: &zero}, false},
		"no lifetime":       {&packet.Signature{Hash: crypto.SHA256, CreationTime: old}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := judgeSignature(tc.s, now)
			if tc.refused != (err != nil) || (err != nil && !strings.Contains(err.Error(), "signature expired")) {
				t.Fatalf("err = %v, refused want %v", err, tc.refused)
			}
		})
	}
}

// The creation floor, a subkey that lapsed after signing, a refreshed key and a
// user ID without self-signature (#634 F5).
func TestJudgeSignerCreationFloorLapseAndRefresh(t *testing.T) {
	past := time.Now().Add(-2 * 365 * 24 * time.Hour)
	at := func() time.Time { return past }
	e := mustEntity(t, &packet.Config{Time: at})
	if err := e.AddSigningSubkey(&packet.Config{Time: at, KeyLifetimeSecs: 3600}); err != nil {
		t.Fatal(err)
	}
	sub := e.Subkeys[len(e.Subkeys)-1].PublicKey.KeyId
	before := past.Add(-time.Hour)
	if err := judgeSigner(e, e.PrimaryKey.KeyId, before); err == nil {
		t.Error("signature older than the primary key accepted")
	}
	if err := judgeSigner(e, sub, before); err == nil {
		t.Error("signature older than the subkey accepted")
	}
	if err := judgeSigner(e, sub, past.Add(30*time.Minute)); err != nil {
		t.Errorf("subkey that lapsed after signing: refused: %v", err)
	}
	if err := judgeSigner(e, sub, past.Add(2*time.Hour)); err == nil {
		t.Error("signature after the subkey lapsed accepted")
	}
	// A refresh makes the self-signatures newer than the signature; the key is
	// still judged at the signature's instant.
	e.PrimaryIdentity().SelfSignature.CreationTime = time.Now().Add(-time.Hour)
	if err := judgeSigner(e, e.PrimaryKey.KeyId, past.Add(time.Hour)); err != nil {
		t.Errorf("refreshed primary refused at the older signature instant: %v", err)
	}
	// An identity that carries only a revocation has no self-signature.
	bare := mustEntity(t, &packet.Config{Time: at})
	bare.PrimaryIdentity().SelfSignature = nil
	if err := judgeSigner(bare, bare.PrimaryKey.KeyId, past.Add(time.Hour)); err == nil || !strings.Contains(err.Error(), "no usable self-signature") {
		t.Errorf("identity without self-signature: err = %v", err)
	}
}
