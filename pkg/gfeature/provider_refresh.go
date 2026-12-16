package gfeature

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func (p *Provider) currentSnapshot() *Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snapshot == nil {
		return nil
	}
	snapshot := *p.snapshot
	return &snapshot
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
	return p.fetchSnapshot(parent, emitEvents)
}

type snapshotRequest struct {
	generation uint64
	etag       string
}

func (p *Provider) snapshotRequestState() (snapshotRequest, error) {
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if err := p.syncSnapshotCacheState(); err != nil {
		return snapshotRequest{}, err
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	state := snapshotRequest{generation: p.generation}
	if p.snapshot != nil {
		state.etag = p.snapshot.ETag
	}
	return state, nil
}

var errSupersededSnapshotRequest = errors.New("snapshot request was superseded by cache invalidation")

func (p *Provider) checkSnapshotRequest(ctx context.Context, request snapshotRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.isClosed() {
		return context.Canceled
	}
	if err := p.syncSnapshotCacheState(); err != nil {
		return err
	}
	if request.generation != p.generation {
		return errSupersededSnapshotRequest
	}
	return nil
}

// tagForWeakComparison strips the prefix only from a valid weak HTTP entity-tag.
func tagForWeakComparison(tag string) string {
	if len(tag) < 4 || !strings.HasPrefix(tag, `W/"`) || tag[len(tag)-1] != '"' {
		return tag
	}
	for i := 3; i < len(tag)-1; i++ {
		b := tag[i]
		if b < 0x21 || b == '"' || b == 0x7f {
			return tag
		}
	}
	return tag[2:]
}

func (p *Provider) fetchSnapshot(parent context.Context, emitEvents bool) error {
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
	state, err := p.snapshotRequestState()
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if err := p.authorize(request); err != nil {
		return p.applySnapshotFailure(parent, state, err, false, emitEvents)
	}
	injectTraceContext(request)
	if state.etag != "" {
		request.Header.Set("If-None-Match", state.etag)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return p.applySnapshotFailure(parent, state, err, transientSnapshotTransportError(err), emitEvents)
	}
	defer response.Body.Close()

	switch response.StatusCode {
	case http.StatusOK:
		var snapshot Snapshot
		if err := decodeJSONLimit(response.Body, p.config.MaxPayloadBytes, &snapshot); err != nil {
			transient := transientSnapshotTransportError(err)
			return p.applySnapshotFailure(parent, state, fmt.Errorf("decode snapshot: %w", err), transient, emitEvents)
		}
		if err := p.validateSnapshot(snapshot); err != nil {
			return p.applySnapshotFailure(parent, state, fmt.Errorf("validate snapshot: %w", err), false, emitEvents)
		}
		if !p.config.matchesScope(snapshot) {
			return p.applySnapshotFailure(parent, state, fmt.Errorf("snapshot scope mismatch (project %q, environment %q)", snapshot.Project, snapshot.Environment), false, emitEvents)
		}
		if etag := response.Header.Get("ETag"); etag != "" && tagForWeakComparison(etag) != tagForWeakComparison(snapshot.ETag) {
			return p.applySnapshotFailure(parent, state, fmt.Errorf("snapshot response ETag does not match the snapshot document"), false, emitEvents)
		}
		return p.applySnapshotResponse(requestCtx, state, &snapshot, 0, emitEvents)
	case http.StatusNotModified:
		if etag := response.Header.Get("ETag"); etag != "" && tagForWeakComparison(etag) != tagForWeakComparison(state.etag) {
			return p.applySnapshotFailure(parent, state, fmt.Errorf("304 response ETag does not match the conditional request"), false, emitEvents)
		}
		return p.applySnapshotResponse(requestCtx, state, nil, 0, emitEvents)
	default:
		failure := readSnapshotHTTPFailure(response)
		if failure.emptyRevision > 0 {
			return p.applySnapshotResponse(parent, state, nil, failure.emptyRevision, emitEvents)
		}
		if failure.revoked {
			return p.applySnapshotRevocation(parent, state, failure.err, emitEvents)
		}
		if failure.invalidateCache {
			return p.applySnapshotBlock(parent, state, failure.err, emitEvents)
		}
		return p.applySnapshotFailure(parent, state, failure.err, failure.transient, emitEvents)
	}
}

func transientSnapshotTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var verificationError *tls.CertificateVerificationError
	var recordHeaderError tls.RecordHeaderError
	var alertError tls.AlertError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameError x509.HostnameError
	var certificateInvalid x509.CertificateInvalidError
	if errors.As(err, &verificationError) || errors.As(err, &recordHeaderError) || errors.As(err, &alertError) ||
		errors.As(err, &unknownAuthority) ||
		errors.As(err, &hostnameError) || errors.As(err, &certificateInvalid) {
		return false
	}
	// url.Error also implements net.Error. Unwrap it first so a bad URL or a
	// certificate failure is not mistaken for an interrupted network request.
	var requestError *url.Error
	if errors.As(err, &requestError) {
		return transientSnapshotTransportError(requestError.Err)
	}
	var operationError *net.OpError
	if errors.As(err, &operationError) {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError) && (networkError.Timeout() || networkError.Temporary())
}

