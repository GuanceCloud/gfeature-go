package gfeature

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDirectCacheScopeIncludesCenterAndCredential(t *testing.T) {
	root := t.TempDir()
	scope := func(endpoint, key string) string {
		t.Helper()
		provider, err := newTestProvider(Config{Project: "demo", Environment: "test", Endpoint: endpoint, APIKey: key, CacheDir: root})
		if err != nil {
			t.Fatal(err)
		}
		return provider.config.CacheDir
	}
	first := scope("https://one.test", "first")
	if first == root || first != scope("https://one.test/", "first") || first == scope("https://two.test", "first") || first == scope("https://one.test", "other") {
		t.Fatal("direct cache does not isolate its source")
	}
}

func TestLoadConfigFromEnvRuntimeSettings(t *testing.T) {
	t.Setenv("GFEATURE_PROJECT", "checkout")
	t.Setenv("GFEATURE_ENVIRONMENT", "test")
	t.Setenv("GFEATURE_RETRY_INITIAL", "250ms")
	t.Setenv("GFEATURE_RETRY_MAX", "5s")
	t.Setenv("GFEATURE_JITTER_RATIO", "0.35")
	t.Setenv("GFEATURE_MAX_PAYLOAD_BYTES", "2097152")
	t.Setenv("GFEATURE_MAX_SSE_EVENT_BYTES", "65536")
	t.Setenv("GFEATURE_DISABLE_SSE", "true")
	t.Setenv("GFEATURE_REQUIRE_SIGNED_SNAPSHOTS", "true")
	config, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if config.RetryInitial != 250*time.Millisecond || config.RetryMax != 5*time.Second || config.JitterRatio != 0.35 {
		t.Fatalf("retry config = %#v", config)
	}
	if !config.DisableSSE || !config.RequireSignedSnapshots {
		t.Fatalf("boolean config = %#v", config)
	}
	if config.MaxPayloadBytes != 2097152 || config.MaxSSEEventBytes != 65536 {
		t.Fatalf("payload config = %#v", config)
	}
}

func TestProviderRejectsNonFiniteJitter(t *testing.T) {
	_, err := newTestProvider(Config{
		Endpoint: "https://flags.example.test", Project: "demo", Environment: "test",
		JitterRatio: math.NaN(),
	})
	if err == nil || !strings.Contains(err.Error(), "jitter ratio") {
		t.Fatalf("newTestProvider() error = %v", err)
	}
}

func TestProviderCanDisableJitter(t *testing.T) {
	provider, err := newTestProvider(Config{
		Endpoint: "https://flags.example.test", Project: "demo", Environment: "test",
		DisableJitter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if provider.config.JitterRatio != 0 {
		t.Fatalf("jitter ratio = %v", provider.config.JitterRatio)
	}

	t.Setenv("GFEATURE_PROJECT", "demo")
	t.Setenv("GFEATURE_ENVIRONMENT", "test")
	t.Setenv("GFEATURE_JITTER_RATIO", "0")
	config, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !config.DisableJitter {
		t.Fatal("zero environment jitter did not disable jitter")
	}
}

func TestProviderRejectsUnsafeEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"https://user:secret@flags.example.test",
		"https://flags.example.test?token=secret",
		"file:///tmp/snapshot.json",
	} {
		_, err := newTestProvider(Config{Endpoint: endpoint, Project: "demo", Environment: "test"})
		if err == nil || !strings.Contains(err.Error(), "absolute HTTP URL") {
			t.Fatalf("newTestProvider(%q) error = %v", endpoint, err)
		}
	}
}

func TestProviderNeverFollowsHTTPRedirects(t *testing.T) {
	var targetRequests atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		targetRequests.Add(1)
		if request.Header.Get("X-Token") != "" {
			t.Errorf("redirect target received X-Token")
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Location", target.URL)
		writer.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	provider, err := newTestProvider(Config{
		Endpoint: redirect.URL, Project: "demo", Environment: "test", APIKey: "secret",
		HTTPClient: &http.Client{}, DisableSSE: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = provider.refreshForInit(context.Background())
	if err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("refresh error = %v", err)
	}
	if targetRequests.Load() != 0 {
		t.Fatalf("redirect target requests = %d", targetRequests.Load())
	}
}
