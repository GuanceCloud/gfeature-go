package gfeature

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// SnapshotCheckpoint is the application-owned high-water mark for one
// project/environment snapshot stream. Fingerprint is the lowercase SHA-256
// digest of the RFC 8785/JCS snapshot payload with integrity removed.
type SnapshotCheckpoint struct {
	Project     string
	Environment string
	Revision    int64
	Fingerprint string
}

// SnapshotRevisionGuard must atomically compare and advance its durable
// checkpoint. Implementations must accept an identical checkpoint, reject a
// lower revision, and reject different fingerprints at the same revision. It
// must honor context cancellation and must not block indefinitely.
type SnapshotRevisionGuard interface {
	CheckAndAdvance(context.Context, SnapshotCheckpoint) error
}

func (p *Provider) checkAndAdvanceSnapshot(ctx context.Context, snapshot Snapshot) error {
	if p.config.SnapshotRevisionGuard == nil {
		return nil
	}
	checkpoint, err := checkpointForSnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("create snapshot checkpoint: %w", err)
	}
	if err := p.config.SnapshotRevisionGuard.CheckAndAdvance(ctx, checkpoint); err != nil {
		return fmt.Errorf("snapshot revision guard rejected checkpoint: %w", err)
	}
	return nil
}

func checkpointForSnapshot(snapshot Snapshot) (SnapshotCheckpoint, error) {
	payload, err := snapshot.CanonicalPayload()
	if err != nil {
		return SnapshotCheckpoint{}, err
	}
	digest := sha256.Sum256(payload)
	return SnapshotCheckpoint{
		Project:     snapshot.Project,
		Environment: snapshot.Environment,
		Revision:    snapshot.Revision,
		Fingerprint: hex.EncodeToString(digest[:]),
	}, nil
}
