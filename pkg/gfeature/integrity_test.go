package gfeature

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
)

func TestSnapshotSealAndVerify(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := testSnapshot()
	if err := snapshot.Seal("release-2026", privateKey); err != nil {
		t.Fatalf("Seal() error = %v", err)
	}
	if snapshot.Integrity == nil || snapshot.Integrity.Canonicalization != "JCS" || snapshot.Integrity.SignatureAlgorithm != "ed25519" {
		t.Fatalf("integrity = %#v", snapshot.Integrity)
	}
	trusted := map[string]ed25519.PublicKey{"release-2026": publicKey}
	if err := snapshot.VerifyIntegrity(trusted, true); err != nil {
		t.Fatalf("VerifyIntegrity() error = %v", err)
	}
	if err := snapshot.VerifyIntegrity(map[string]ed25519.PublicKey{}, true); err == nil {
		t.Fatal("VerifyIntegrity() accepted an unknown signing key")
	}

	tampered := snapshot
	tampered.Flags = make(map[string]Flag, len(snapshot.Flags))
	for key, flag := range snapshot.Flags {
		tampered.Flags[key] = flag
	}
	flag := tampered.Flags["disabled"]
	flag.Variants = map[string]any{"on": "on", "off": "tampered"}
	tampered.Flags["disabled"] = flag
	if err := tampered.VerifyIntegrity(trusted, true); err == nil {
		t.Fatal("VerifyIntegrity() accepted tampered snapshot content")
	}
}

func TestUnsignedChecksumAndSignaturePolicy(t *testing.T) {
	snapshot := testSnapshot()
	if err := snapshot.Seal("", nil); err != nil {
		t.Fatalf("Seal() error = %v", err)
	}
	if err := snapshot.VerifyIntegrity(nil, false); err != nil {
		t.Fatalf("VerifyIntegrity() checksum error = %v", err)
	}
	if err := snapshot.VerifyIntegrity(nil, true); err == nil {
		t.Fatal("VerifyIntegrity() accepted an unsigned snapshot when signature is required")
	}
}

func TestSnapshotChecksumUsesCanonicalJSON(t *testing.T) {
	first := testSnapshot()
	firstFlag := first.Flags["disabled"]
	firstFlag.Metadata = map[string]any{"z": "last", "a": "first"}
	first.Flags["disabled"] = firstFlag

	second := testSnapshot()
	secondFlag := second.Flags["disabled"]
	secondFlag.Metadata = make(map[string]any)
	secondFlag.Metadata["a"] = "first"
	secondFlag.Metadata["z"] = "last"
	second.Flags["disabled"] = secondFlag

	if err := first.Seal("", nil); err != nil {
		t.Fatal(err)
	}
	if err := second.Seal("", nil); err != nil {
		t.Fatal(err)
	}
	if first.Integrity.Checksum != second.Integrity.Checksum {
		t.Fatalf("canonical checksums differ: %s != %s", first.Integrity.Checksum, second.Integrity.Checksum)
	}
}

func TestProviderSigningKeyRotationKeepsCurrentSnapshotTrusted(t *testing.T) {
	oldPublic, oldPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	newPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := testSnapshot()
	if err := snapshot.Seal("old", oldPrivate); err != nil {
		t.Fatal(err)
	}
	provider, err := NewProvider(Config{
		Project:                snapshot.Project,
		Environment:            snapshot.Environment,
		InitialSnapshot:        &snapshot,
		RequireSignedSnapshots: true,
		TrustedSigningKeys:     map[string]ed25519.PublicKey{"old": oldPublic},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.UpdateTrustedSigningKeys(map[string]ed25519.PublicKey{"old": oldPublic, "new": newPublic}); err != nil {
		t.Fatalf("add new key: %v", err)
	}
	if err := provider.UpdateTrustedSigningKeys(map[string]ed25519.PublicKey{"new": newPublic}); err == nil {
		t.Fatal("removed the active signing key")
	}
}
