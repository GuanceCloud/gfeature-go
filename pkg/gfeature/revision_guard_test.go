package gfeature

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"
)

type memoryRevisionGuard struct {
	mu         sync.Mutex
	checkpoint SnapshotCheckpoint
	failure    error
}

func (g *memoryRevisionGuard) CheckAndAdvance(ctx context.Context, next SnapshotCheckpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return g.failure
	}
	current := g.checkpoint
	if current.Revision > next.Revision {
		return errors.New("snapshot revision regressed")
	}
	if current.Revision == next.Revision && current.Revision != 0 && current.Fingerprint != next.Fingerprint {
		return errors.New("snapshot revision changed immutable content")
	}
	if next.Revision > current.Revision {
		g.checkpoint = next
	}
	return nil
}

func TestSnapshotCheckpointUsesSharedJCSFingerprint(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("..", "..", "testdata", "integrity-v1", "vector.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Snapshot         json.RawMessage `json:"snapshot"`
		ExpectedChecksum string          `json:"expectedChecksum"`
	}
	if err := json.Unmarshal(payload, &vector); err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(vector.Snapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := checkpointForSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Fingerprint != vector.ExpectedChecksum {
		t.Fatalf("fingerprint = %s, want %s", checkpoint.Fingerprint, vector.ExpectedChecksum)
	}
}

func TestSnapshotRevisionGuardBlocksReplayAndStoreFailure(t *testing.T) {
	current := testSnapshot()
	current.Revision = 8
	current.ETag = "snapshot-8"
	highWater, err := checkpointForSnapshot(current)
	if err != nil {
		t.Fatal(err)
	}
	guard := &memoryRevisionGuard{checkpoint: highWater}
	replayed := testSnapshot()
	replayed.Revision = 7
	replayed.ETag = "snapshot-7"
	provider, err := newTestProvider(Config{
		Project: replayed.Project, Environment: replayed.Environment,
		InitialSnapshot: &replayed, SnapshotRevisionGuard: guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil || !strings.Contains(err.Error(), "revision guard") {
		t.Fatalf("Init() replay error = %v", err)
	}
	conflict := current
	conflict.Flags = make(map[string]Flag, len(current.Flags))
	for key, flag := range current.Flags {
		conflict.Flags[key] = flag
	}
	changed := conflict.Flags["disabled"]
	changed.Variants = map[string]any{"on": "on", "off": "different"}
	conflict.Flags["disabled"] = changed
	provider, err = newTestProvider(Config{
		Project: conflict.Project, Environment: conflict.Environment,
		InitialSnapshot: &conflict, SnapshotRevisionGuard: guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil || !strings.Contains(err.Error(), "immutable content") {
		t.Fatalf("Init() conflict error = %v", err)
	}

	guard.failure = errors.New("checkpoint store unavailable")
	provider, err = newTestProvider(Config{
		Project: current.Project, Environment: current.Environment,
		InitialSnapshot: &current, SnapshotRevisionGuard: guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil || !strings.Contains(err.Error(), "checkpoint store unavailable") {
		t.Fatalf("Init() store error = %v", err)
	}
}

func TestSnapshotRevisionGuardAdvancesBeforeCacheInstall(t *testing.T) {
	directory := t.TempDir()
	snapshot := testSnapshot()
	writer, err := newTestProvider(Config{
		Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory,
	})
	if err != nil {
		t.Fatal(err)
	}
	writer.saveCache(withSnapshotChecksum(t, snapshot))
	guard := &memoryRevisionGuard{}
	reader, err := newTestProvider(Config{
		Project: snapshot.Project, Environment: snapshot.Environment, CacheDir: directory,
		SnapshotRevisionGuard: guard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	if guard.checkpoint.Revision != snapshot.Revision {
		t.Fatalf("guard revision = %d, want %d", guard.checkpoint.Revision, snapshot.Revision)
	}
}

func TestSnapshotRevisionGuardRejectsRemoteMode(t *testing.T) {
	_, err := newTestProvider(Config{
		Project: "demo", Environment: "test", Endpoint: "https://flags.example.test",
		Mode: ModeRemoteOFREP, SnapshotRevisionGuard: &memoryRevisionGuard{},
	})
	if err == nil || !strings.Contains(err.Error(), "only supported in local snapshot mode") {
		t.Fatalf("newTestProvider() error = %v", err)
	}
}
