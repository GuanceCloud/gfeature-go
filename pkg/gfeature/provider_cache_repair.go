package gfeature

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type cacheRejectedError struct{ cause error }

func (e *cacheRejectedError) Error() string { return e.cause.Error() }
func (e *cacheRejectedError) Unwrap() error { return e.cause }

func rejectCache(cause error) error { return &cacheRejectedError{cause: cause} }

func (p *Provider) pruneRejectedCacheEntries() error {
	config, _ := p.cacheConfig()
	versions, err := cacheVersions(config)
	if err != nil {
		return err
	}
	for _, version := range versions {
		path := filepath.Join(config.CacheDir, version.name)
		if err := p.pruneRejectedCachePath(path, version.fingerprint, version.revision); err != nil {
			return err
		}
	}
	legacy := filepath.Join(config.CacheDir, cacheName(config.Project, config.Environment))
	return p.pruneRejectedCachePath(legacy, "", 0)
}

func (p *Provider) pruneRejectedCachePath(path, fingerprint string, revision int64) error {
	snapshot, _, err := p.readCacheSnapshot(path, fingerprint)
	if err == nil && revision > 0 && snapshot.Revision != revision {
		err = rejectCache(errors.New("cache revision filename mismatch"))
	}
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	var rejected *cacheRejectedError
	if !errors.As(err, &rejected) {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if fingerprint == "" {
		return nil
	}
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := filepath.Base(path) + ".age-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