type snapshotHTTPFailure struct {
	err             error
	emptyRevision   int64
	revoked         bool
	invalidateCache bool
	transient       bool
}

func readSnapshotHTTPFailure(response *http.Response) snapshotHTTPFailure {
	status := response.StatusCode
	failure := snapshotHTTPFailure{
		err:             fmt.Errorf("snapshot endpoint returned HTTP %d", status),
		invalidateCache: status != http.StatusRequestTimeout && status != http.StatusTooManyRequests && status < 500,
		transient:       status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500,
	}
	if status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusNotFound {
		return failure
	}
	// These are the Kodo runtime response bodies, also forwarded by DataWay.
	var body struct {
		ErrorCode string `json:"errorCode"`
		Metadata  struct {
			Revision int64 `json:"revision"`
		} `json:"metadata"`
	}
	if err := decodeJSONLimit(response.Body, 4<<10, &body); err != nil {
		return failure
	}
	switch {
	case status == http.StatusUnauthorized && body.ErrorCode == "UNAUTHENTICATED",
		status == http.StatusForbidden && body.ErrorCode == "FORBIDDEN":
		failure.revoked = true
		failure.err = fmt.Errorf("snapshot access denied: HTTP %d %s", status, body.ErrorCode)
	case status == http.StatusNotFound && body.ErrorCode == "VIEW_EMPTY":
		if body.Metadata.Revision < 1 || body.Metadata.Revision > maxRuntimeRevision {
			failure.err = fmt.Errorf("snapshot endpoint returned VIEW_EMPTY with an invalid revision")
		} else {
			failure.emptyRevision = body.Metadata.Revision
			failure.invalidateCache = false
		}
	case status == http.StatusNotFound && body.ErrorCode != "":
		failure.err = fmt.Errorf("snapshot endpoint returned HTTP 404 %s", body.ErrorCode)
	}
	return failure
}

func (p *Provider) applySnapshotFailure(ctx context.Context, request snapshotRequest, err error, transient, emitEvents bool) error {
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if obsolete := p.checkSnapshotRequest(ctx, request); obsolete != nil {
		return obsolete
	}
	p.markRefreshFailure(err, transient, emitEvents)
	return err
}

func (p *Provider) applySnapshotRevocation(ctx context.Context, request snapshotRequest, err error, emitEvents bool) error {
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if obsolete := p.checkSnapshotRequest(ctx, request); obsolete != nil {
		return obsolete
	}
	if persistErr := p.revokeSnapshot(); persistErr != nil {
		err = errors.Join(err, fmt.Errorf("invalidate snapshot cache: %w", persistErr))
	}
	p.markRefreshFailure(err, false, emitEvents)
	return err
}

func (p *Provider) applySnapshotBlock(ctx context.Context, request snapshotRequest, err error, emitEvents bool) error {
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if obsolete := p.checkSnapshotRequest(ctx, request); obsolete != nil {
		return obsolete
	}
	if persistErr := p.blockSnapshotCache(); persistErr != nil {
		err = errors.Join(err, fmt.Errorf("invalidate snapshot cache: %w", persistErr))
	}
	p.markRefreshFailure(err, false, emitEvents)
	return err
}

