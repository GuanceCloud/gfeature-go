package gfeature

import (
	"context"
	"fmt"
	"time"
)

type ProviderState string

const (
	ProviderStateNotReady ProviderState = "NOT_READY"
	ProviderStateReady    ProviderState = "READY"
	ProviderStateStale    ProviderState = "STALE"
	ProviderStateStopping ProviderState = "STOPPING"
)

type SnapshotSource string

const (
	SnapshotSourceNone     SnapshotSource = ""
	SnapshotSourceInitial  SnapshotSource = "initial"
	SnapshotSourceCache    SnapshotSource = "cache"
	SnapshotSourceEndpoint SnapshotSource = "endpoint"
)

// Diagnostics is a safe, read-only view of Provider runtime state. It never
// includes credentials, signing keys, or evaluation context attributes.
type Diagnostics struct {
	State          ProviderState
	Mode           Mode
	Project        string
	Environment    string
	Revision       int64
	ETag           string
	SnapshotSource SnapshotSource
	LoadedAt       time.Time
	LastRefreshAt  time.Time
	LastError      string
	LastErrorAt    time.Time
	LastErrorOp    string
	SSEConnected   bool
	LastSSEEventAt time.Time
}

func (p *Provider) Diagnostics() Diagnostics {
	p.lifecycleMu.RLock()
	initialized := p.initialized
	stopping := !initialized && p.run != nil
	p.lifecycleMu.RUnlock()

	p.mu.RLock()
	defer p.mu.RUnlock()
	diagnostics := Diagnostics{
		State:          ProviderStateNotReady,
		Mode:           p.config.Mode,
		Project:        p.config.Project,
		Environment:    p.config.Environment,
		SnapshotSource: p.source,
		LoadedAt:       p.loadedAt,
		LastRefreshAt:  p.lastRefresh,
		LastError:      p.lastError,
		LastErrorAt:    p.lastErrorAt,
		LastErrorOp:    p.lastErrorOp,
		SSEConnected:   p.sseUp,
		LastSSEEventAt: p.lastSSEAt,
	}
	if p.snapshot != nil {
		diagnostics.Revision = p.snapshot.Revision
		diagnostics.ETag = p.snapshot.ETag
	} else if p.empty {
		diagnostics.Revision = p.cacheState.emptyRevision
	}
	switch {
	case stopping:
		diagnostics.State = ProviderStateStopping
	case p.blocked:
		diagnostics.State = ProviderStateNotReady
	case initialized && p.stale:
		diagnostics.State = ProviderStateStale
	case initialized:
		diagnostics.State = ProviderStateReady
	}
	return diagnostics
}

// Refresh immediately fetches and verifies the local-snapshot endpoint.
func (p *Provider) Refresh(ctx context.Context) error {
	operationCtx, finish, err := p.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if p.config.Mode != ModeLocalSnapshot {
		return fmt.Errorf("refresh is only available in local snapshot mode")
	}
	if p.config.Endpoint == "" {
		return fmt.Errorf("refresh requires an endpoint")
	}
	return p.refresh(operationCtx)
}

// CheckHealth probes the configured center health endpoint.
func (p *Provider) CheckHealth(ctx context.Context) error {
	operationCtx, finish, err := p.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if p.config.Endpoint == "" {
		return fmt.Errorf("health check requires an endpoint")
	}
	return p.healthCheck(operationCtx)
}

func (p *Provider) recordError(operation string, err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	p.lastError = err.Error()
	p.lastErrorAt = time.Now()
	p.lastErrorOp = operation
	p.mu.Unlock()
	p.logger.Warn("gfeature operation failed", "operation", operation, "error", err)
}

func (p *Provider) clearError(operation string) {
	p.mu.Lock()
	if p.lastErrorOp == operation {
		p.lastError = ""
		p.lastErrorAt = time.Time{}
		p.lastErrorOp = ""
	}
	p.mu.Unlock()
}

func (p *Provider) setSSEConnected(connected bool) {
	p.mu.Lock()
	p.sseUp = connected
	p.mu.Unlock()
}

func (p *Provider) recordSSEEvent() {
	p.mu.Lock()
	p.lastSSEAt = time.Now()
	p.mu.Unlock()
}
