package gfeature

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

type providerRun struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (p *Provider) readyForEvaluation() bool {
	p.lifecycleMu.RLock()
	ready := p.initialized && !p.closed
	p.lifecycleMu.RUnlock()
	return ready
}

func (p *Provider) beginOperation(parent context.Context) (context.Context, func(), error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if p.closed {
		return nil, nil, fmt.Errorf("provider is shut down")
	}
	ctx, finish := p.beginOperationLocked(parent)
	return ctx, finish, nil
}

func (p *Provider) beginOperationLocked(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	p.nextOpID++
	id := p.nextOpID
	if p.activeOps == nil {
		p.activeOps = make(map[uint64]context.CancelFunc)
	}
	p.activeOps[id] = cancel
	p.operations.Add(1)
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			cancel()
			p.lifecycleMu.Lock()
			delete(p.activeOps, id)
			p.lifecycleMu.Unlock()
			p.operations.Done()
		})
	}
}

func (p *Provider) acquireRefresh(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case p.refreshGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Provider) releaseRefresh() {
	<-p.refreshGate
}

// InitWithContext initializes the Provider once and honors cancellation while
// checking the center or loading the first snapshot.
func (p *Provider) InitWithContext(ctx context.Context, _ openfeature.EvaluationContext) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	p.retain(nil)
	return p.ensureInitialized(ctx, nil)
}

func (p *Provider) retain(owner *childBinding) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if p.closed && ((owner == nil && p.stoppedDirectly) || (owner != nil && !owner.canTakeOver)) {
		return
	}
	if p.owners == nil {
		p.owners = make(map[*childBinding]struct{})
	}
	p.owners[owner] = struct{}{}
}

func (p *Provider) ensureInitialized(ctx context.Context, owner *childBinding) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		p.lifecycleMu.Lock()
		if _, retained := p.owners[owner]; !retained {
			p.lifecycleMu.Unlock()
			return providerInitClosedError()
		}
		// OpenFeature may retire the previous binding before starting the replacement.
		// Drain its operations before using the same child under the new binding.
		if done := p.stopDone; done != nil {
			p.lifecycleMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		p.closed = false
		if p.initialized {
			p.lifecycleMu.Unlock()
			return nil
		}
		if p.initializing {
			done := p.initDone
			p.lifecycleMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		p.initializing = true
		p.initDone = make(chan struct{})
		operationCtx, finish := p.beginOperationLocked(ctx)
		p.lifecycleMu.Unlock()

		err := p.initialize(operationCtx)
		if err == nil {
			err = operationCtx.Err()
		}
		if err != nil {
			p.recordError("init", err)
		}

		p.lifecycleMu.Lock()
		closed := p.closed
		if err == nil && !closed {
			p.run = p.startBackgroundRun()
			p.initialized = true
		}
		p.initializing = false
		close(p.initDone)
		p.initDone = nil
		p.lifecycleMu.Unlock()
		finish()

		if closed {
			return providerInitClosedError()
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return &openfeature.ProviderInitError{ErrorCode: openfeature.ProviderNotReadyCode, Message: err.Error()}
		}
		p.clearError("init")
		p.logger.Info("gfeature provider initialized", "mode", p.config.Mode, "project", p.config.Project, "environment", p.config.Environment)
		return nil
	}
}

func providerInitClosedError() error {
	return &openfeature.ProviderInitError{
		ErrorCode: openfeature.ProviderNotReadyCode,
		Message:   "provider is shut down",
	}
}

func (p *Provider) initialize(ctx context.Context) error {
	if p.telemetry == nil || !p.telemetry.metricsConfigured {
		return fmt.Errorf("%s", metricsUnavailable)
	}
	if p.config.Mode == ModeRemoteOFREP {
		if !p.config.DisableRemoteHealthCheck {
			if err := p.healthCheck(ctx); err != nil {
				return fmt.Errorf("remote center health check: %w", err)
			}
		}
		p.mu.Lock()
		p.lastRefresh = time.Now()
		p.mu.Unlock()
		return nil
	}
	p.snapshotFromCache(ctx)
	current := p.currentSnapshot()
	if current != nil {
		if err := p.checkAndAdvanceSnapshot(ctx, *current); err != nil {
			return fmt.Errorf("initial snapshot: %w", err)
		}
	}

	if current == nil && p.config.Endpoint == "" {
		return fmt.Errorf("no valid snapshot is available")
	}
	if p.config.Endpoint != "" {
		if err := p.refreshForInit(ctx); err != nil {
			if p.currentSnapshot() == nil {
				return fmt.Errorf("initial snapshot refresh: %w", err)
			}
		}
	}
	p.mu.Lock()
	if p.lastRefresh.IsZero() {
		if !p.loadedAt.IsZero() {
			p.lastRefresh = p.loadedAt
		} else {
			p.lastRefresh = time.Now()
		}
	}
	p.mu.Unlock()
	if p.config.Endpoint == "" {
		p.mu.RLock()
		cacheOnly := p.source == SnapshotSourceCache
		p.mu.RUnlock()
		if cacheOnly {
			p.markRefreshFailure(fmt.Errorf("using cached snapshot without an endpoint"), true, false)
		}
	}
	return nil
}

func (p *Provider) startBackgroundRun() *providerRun {
	if p.config.Mode != ModeLocalSnapshot || p.config.Endpoint == "" {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var workers sync.WaitGroup
	if p.config.RefreshInterval > 0 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			p.refreshLoop(ctx)
		}()
	}
	if !p.config.DisableSSE {
		workers.Add(1)
		go func() {
			defer workers.Done()
			p.sseLoop(ctx)
		}()
	}
	go func() {
		workers.Wait()
		close(done)
	}()
	return &providerRun{cancel: cancel, done: done}
}

// ShutdownWithContext releases the direct binding and stops the runtime when no owners remain.
func (p *Provider) ShutdownWithContext(ctx context.Context) error {
	return p.release(ctx, nil)
}

func (p *Provider) release(ctx context.Context, owner *childBinding) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.lifecycleMu.Lock()
	_, retained := p.owners[owner]
	delete(p.owners, owner)
	if owner == nil {
		p.eventsRequested = false
	}
	if len(p.owners) != 0 || (owner != nil && !retained && !p.closed) {
		p.lifecycleMu.Unlock()
		return nil
	}
	if retained || owner == nil {
		p.stoppedDirectly = owner == nil
	}
	if !p.closed {
		p.closed = true
		p.initialized = false
		run := p.run
		if run != nil {
			run.cancel()
		}
		for _, cancel := range p.activeOps {
			cancel()
		}
		p.stopDone = make(chan struct{})
		go p.finishShutdown(run)
	}
	done := p.stopDone
	p.lifecycleMu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Provider) finishShutdown(run *providerRun) {
	if run != nil {
		<-run.done
	}
	p.operations.Wait()
	if p.telemetry != nil && p.telemetry.direct != nil {
		p.telemetry.direct.flush()
	}
	p.setSSEConnected(false)
	p.lifecycleMu.Lock()
	p.run = nil
	close(p.stopDone)
	p.stopDone = nil
	p.lifecycleMu.Unlock()
	p.logger.Info("gfeature provider shut down", "project", p.config.Project, "environment", p.config.Environment)
}
