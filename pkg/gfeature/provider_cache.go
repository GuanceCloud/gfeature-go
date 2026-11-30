package gfeature

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var errCacheChanged = errors.New("cache changed while reading")

func (p *Provider) snapshotFromCache(ctx context.Context) *Snapshot {
	if p.config.CacheDir == "" {
		return p.currentSnapshot()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := p.acquireRefresh(ctx); err != nil {
		return p.currentSnapshot()
	}
	defer p.releaseRefresh()
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if err := p.syncSnapshotCacheState(); err != nil {
		p.logger.Warn("gfeature cache rejected", "error", err)
		return nil
	}
	if p.revoked || p.cacheFault {
		return nil
	}
	state := p.cacheState
	var snapshot Snapshot
	var loadedAt time.Time
	var lastErr error
	for attempts := 0; attempts < 32; attempts++ {
		var err error
		snapshot, loadedAt, err = p.newestCacheSnapshot()
		if errors.Is(err, errCacheChanged) {
			lastErr = err
			select {
			case <-ctx.Done():
				return p.currentSnapshot()
			default:
				continue
			}
		}
		if err != nil {
			if !os.IsNotExist(err) {
				p.logger.Warn("gfeature cache rejected", "error", err)
			}
			return p.currentSnapshot()
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		p.logger.Warn("gfeature cache rejected", "error", lastErr)
		return p.currentSnapshot()
	}
	if err := p.checkAndAdvanceSnapshot(ctx, snapshot); err != nil {
		p.logger.Warn("gfeature cached snapshot rejected by revision guard", "error", err)
		return p.currentSnapshot()
	}
	if err := p.syncSnapshotCacheState(); err != nil {
		p.logger.Warn("gfeature cache rejected", "error", err)
		return nil
	}
	if state != p.cacheState {
		return p.currentSnapshot()
	}
	if err := p.publishCacheVersion(snapshot, loadedAt); err != nil {
		p.logger.Warn("gfeature cache migration failed", "error", err)
		return p.currentSnapshot()
	}
	p.lifecycleMu.RLock()
	defer p.lifecycleMu.RUnlock()
	if p.closed {
		return p.currentSnapshot()
	}
	p.mu.Lock()
	if p.snapshot != nil && p.snapshot.Revision >= snapshot.Revision {
		current := *p.snapshot
		p.mu.Unlock()
		return &current
	}
	p.snapshot = &snapshot
	p.loadedAt = loadedAt
	p.source = SnapshotSourceCache
	p.blocked = false
	p.mu.Unlock()
	return &snapshot
}

func (p *Provider) newestCacheSnapshot() (Snapshot, time.Time, error) {
	config, state := p.cacheConfig()
	path, fingerprint, versionRevision, versionErr := newestVersionedCachePath(config)
	var best cachedCandidate
	if versionErr == nil && versionRevision > state.emptyRevision {
		candidate, loadedAt, err := p.readCacheSnapshot(path, fingerprint)
		if os.IsNotExist(err) {
			return Snapshot{}, time.Time{}, errCacheChanged
		}
		if err != nil {
			return Snapshot{}, time.Time{}, err
		}
		if candidate.Revision != versionRevision {
			return Snapshot{}, time.Time{}, rejectCache(fmt.Errorf("cache revision filename mismatch"))
		}
		current, err := cacheSelectionCurrent(config, path, fingerprint, versionRevision)
		if os.IsNotExist(err) || (err == nil && !current) {
			return Snapshot{}, time.Time{}, errCacheChanged
		}
		if err != nil {
			return Snapshot{}, time.Time{}, err
		}
		best.snapshot, best.at = candidate, loadedAt
	} else if versionErr != nil && !os.IsNotExist(versionErr) {
		var conflict *cacheRevisionConflictError
		if !errors.As(versionErr, &conflict) {
			return Snapshot{}, time.Time{}, versionErr
		}
		if conflict.revision > state.emptyRevision {
			best.conflict = conflict.revision
		}
	}
	base := filepath.Join(config.CacheDir, cacheName(config.Project, config.Environment))
	candidate, at, err := p.readCacheSnapshot(base, "")
	if err == nil {
		if candidate.Revision > state.emptyRevision {
			if err := best.consider(candidate, at); err != nil {
				return Snapshot{}, time.Time{}, err
			}
		}
	} else if !os.IsNotExist(err) && best.snapshot.Revision == 0 {
		return Snapshot{}, time.Time{}, err
	}
	if err := p.includeLegacyCache(config, state.emptyRevision, &best); err != nil {
		return Snapshot{}, time.Time{}, err
	}
	if best.conflict > 0 && best.conflict >= best.snapshot.Revision {
		return Snapshot{}, time.Time{}, &cacheRevisionConflictError{revision: best.conflict}
	}
	if best.snapshot.Revision == 0 {
		return Snapshot{}, time.Time{}, os.ErrNotExist
	}
	return best.snapshot, best.at, nil
}

func (p *Provider) readCacheSnapshot(path, expectedFingerprint string) (Snapshot, time.Time, error) {
	linkInfo, err := os.Lstat(path)
	if err != nil {
		return Snapshot{}, time.Time{}, err
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		return Snapshot{}, time.Time{}, fmt.Errorf("cache path must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return Snapshot{}, time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, time.Time{}, fmt.Errorf("cache path must be a regular file")
	}
	if info.Size() > p.config.MaxPayloadBytes {
		return Snapshot{}, time.Time{}, rejectCache(fmt.Errorf("cache exceeds %d bytes", p.config.MaxPayloadBytes))
	}
	var snapshot Snapshot
	if err := decodeJSONLimit(file, p.config.MaxPayloadBytes, &snapshot); err != nil {
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			return Snapshot{}, time.Time{}, err
		}
		return Snapshot{}, time.Time{}, rejectCache(err)
	}
	if err := p.validateSnapshot(snapshot); err != nil {
		return Snapshot{}, time.Time{}, rejectCache(err)
	}
	if snapshot.Project != p.config.Project || snapshot.Environment != p.config.Environment {
		return Snapshot{}, time.Time{}, rejectCache(fmt.Errorf("cache snapshot scope mismatch"))
	}
	if expectedFingerprint != "" {
		fingerprint, fingerprintErr := snapshotCacheFingerprint(snapshot)
		if fingerprintErr != nil || fingerprint != expectedFingerprint {
			return Snapshot{}, time.Time{}, rejectCache(fmt.Errorf("cache fingerprint mismatch"))
		}
	}
	loadedAt := info.ModTime()
	if snapshot.GeneratedAt != "" {
		if generatedAt, parseErr := time.Parse(time.RFC3339, snapshot.GeneratedAt); parseErr == nil && generatedAt.Before(loadedAt) {
			loadedAt = generatedAt
		}
	}
	if expectedFingerprint != "" {
		loadedAt, err = oldestCacheVersionTime(path, loadedAt)
		if err != nil {
			return Snapshot{}, time.Time{}, err
		}
	}
	return snapshot, loadedAt, nil
}

func (p *Provider) saveCache(snapshot Snapshot) {
	config, state := p.cacheConfig()
	if config.CacheDir == "" || snapshot.Revision <= state.emptyRevision {
		return
	}
	if err := p.validateSnapshot(snapshot); err != nil || snapshot.Project != p.config.Project || snapshot.Environment != p.config.Environment {
		if err == nil {
			err = fmt.Errorf("snapshot cache scope mismatch")
		}
		p.logger.Warn("gfeature cache candidate rejected", "error", err)
		return
	}
	if err := os.MkdirAll(config.CacheDir, 0o750); err != nil {
		p.logger.Warn("gfeature cache directory creation failed", "error", err)
		return
	}
	if err := p.pruneRejectedCacheEntries(); err != nil {
		p.logger.Warn("gfeature rejected cache cleanup failed", "error", err)
		return
	}
	var existing Snapshot
	var existingAt time.Time
	var existingErr error
	for attempts := 0; attempts < 32; attempts++ {
		existing, existingAt, existingErr = p.newestCacheSnapshot()
		if !errors.Is(existingErr, errCacheChanged) {
			break
		}
	}
	if existingErr == nil {
		if err := p.publishCacheVersion(existing, existingAt); err != nil {
			p.logger.Warn("gfeature cache migration failed", "error", err)
			return
		}
		if existing.Revision > snapshot.Revision {
			return
		}
		if existing.Revision == snapshot.Revision {
			if !sameRevisionSnapshot(existing, snapshot) {
				p.logger.Warn("gfeature cache write blocked", "error", fmt.Sprintf("cache revision %d has conflicting immutable content", snapshot.Revision))
			}
			return
		}
	} else {
		var conflict *cacheRevisionConflictError
		if os.IsNotExist(existingErr) {
			// No prior cache exists.
		} else if errors.As(existingErr, &conflict) && snapshot.Revision > conflict.revision {
			// A strictly newer verified snapshot supersedes a valid cache conflict.
		} else {
			p.logger.Warn("gfeature cache write blocked", "error", existingErr)
			return
		}
	}
	if err := p.publishCacheVersion(snapshot, time.Time{}); err != nil {
		p.logger.Warn("gfeature cache write failed", "error", err)
	}
}

func cacheName(project, environment string) string {
	return fmt.Sprintf("%x.json", sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(project), project, environment))))
}

func legacyCacheName(project, environment string) string {
	safe := func(value string) string {
		value = strings.ReplaceAll(value, "/", "_")
		value = strings.ReplaceAll(value, "\\", "_")
		return strings.ReplaceAll(value, "..", "_")
	}
	return safe(project) + "-" + safe(environment) + ".json"
}
