package gfeature

import (
	"bytes"
	"context"

	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestChecksumSnapshotCacheSerializationPreservesOriginalDocument(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "integrity-v1", "checksum-roundtrip.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Cache struct{ ScopeName, LegacyNode string } `json:"cache"`

		Snapshot Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}

	if err := vector.Snapshot.VerifyIntegrity(nil, false); err != nil {
		t.Fatalf("verify source: %v", err)
	}
	cached, err := vector.Snapshot.Document()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(cached, []byte(`"segments": {}`)) && !bytes.Contains(cached, []byte(`"segments":{}`)) {
		t.Fatalf("cache serialization removed checksum empty segments: %s", cached)
	}
	var restored Snapshot
	if err := json.Unmarshal(cached, &restored); err != nil {
		t.Fatal(err)
	}
	if err := restored.VerifyIntegrity(nil, false); err != nil {
		t.Fatalf("verify restored cache: %v", err)
	}

	dir := t.TempDir()
	oldName := "integrity-test.json.revision-1-" + vector.Cache.LegacyNode + ".json"
	if err := os.WriteFile(filepath.Join(dir, oldName), cached, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := newTestProvider(Config{Project: "integrity", Environment: "test", CacheDir: dir})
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

func TestChecksumInitialSnapshotClonePreservesOriginalDocument(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "integrity-v1", "checksum-roundtrip.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Snapshot Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}

	provider, err := newTestProvider(Config{
		Project: vector.Snapshot.Project, Environment: vector.Snapshot.Environment,
		InitialSnapshot: &vector.Snapshot,
	})
	if err != nil {
		t.Fatalf("newTestProvider() rejected checksum initial snapshot: %v", err)
	}
	if err := provider.currentSnapshot().VerifyIntegrity(nil, false); err != nil {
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
