package gfeature

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSignedSnapshotCacheSerializationPreservesOriginalDocument(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "integrity-v1", "cache-roundtrip.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Cache           struct{ ScopeName, LegacyNode string } `json:"cache"`
		KeyID           string                                 `json:"keyId"`
		PublicKeyBase64 string                                 `json:"publicKeyBase64"`
		Snapshot        Snapshot                               `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	publicKey, err := base64.StdEncoding.DecodeString(vector.PublicKeyBase64)
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]ed25519.PublicKey{vector.KeyID: publicKey}
	if err := vector.Snapshot.VerifyIntegrity(trusted, true); err != nil {
		t.Fatalf("verify source: %v", err)
	}
	cached, err := vector.Snapshot.Document()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cached, []byte(`"segments": {}`)) && !bytes.Contains(cached, []byte(`"segments":{}`)) {
		t.Fatalf("cache serialization removed signed empty segments: %s", cached)
	}
	var restored Snapshot
	if err := json.Unmarshal(cached, &restored); err != nil {
		t.Fatal(err)
	}
	if err := restored.VerifyIntegrity(trusted, true); err != nil {
		t.Fatalf("verify restored cache: %v", err)
	}

	dir := t.TempDir()
	oldName := "integrity-test.json.revision-1-" + vector.Cache.LegacyNode + ".json"
	if err := os.WriteFile(filepath.Join(dir, oldName), cached, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := NewProvider(Config{Project: "integrity", Environment: "test", CacheDir: dir, TrustedSigningKeys: trusted, RequireSignedSnapshots: true})
	if err != nil {
		t.Fatal(err)
	}
	if s := p.snapshotFromCache(context.Background()); s == nil || s.Revision != 1 {
		t.Fatal("could not restore legacy Node cache")
	}
	newName := vector.Cache.ScopeName + ".revision-1-" + restored.Integrity.Checksum + ".json"
	if _, err := os.Stat(filepath.Join(dir, newName)); err != nil {
		t.Fatal(err)
	}
}

func TestSignedInitialSnapshotClonePreservesOriginalDocument(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "integrity-v1", "cache-roundtrip.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		KeyID           string   `json:"keyId"`
		PublicKeyBase64 string   `json:"publicKeyBase64"`
		Snapshot        Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	publicKey, err := base64.StdEncoding.DecodeString(vector.PublicKeyBase64)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := NewProvider(Config{
		Project: vector.Snapshot.Project, Environment: vector.Snapshot.Environment,
		InitialSnapshot: &vector.Snapshot, RequireSignedSnapshots: true,
		TrustedSigningKeys: map[string]ed25519.PublicKey{vector.KeyID: publicKey},
	})
	if err != nil {
		t.Fatalf("NewProvider() rejected signed initial snapshot: %v", err)
	}
	if err := provider.currentSnapshot().VerifyIntegrity(map[string]ed25519.PublicKey{vector.KeyID: publicKey}, true); err != nil {
		t.Fatalf("cloned initial snapshot failed verification: %v", err)
	}
}

func TestRevisionV1SharedVector(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "revision-v1", "vector.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Current         Snapshot `json:"current"`
		Next            Snapshot `json:"next"`
		ExpectedChanged []string `json:"expectedChanged"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	if err := vector.Current.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := vector.Next.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := changedFlagKeys(&vector.Current, &vector.Next); !reflect.DeepEqual(got, vector.ExpectedChanged) {
		t.Fatalf("changed flags = %v, want %v", got, vector.ExpectedChanged)
	}
}
