package gfeature

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// TokenSource supplies a fresh client token for each HTTP request. When set,
// it takes precedence over APIKey and is also used for SSE reconnects.
type TokenSource func(context.Context) (string, error)

func (p *Provider) authorize(request *http.Request) error {
	if request.Header.Get("User-Agent") == "" {
		request.Header.Set("User-Agent", "gfeature-go/"+Version)
	}
	token := p.config.APIKey
	if p.config.ClientToken != "" {
		token = p.config.ClientToken
		q := request.URL.Query()
		if p.config.Project != "" {
			q.Set("project", p.config.Project)
		}
		q.Set("environment", p.config.Environment)
		q.Set("to_headless", "true")
		request.URL.RawQuery = q.Encode()
	}
	if p.config.TokenSource != nil {
		var err error
		token, err = p.config.TokenSource(request.Context())
		if err != nil {
			return fmt.Errorf("get authorization token: %w", err)
		}
	}
	if strings.ContainsAny(token, "\r\n") {
		return fmt.Errorf("authorization token contains a newline")
	}
	if token != "" {
		request.Header.Set("X-Token", token)
	}
	return nil
}
