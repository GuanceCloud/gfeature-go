package center

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"testing"
)

func TestStoreSignsEveryPublishedSnapshot(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(testCenterSnapshot(), "", WithSigningKey("primary", privateKey))
	if err != nil {
		t.Fatal(err)
	}
	verify := func(checksum, signature string) {
		digest, err := hex.DecodeString(checksum)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := base64.StdEncoding.DecodeString(signature)
		if err != nil {
			t.Fatal(err)
		}
		if !ed25519.Verify(publicKey, digest, sig) {
			t.Fatal("invalid mock publisher signature")
		}
	}
	initial := store.Snapshot()
	verify(initial.Integrity.Checksum, initial.Integrity.Signature)
	published, err := store.Publish()
	if err != nil {
		t.Fatal(err)
	}
	if published.Revision != initial.Revision+1 {
		t.Fatalf("published revision = %d", published.Revision)
	}
	verify(published.Integrity.Checksum, published.Integrity.Signature)
}
