package gfeature

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type cachedCandidate struct {
	snapshot Snapshot
	at       time.Time
	conflict int64
}

func (best *cachedCandidate) consider(s Snapshot, at time.Time) error {
	if s.Revision > best.snapshot.Revision {
		best.snapshot, best.at = s, at
	} else if s.Revision == best.snapshot.Revision {
		a, err := snapshotCacheFingerprint(s)
		if err != nil {
			return err
		}
		b, err := snapshotCacheFingerprint(best.snapshot)
		if err != nil {
			return err
		}
		if a != b {
			best.conflict = max(best.conflict, s.Revision)
		}
		if at.Before(best.at) {
			best.at = at
		}
	}
	return nil
}

// Old sanitized names could belong to another scope. Import verified entries
// without deleting or rewriting any file in that shared namespace.
func (p *Provider) includeLegacyCache(config Config, floor int64, best *cachedCandidate) error {
	name := legacyCacheName(config.Project, config.Environment)
	versions, err := cacheVersionsNamed(config.CacheDir, name)
	if err != nil {
		return err
	}
	if len(name) <= 255 {
		versions = append(versions, cacheVersion{name: name})
	}
	for _, v := range versions {
		path := filepath.Join(config.CacheDir, v.name)
		candidate, stored, err := p.readCacheSnapshot(path, "")
		if err != nil {
			var rejected *cacheRejectedError
			if os.IsNotExist(err) || errors.As(err, &rejected) {
				continue
			}
			return err
		}
		if candidate.Revision <= floor {
			continue
		}
		if v.revision != 0 {
			if candidate.Revision != v.revision || !matchesLegacyCacheFingerprint(candidate, v.fingerprint) {
				continue
			}
			stored, err = oldestCacheVersionTime(path, stored)
			if err != nil {
				return err
			}
		}
		if err := best.consider(candidate, stored); err != nil {
			return err
		}
	}
	return nil
}

func matchesLegacyCacheFingerprint(s Snapshot, fingerprint string) bool {
	s = s.UnsignedCopy()
	encoded, err := json.Marshal(s)
	if err != nil {
		return false
	}
	if fmt.Sprintf("%x", sha256.Sum256(encoded)) == fingerprint {
		return true
	}
	// The legacy Node writer used JCS on the same normalized schema.
	canonical, err := snapshotCacheFingerprint(s)
	return err == nil && canonical == fingerprint
}
