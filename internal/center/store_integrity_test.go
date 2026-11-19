package center

import (
	"crypto/ed25519"
	"crypto/rand"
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
	trusted := map[string]ed25519.PublicKey{"primary": publicKey}
	initial := store.Snapshot()
	if err := initial.VerifyIntegrity(trusted, true); err != nil {
		t.Fatalf("initial signature error = %v", err)
	}
	published, err := store.Publish()
	if err != nil {
		t.Fatal(err)
	}
	if published.Revision != initial.Revision+1 {
		t.Fatalf("published revision = %d", published.Revision)
	}
	if err := published.VerifyIntegrity(trusted, true); err != nil {
		t.Fatalf("published signature error = %v", err)
	}
}
