package gfeature

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

func (p *Provider) healthCheck(parent context.Context) (err error) {
	if parent == nil {
		parent = context.Background()
	}
	if p.telemetry != nil {
		var finish func(error)
		parent, finish = p.telemetry.startHealthCheck(parent)
		defer func() { finish(err) }()
	}
	defer func() {
		if err != nil {
			p.recordError("health", err)
			return
		}
		p.clearError("health")
	}()
	ctx, cancel := context.WithTimeout(parent, p.config.Timeout)
	defer cancel()
	endpoint, err := url.JoinPath(p.config.Endpoint, "healthz")
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if err := p.authorize(request); err != nil {
		return err
	}
	injectTraceContext(request)
	response, err := p.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("health endpoint returned %s", response.Status)
	}
	return nil
}
