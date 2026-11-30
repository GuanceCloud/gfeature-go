package gfeature

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func normalizeEndpoint(endpoint string) (string, error) {
	endpoint = strings.TrimRight(endpoint, "/")
	if endpoint == "" {
		return "", nil
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("endpoint must be an absolute HTTP URL without credentials, query, or fragment")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("endpoint must be an absolute HTTP URL without credentials, query, or fragment")
	}
	return endpoint, nil
}

func secureHTTPClient(input *http.Client, timeout time.Duration) *http.Client {
	if input == nil {
		input = &http.Client{Timeout: timeout}
	}
	client := *input
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

func validPathSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	return !strings.ContainsAny(segment, "\r\n\x00")
}

func endpointPath(endpoint string, segments ...string) (string, error) {
	base, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	escaped := strings.TrimRight(base.EscapedPath(), "/")
	for _, segment := range segments {
		escaped += "/" + url.PathEscape(segment)
	}
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return "", err
	}
	base.Path = path
	base.RawPath = escaped
	return base.String(), nil
}