func (p *Provider) applySnapshotResponse(ctx context.Context, request snapshotRequest, snapshot *Snapshot, emptyRevision int64, emitEvents bool) error {
	p.snapshotCommit.Lock()
	defer p.snapshotCommit.Unlock()
	if err := p.checkSnapshotRequest(ctx, request); err != nil {
		return err
	}
	current := p.currentSnapshot()
	if emptyRevision != 0 {
		return p.applyEmptySnapshot(current, emptyRevision, emitEvents)
	}
	if snapshot == nil {
		if request.etag == "" || current == nil || current.ETag != request.etag {
			err := fmt.Errorf("snapshot endpoint returned 304 without a matching conditional request")
			p.markRefreshFailure(err, false, emitEvents)
			return err
		}
		p.confirmSnapshot(current, false, emitEvents)
		return nil
	}
	if err := p.verifySnapshotAdvance(ctx, current, *snapshot); err != nil {
		p.markRefreshFailure(err, false, emitEvents)
		return err
	}
	if err := p.checkSnapshotRequest(ctx, request); err != nil {
		return err
	}
	p.confirmSnapshot(snapshot, true, emitEvents)
	return nil
}

func (p *Provider) verifySnapshotAdvance(ctx context.Context, current *Snapshot, snapshot Snapshot) error {
	if snapshot.Revision <= p.cacheState.emptyRevision {
		return fmt.Errorf("snapshot revision %d is at or below empty-view revision %d", snapshot.Revision, p.cacheState.emptyRevision)
	}
	if current != nil && snapshot.Revision < current.Revision {
		return fmt.Errorf("snapshot revision regressed from %d to %d", current.Revision, snapshot.Revision)
	}
	if current != nil && snapshot.Revision == current.Revision && !sameRevisionSnapshot(*current, snapshot) {
		return fmt.Errorf("snapshot revision %d changed immutable content", snapshot.Revision)
	}
	return p.checkAndAdvanceSnapshot(ctx, snapshot)
}

func (p *Provider) applyEmptySnapshot(current *Snapshot, revision int64, emitEvents bool) error {
	p.mu.Lock()
	previous := p.cacheState
	if revision < previous.emptyRevision || (current != nil && revision <= current.Revision) {
		p.mu.Unlock()
		err := fmt.Errorf("VIEW_EMPTY revision %d is older than or conflicts with an applied revision", revision)
		p.markRefreshFailure(err, false, emitEvents)
		return err
	}
	recovering := p.stale || p.blocked || p.revoked
	changed := !p.empty || revision != previous.emptyRevision
	p.clearSnapshotLocked()
	p.cacheState.emptyRevision = revision
	next := p.cacheState
	p.empty = true
	p.revoked = false
	p.recordSnapshotSuccessLocked()
	p.mu.Unlock()
	if next != previous {
		if err := p.persistSnapshotInvalidation(previous, next); err != nil {
			err = fmt.Errorf("persist empty-view revision %d: %w", revision, err)
			p.markRefreshFailure(err, false, emitEvents)
			return err
		}
	}
	if recovering && emitEvents {
		p.emitReady(revision)
	}
	if changed && current != nil {
		p.emitSnapshotChange(current, nil, revision)
	}
	return nil
}

func (p *Provider) confirmSnapshot(snapshot *Snapshot, replace bool, emitEvents bool) {
	p.mu.Lock()
	current := p.snapshot
	wasEmpty := p.empty
	recovering := p.stale || p.blocked || p.revoked
	p.snapshot = snapshot
	if replace {
		p.loadedAt = time.Now()
	}
	p.empty = false
	p.revoked = false
	p.recordSnapshotSuccessLocked()
	p.mu.Unlock()
	if recovering && emitEvents {
		p.emitReady(snapshot.Revision)
	}
	if wasEmpty || (current != nil && current.Revision != snapshot.Revision) {
		p.emitSnapshotChange(current, snapshot, snapshot.Revision)
	}
	if !p.cacheFault {
		p.saveCache(*snapshot)
	}
}

func (p *Provider) recordSnapshotSuccessLocked() {
	p.generation++
	p.lastRefresh = time.Now()
	p.stale = false
	p.blocked = false
	p.source = SnapshotSourceEndpoint
	if p.lastErrorOp == "refresh" {
		p.lastError = ""
		p.lastErrorAt = time.Time{}
		p.lastErrorOp = ""
	}
}

func (p *Provider) emitSnapshotChange(current, next *Snapshot, revision int64) {
	p.emit(openfeature.Event{
		ProviderName: p.Metadata().Name,
		EventType:    openfeature.ProviderConfigChange,
		ProviderEventDetails: openfeature.ProviderEventDetails{
			Message:       "gfeature snapshot changed",
			FlagChanges:   changedFlagKeys(current, next),
			EventMetadata: map[string]any{"revision": revision},
		},
	})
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
