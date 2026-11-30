package gfeature

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const maxRuntimeRevision = 1<<53 - 1

type snapshotCacheState struct {
	epoch         string
	emptyRevision int64
}

func (p *Provider) cacheStateDir() string {
	return filepath.Join(p.config.CacheDir, cacheName(p.config.Project, p.config.Environment)+".invalidations")
}

func (p *Provider) cacheConfig() (Config, snapshotCacheState) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.storageConfig(p.cacheState), p.cacheState
}

func (p *Provider) storageConfig(state snapshotCacheState) Config {
	config := p.config
	if config.CacheDir != "" && state.epoch != "" {
		config.CacheDir = filepath.Join(p.cacheStateDir(), state.epoch)
	}
	return config
}

func readSnapshotCacheState(directory string) (snapshotCacheState, error) {
	var state snapshotCacheState
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	epoch, err := os.ReadFile(filepath.Join(directory, "epoch"))
	if err == nil {
		state.epoch = string(epoch)
		if len(epoch) < 26 || len(epoch) > 64 || strings.ContainsFunc(state.epoch, func(c rune) bool {
			return (c < 'A' || c > 'Z') && (c < '2' || c > '7')
		}) {
			return state, fmt.Errorf("invalid snapshot cache epoch marker")
		}
	} else if !os.IsNotExist(err) {
		return state, err
	}
	for _, entry := range entries {
		if number, ok := strings.CutPrefix(entry.Name(), "empty-"); ok {
			revision, err := strconv.ParseInt(number, 10, 64)
			if entry.Type() != 0 || err != nil || revision < 1 || revision > maxRuntimeRevision {
				return state, fmt.Errorf("invalid snapshot cache empty-view marker")
			}
			state.emptyRevision = max(state.emptyRevision, revision)
		}
	}
	return state, nil
}

// Called under snapshotCommit, before issuing a request or applying its result.
// Old writers in a shared directory can only publish into their captured epoch.
func (p *Provider) syncSnapshotCacheState() error {
	if p.config.CacheDir == "" || p.cacheFault {
		return nil
	}
	state, err := readSnapshotCacheState(p.cacheStateDir())
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.blocked = true
		p.clearSnapshotLocked()
		return fmt.Errorf("read snapshot cache invalidation: %w", err)
	}
	if state == p.cacheState {
		return nil
	}
	if state.emptyRevision < p.cacheState.emptyRevision || (state.epoch == "" && p.cacheState.epoch != "") {
		p.blocked = true
		p.clearSnapshotLocked()
		return fmt.Errorf("snapshot cache invalidation disappeared")
	}
	p.generation++
	if state.epoch != p.cacheState.epoch || p.empty || (p.snapshot != nil && p.snapshot.Revision <= state.emptyRevision) {
		p.clearSnapshotLocked()
		p.blocked = true
	}
	p.cacheState = state
	return nil
}

// A marker is committed before deleting snapshot files, so a crash or an older
// writer cannot make those files eligible again.
func (p *Provider) persistSnapshotInvalidation(previous, next snapshotCacheState) error {
	if p.config.CacheDir == "" {
		return nil
	}
	dir := p.cacheStateDir()
	var err error
	if previous.epoch != next.epoch {
		err = writeSnapshotCacheMarker(dir, "epoch", next.epoch)
	} else {
		err = writeSnapshotCacheMarker(dir, "empty-"+strconv.FormatInt(next.emptyRevision, 10), "")
	}
	if err != nil {
		p.cacheFault = true
	}
	floor := next.emptyRevision
	if previous.epoch != next.epoch {
		floor = maxRuntimeRevision
	}
	return errors.Join(err, p.removeInvalidatedCache(p.storageConfig(previous), floor))
}

func writeSnapshotCacheMarker(directory, name, contents string) error {
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".marker-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(contents)
	syncErr := file.Sync()
	if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(directory, name)); err != nil {
		return err
	}
	for _, path := range []string{directory, filepath.Dir(directory)} {
		dir, err := os.Open(path)
		if err != nil {
			return err
		}
		if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) removeInvalidatedCache(config Config, floor int64) error {
	entries, err := os.ReadDir(config.CacheDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	scoped := cacheName(config.Project, config.Environment)
	legacy := legacyCacheName(config.Project, config.Environment)
	var result error
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		base, _, _ := strings.Cut(name, ".json.age-")
		if base != name {
			base += ".json"
		}
		path := filepath.Join(config.CacheDir, name)
		switch {
		case base == scoped || base == legacy || strings.HasPrefix(base, legacy+".revision-"):
			// Legacy filenames can collide. Inspect the document scope before deleting.
			file, err := os.Open(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			var snapshot Snapshot
			parseErr := decodeJSONLimit(file, config.MaxPayloadBytes, &snapshot)
			file.Close()
			if parseErr != nil || snapshot.Project != config.Project ||
				snapshot.Environment != config.Environment || snapshot.Revision > floor {
				continue
			}
		default:
			version, ok := parseCacheVersion(base, scoped+".revision-")
			if !ok || version.revision > floor {
				continue
			}
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			result = errors.Join(result, err)
		}
	}
	return result
}

func (p *Provider) clearSnapshotLocked() {
	p.snapshot = nil
	p.empty = false
	p.stale = false
	p.source = SnapshotSourceNone
	p.loadedAt = time.Time{}
	p.lastRefresh = time.Time{}
}

func (p *Provider) revokeSnapshot() error {
	return p.invalidateSnapshotCache(true)
}

func (p *Provider) blockSnapshotCache() error {
	return p.invalidateSnapshotCache(false)
}

func (p *Provider) invalidateSnapshotCache(revoked bool) error {
	p.mu.Lock()
	if revoked && p.revoked && !p.cacheFault {
		p.generation++
		p.blocked = true
		p.clearSnapshotLocked()
		p.mu.Unlock()
		return nil
	}
	previous := p.cacheState
	p.cacheState.epoch = rand.Text()
	next := p.cacheState
	p.generation++
	p.revoked = revoked
	p.blocked = true
	p.clearSnapshotLocked()
	p.mu.Unlock()
	return p.persistSnapshotInvalidation(previous, next)
}
