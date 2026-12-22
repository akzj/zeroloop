package centersecret

import (
	"crypto/ecdh"
	"crypto/rand"
	"testing"
)

func TestEdgeEnvelopeRequiresRecipientAndScope(t *testing.T) {
	executor, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	service, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{JobID: "job-a", Purpose: Input, Ref: "input-a"}
	env, err := SealEdge(scope, []byte("fixture"), executor.PublicKey(), service.PublicKey())
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []*ecdh.PrivateKey{executor, service} {
		keys := map[string]*ecdh.PrivateKey{KeyID(key.PublicKey().Bytes()): key}
		plain, err := OpenEdge(scope, env, keys)
		if err != nil || string(plain) != "fixture" {
			t.Fatalf("open: %q %v", plain, err)
		}
		for _, invalid := range []Scope{
			{JobID: "job-b", Purpose: Input, Ref: "input-a"},
			{JobID: "job-a", Purpose: Snapshot, Ref: "input-a"},
			{JobID: "job-a", Purpose: Input, Ref: "input-b"},
		} {
			if _, err := OpenEdge(invalid, env, keys); err == nil {
				t.Fatal("accepted envelope in a different scope")
			}
		}
		changed := env.Clone()
		changed.Ciphertext[0] ^= 1
		if _, err := OpenEdge(scope, changed, keys); err == nil {
			t.Fatal("accepted modified ciphertext")
		}
	}
	if _, err := OpenEdge(scope, env, nil); err == nil {
		t.Fatal("opened envelope without a recipient key")
	}
}
