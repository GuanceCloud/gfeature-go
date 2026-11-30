package gfeature

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type cacheVersion struct {
	name        string
	revision    int64
	fingerprint string
}

type cacheRevisionConflictError struct{ revision int64 }

func (e *cacheRevisionConflictError) Error() string {
	return fmt.Sprintf("cache revision %d has conflicting immutable content", e.revision)
}

func newestVersionedCachePath(config Config) (string, string, int64, error) {
	versions, err := cacheVersions(config)
	if err != nil {
		return "", "", 0, err
	}
	if len(versions) == 0 {
		return "", "", 0, os.ErrNotExist
	}
	newest := highestCacheRevision(versions)
	var selected *cacheVersion
	for index := range versions {
		if versions[index].revision != newest {
			continue
		}
		if selected != nil {
			return "", "", newest, &cacheRevisionConflictError{revision: newest}
		}
		selected = &versions[index]
	}
	return filepath.Join(config.CacheDir, selected.name), selected.fingerprint, newest, nil
}

func cacheSelectionCurrent(config Config, path, fingerprint string, revision int64) (bool, error) {
	currentPath, currentFingerprint, currentRevision, err := newestVersionedCachePath(config)
	if err != nil {
		return false, err
	}
	return currentPath == path && currentFingerprint == fingerprint && currentRevision == revision, nil
}

func cacheVersionPath(config Config, snapshot Snapshot) (string, error) {
	fingerprint, err := snapshotCacheFingerprint(snapshot)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s.revision-%d-%s.json", cacheName(config.Project, config.Environment), snapshot.Revision, fingerprint)
	return filepath.Join(config.CacheDir, name), nil
}

func cleanupCacheVersions(config Config) error {
	versions, err := cacheVersions(config)
	if err != nil || len(versions) == 0 {
		return err
	}
	newest := highestCacheRevision(versions)
	obsolete := make(map[string]struct{}, len(versions))
	for _, version := range versions {
		if version.revision < newest {
			obsolete[version.name] = struct{}{}
		}
	}
	for name := range obsolete {
		if err := os.Remove(filepath.Join(config.CacheDir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	entries, err := os.ReadDir(config.CacheDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		remove := false
		if marker := strings.LastIndex(name, ".age-"); marker >= 0 {
			_, tracked := obsolete[name[:marker]]
			_, validTime := strconv.ParseInt(name[marker+len(".age-"):], 10, 64)
			remove = tracked && validTime == nil
		}
		if !remove {
			continue
		}
		if err := os.Remove(filepath.Join(config.CacheDir, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func cacheAgeMarkerPath(versionPath string, storedAt time.Time) string {
	return fmt.Sprintf("%s.age-%d", versionPath, storedAt.UnixMilli())
}

func oldestCacheVersionTime(versionPath string, fallback time.Time) (time.Time, error) {
	entries, err := os.ReadDir(filepath.Dir(versionPath))
	if err != nil {
		return time.Time{}, err
	}
	prefix := filepath.Base(versionPath) + ".age-"
	oldest := fallback
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		millis, parseErr := strconv.ParseInt(strings.TrimPrefix(entry.Name(), prefix), 10, 64)
		if parseErr != nil {
			continue
		}
		candidate := time.UnixMilli(millis)
		if candidate.Before(oldest) {
			oldest = candidate
		}
	}
	return oldest, nil
}

func highestCacheRevision(versions []cacheVersion) int64 {
	var newest int64
	for _, version := range versions {
		if version.revision > newest {
			newest = version.revision
		}
	}
	return newest
}

func cacheVersions(config Config) ([]cacheVersion, error) {
	return cacheVersionsNamed(config.CacheDir, cacheName(config.Project, config.Environment))
}

func cacheVersionsNamed(directory, name string) ([]cacheVersion, error) {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	prefix := name + ".revision-"
	versions := make([]cacheVersion, 0, len(entries))
	for _, entry := range entries {
		if version, ok := parseCacheVersion(entry.Name(), prefix); ok && !entry.IsDir() {
			versions = append(versions, version)
		}
	}
	return versions, nil
}

func parseCacheVersion(name, prefix string) (cacheVersion, bool) {
	body, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return cacheVersion{}, false
	}
	body, ok = strings.CutSuffix(body, ".json")
	if !ok {
		return cacheVersion{}, false
	}
	number, fingerprint, ok := strings.Cut(body, "-")
	if !ok {
		return cacheVersion{}, false
	}
	revision, parseErr := strconv.ParseInt(number, 10, 64)
	decoded, decodeErr := hex.DecodeString(fingerprint)
	if parseErr != nil || revision < 1 || decodeErr != nil || len(decoded) != sha256.Size || fingerprint != strings.ToLower(fingerprint) {
		return cacheVersion{}, false
	}
	return cacheVersion{name: name, revision: revision, fingerprint: fingerprint}, true
}

func snapshotCacheFingerprint(snapshot Snapshot) (string, error) {
	checkpoint, err := checkpointForSnapshot(snapshot)
	return checkpoint.Fingerprint, err
}
