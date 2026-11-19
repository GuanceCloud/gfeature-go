package gfeature

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func (p *Provider) snapshotState() (*Snapshot, time.Time, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snapshot == nil {
		return nil, time.Time{}, false
	}
	snapshot := *p.snapshot
	return &snapshot, p.loadedAt, p.stale
}

func (p *Provider) currentSnapshot() *Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snapshot == nil {
		return nil
	}
	snapshot := *p.snapshot
	return &snapshot
}

func (p *Provider) lastRefreshAt() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastRefresh
}

func (p *Provider) refreshLoop(ctx context.Context) {
	nextDelay := p.config.RefreshInterval
	retryDelay := p.config.RetryInitial
	p.mu.RLock()
	initiallyStale := p.stale
	p.mu.RUnlock()
	if initiallyStale {
		nextDelay = retryDelay
		retryDelay = nextBackoff(retryDelay, p.config.RetryMax)
	}
	for {
		if !waitFor(ctx, p.jitterDuration(nextDelay)) {
			return
		}
		if err := p.refresh(ctx); err != nil {
			nextDelay = retryDelay
			retryDelay = nextBackoff(retryDelay, p.config.RetryMax)
			continue
		}
		nextDelay = p.config.RefreshInterval
		retryDelay = p.config.RetryInitial
	}
}

func (p *Provider) refresh(parent context.Context) (err error) {
	return p.refreshWithEvents(parent, true)
}

func (p *Provider) refreshForInit(parent context.Context) error {
	return p.refreshWithEvents(parent, false)
}

func (p *Provider) refreshWithEvents(parent context.Context, emitEvents bool) (err error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := p.acquireRefresh(parent); err != nil {
		return err
	}
	defer p.releaseRefresh()
	if p.telemetry != nil {
		var finish func(error)
		parent, finish = p.telemetry.startRefresh(parent)
		defer func() { finish(err) }()
	}
	err = p.fetchSnapshot(parent)
	if err != nil && !p.isClosed() {
		p.markRefreshFailure(err, emitEvents)
	}
	return err
}

func (p *Provider) fetchSnapshot(parent context.Context) error {
	requestCtx, cancel := context.WithTimeout(parent, p.config.Timeout)
	defer cancel()
	endpoint, err := runtimeSnapshotURL(p.config)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if err := p.authorize(request); err != nil {
		return err
	}
	injectTraceContext(request)
	p.mu.RLock()
	if p.snapshot != nil && p.snapshot.ETag != "" {
		request.Header.Set("If-None-Match", p.snapshot.ETag)
	}
	p.mu.RUnlock()
	response, err := p.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		if err := requestCtx.Err(); err != nil {
			return err
		}
		p.lifecycleMu.RLock()
		if p.closed {
			p.lifecycleMu.RUnlock()
			return context.Canceled
		}
		p.mu.Lock()
		if p.snapshot == nil {
			p.mu.Unlock()
			p.lifecycleMu.RUnlock()
			return fmt.Errorf("snapshot endpoint returned 304 without a current snapshot")
		}
		wasStale := p.stale
		revision := p.snapshot.Revision
		current := *p.snapshot
		p.lastRefresh = time.Now()
		p.stale = false
		p.source = SnapshotSourceEndpoint
		if p.lastErrorOp == "refresh" {
			p.lastError = ""
			p.lastErrorAt = time.Time{}
			p.lastErrorOp = ""
		}
		p.mu.Unlock()
		p.lifecycleMu.RUnlock()
		if wasStale {
			p.emitReady(revision)
		}
		p.saveCache(current)
		return nil
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("snapshot endpoint returned %s", response.Status)
	}
	var snapshot Snapshot
	if err := decodeJSONLimit(response.Body, p.config.MaxPayloadBytes, &snapshot); err != nil {
		return fmt.Errorf("decode snapshot: %w", err)
	}
	if err := p.validateSnapshot(snapshot); err != nil {
		return fmt.Errorf("validate snapshot: %w", err)
	}
	if snapshot.Project != p.config.Project || snapshot.Environment != p.config.Environment {
		return fmt.Errorf("snapshot scope is %s/%s, want %s/%s", snapshot.Project, snapshot.Environment, p.config.Project, p.config.Environment)
	}
	current := p.currentSnapshot()
	if current != nil && snapshot.Revision < current.Revision {
		return fmt.Errorf("snapshot revision regressed from %d to %d", current.Revision, snapshot.Revision)
	}
	if current != nil && snapshot.Revision == current.Revision && !sameRevisionSnapshot(*current, snapshot) {
		return fmt.Errorf("snapshot revision %d changed immutable content", snapshot.Revision)
	}
	if err := requestCtx.Err(); err != nil {
		return err
	}
	if err := p.checkAndAdvanceSnapshot(requestCtx, snapshot); err != nil {
		return err
	}
	p.lifecycleMu.RLock()
	if p.closed {
		p.lifecycleMu.RUnlock()
		return context.Canceled
	}
	p.mu.Lock()
	previousRevision := int64(0)
	wasStale := p.stale
	if p.snapshot != nil {
		previousRevision = p.snapshot.Revision
	}
	p.snapshot = &snapshot
	p.loadedAt = time.Now()
	p.lastRefresh = time.Now()
	p.stale = false
	p.source = SnapshotSourceEndpoint
	if p.lastErrorOp == "refresh" {
		p.lastError = ""
		p.lastErrorAt = time.Time{}
		p.lastErrorOp = ""
	}
	p.mu.Unlock()
	p.lifecycleMu.RUnlock()
	if wasStale {
		p.emitReady(snapshot.Revision)
	}
	if previousRevision != 0 && previousRevision != snapshot.Revision {
		p.emit(openfeature.Event{
			ProviderName: p.Metadata().Name,
			EventType:    openfeature.ProviderConfigChange,
			ProviderEventDetails: openfeature.ProviderEventDetails{
				Message:       "gfeature snapshot changed",
				FlagChanges:   changedFlagKeys(current, &snapshot),
				EventMetadata: map[string]any{"revision": snapshot.Revision},
			},
		})
	}
	p.saveCache(snapshot)
	return nil
}

func (p *Provider) isClosed() bool {
	p.lifecycleMu.RLock()
	closed := p.closed
	p.lifecycleMu.RUnlock()
	return closed
}

func sameRevisionSnapshot(current, next Snapshot) bool {
	if current.ETag != "" && current.ETag != next.ETag {
		return false
	}
	if current.ETag == "" {
		current.ETag = ""
		next.ETag = ""
	}
	return reflect.DeepEqual(current.UnsignedCopy(), next.UnsignedCopy())
}

func runtimeSnapshotURL(config Config) (string, error) {
	if config.ClientToken != "" {
		return endpointPath(config.Endpoint, "snapshot")
	}
	return endpointPath(config.Endpoint, "api", "v1", "runtime", "projects", config.Project, "environments", config.Environment, "snapshot")
}
