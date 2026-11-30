package gfeature

import (
	"fmt"
	"os"
	"time"
)

func (p *Provider) publishCacheVersion(snapshot Snapshot, modifiedAt time.Time) error {
	config, _ := p.cacheConfig()
	data, err := snapshot.Document()
	if err != nil {
		return fmt.Errorf("encode cache snapshot: %w", err)
	}
	if int64(len(data)) > p.config.MaxPayloadBytes {
		return fmt.Errorf("snapshot exceeds %d bytes", p.config.MaxPayloadBytes)
	}
	destination, err := cacheVersionPath(config, snapshot)
	if err != nil {
		return fmt.Errorf("fingerprint cache snapshot: %w", err)
	}
	anchorTime := modifiedAt
	if anchorTime.IsZero() {
		anchorTime = time.Now()
	}
	ageMarker := cacheAgeMarkerPath(destination, anchorTime)
	temporary, err := os.CreateTemp(config.CacheDir, ".gfeature-*")
	if err != nil {
		return fmt.Errorf("create cache temporary file: %w", err)
	}
	temporaryName := temporary.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temporary.Close()
		}
		_ = os.Remove(temporaryName)
	}()
	if _, err = temporary.Write(data); err != nil {
		return fmt.Errorf("write cache temporary file: %w", err)
	}
	if err = temporary.Chmod(0o640); err != nil {
		return fmt.Errorf("chmod cache temporary file: %w", err)
	}
	if !modifiedAt.IsZero() {
		if err = os.Chtimes(temporaryName, modifiedAt, modifiedAt); err != nil {
			return fmt.Errorf("preserve cache timestamp: %w", err)
		}
	}
	if err = temporary.Sync(); err != nil {
		return fmt.Errorf("sync cache temporary file: %w", err)
	}
	if err = temporary.Close(); err != nil {
		return fmt.Errorf("close cache temporary file: %w", err)
	}
	closed = true
	if err = os.Link(temporaryName, ageMarker); err != nil && !os.IsExist(err) {
		return fmt.Errorf("publish cache age marker: %w", err)
	}
	if err = os.Link(temporaryName, destination); err != nil && !os.IsExist(err) {
		return fmt.Errorf("publish cache version: %w", err)
	}
	if err = cleanupCacheVersions(config); err != nil {
		return fmt.Errorf("cleanup cache versions: %w", err)
	}
	directory, err := os.Open(config.CacheDir)
	if err != nil {
		return nil
	}
	defer directory.Close()
	if err = directory.Sync(); err != nil {
		p.logger.Debug("gfeature cache directory sync failed", "error", err)
	}
	return nil
}
