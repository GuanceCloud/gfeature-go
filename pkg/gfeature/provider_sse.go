package gfeature

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type snapshotEvent struct {
	Revision int64  `json:"revision"`
	ETag     string `json:"etag"`
}

func (p *Provider) sseLoop(ctx context.Context) {
	retryDelay := p.config.RetryInitial
	for {
		connectedAt, err := p.consumeSSE(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			p.recordError("sse", err)
		}
		if err == nil || (!connectedAt.IsZero() && time.Since(connectedAt) >= p.config.RetryMax) {
			retryDelay = p.config.RetryInitial
		}
		if !waitFor(ctx, p.jitterDuration(retryDelay)) {
			return
		}
		retryDelay = nextBackoff(retryDelay, p.config.RetryMax)
	}
}

func (p *Provider) consumeSSE(parent context.Context) (connectedAt time.Time, err error) {
	ctx := parent
	if p.telemetry != nil {
		var finish func(error)
		ctx, finish = p.telemetry.startSSEConnection(ctx)
		defer func() {
			if parent.Err() != nil {
				finish(nil)
				return
			}
			finish(err)
		}()
	}
	endpoint, err := runtimeEventsURL(p.config)
	if err != nil {
		return time.Time{}, err
	}
	requestCtx, cancelRequest := context.WithCancelCause(ctx)
	handshakeTimer := time.AfterFunc(p.config.Timeout, func() { cancelRequest(context.DeadlineExceeded) })
	defer cancelRequest(context.Canceled)
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		handshakeTimer.Stop()
		return time.Time{}, err
	}
	request.Header.Set("Accept", "text/event-stream")
	state, err := p.snapshotRequestState()
	if err != nil {
		handshakeTimer.Stop()
		return time.Time{}, err
	}
	if err := p.authorize(request); err != nil {
		handshakeTimer.Stop()
		return time.Time{}, err
	}
	injectTraceContext(request)
	if revision := p.Diagnostics().Revision; revision != 0 {
		request.Header.Set("Last-Event-ID", strconv.FormatInt(revision, 10))
	}
	response, err := p.streamClient.Do(request)
	if err != nil {
		handshakeTimer.Stop()
		if cause := context.Cause(requestCtx); cause != nil {
			return time.Time{}, cause
		}
		return time.Time{}, err
	}
	if !handshakeTimer.Stop() {
		response.Body.Close()
		if cause := context.Cause(requestCtx); cause != nil {
			return time.Time{}, cause
		}
		return time.Time{}, context.DeadlineExceeded
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			// Restore a deadline for the error body after stopping the handshake timer.
			bodyTimer := time.AfterFunc(p.config.Timeout, func() { cancelRequest(context.DeadlineExceeded) })
			defer bodyTimer.Stop()
			failure := readSnapshotHTTPFailure(response)
			if failure.revoked {
				return time.Time{}, p.applySnapshotRevocation(parent, state, failure.err, true)
			}
			if failure.invalidateCache {
				return time.Time{}, p.applySnapshotBlock(parent, state, failure.err, true)
			}
		}
		return time.Time{}, fmt.Errorf("SSE endpoint returned %s", response.Status)
	}
	connectedAt = time.Now()
	p.setSSEConnected(true)
	p.clearError("sse")
	defer p.setSSEConnected(false)

	readIdleTimeout := max(p.config.Timeout, 60*time.Second)
	idleTimer := time.AfterFunc(readIdleTimeout, func() { cancelRequest(context.DeadlineExceeded) })
	defer idleTimer.Stop()

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), p.config.MaxSSEEventBytes)
	eventType := ""
	var data strings.Builder
	hasData := false
	dataBytes := 0
	dispatch := func() error {
		if !hasData {
			eventType = ""
			return nil
		}
		err := p.handleSSEEvent(ctx, eventType, data.String())
		eventType = ""
		data.Reset()
		hasData = false
		dataBytes = 0
		return err
	}
	for scanner.Scan() {
		idleTimer.Reset(readIdleTimeout)
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return connectedAt, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			value = ""
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = value
		case "data":
			dataBytes += len(value) + 1
			if dataBytes > p.config.MaxSSEEventBytes {
				return connectedAt, fmt.Errorf("SSE event exceeds configured limit")
			}
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(value)
			hasData = true
		}
	}
	if err := dispatch(); err != nil {
		return connectedAt, err
	}
	if err := scanner.Err(); err != nil {
		return connectedAt, err
	}
	if parent.Err() != nil {
		return connectedAt, parent.Err()
	}
	return connectedAt, fmt.Errorf("SSE stream closed")
}

func (p *Provider) handleSSEEvent(ctx context.Context, eventType, data string) error {
	p.recordSSEEvent()
	if p.telemetry != nil {
		p.telemetry.recordSSEEvent(ctx, eventType)
	}
	if eventType != "snapshot" {
		return nil
	}
	var event snapshotEvent
	if err := json.Unmarshal([]byte(data), &event); err != nil || event.Revision < 1 {
		p.logger.Warn("gfeature ignored malformed SSE event", "event_type", eventType)
		return nil
	}
	current := p.currentSnapshot()
	if current != nil {
		if event.Revision < current.Revision {
			return nil
		}
		if event.Revision == current.Revision && (event.ETag == "" || event.ETag == current.ETag) {
			return nil
		}
	}
	return p.refresh(ctx)
}

func runtimeEventsURL(config Config) (string, error) {
	if config.ClientToken != "" {
		return endpointPath(config.Endpoint, "events")
	}
	return endpointPath(config.Endpoint, "api", "v1", "runtime", "projects", config.Project, "environments", config.Environment, "events")
}
