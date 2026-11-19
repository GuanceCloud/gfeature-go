package gfeature

import (
	"context"
	"crypto/ed25519"
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	mathrand "math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestRemoteProviderFailsStartupWhenCenterIsUnhealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/healthz" {
			t.Fatalf("path = %s", request.URL.Path)
		}
		http.Error(writer, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	provider, err := NewProvider(Config{
		Endpoint:    server.URL,
		Project:     "checkout",
		Environment: "test",
		Mode:        ModeRemoteOFREP,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("Init() error = %v", err)
	}
}

func TestProviderEnforcesSignedSnapshotPolicy(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := testSnapshot()
	if err := snapshot.Seal("primary", privateKey); err != nil {
		t.Fatal(err)
	}
	config := Config{
		Project:                "checkout",
		Environment:            "test",
		InitialSnapshot:        &snapshot,
		TrustedSigningKeys:     map[string]ed25519.PublicKey{"primary": publicKey},
		RequireSignedSnapshots: true,
	}
	if _, err := NewProvider(config); err != nil {
		t.Fatalf("NewProvider() error = %v", err)
	}

	tampered := snapshot
	tampered.Environment = "production"
	config.InitialSnapshot = &tampered
	if _, err := NewProvider(config); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("tampered NewProvider() error = %v", err)
	}
}

func TestProviderRejectsChangedContentAtSameRevision(t *testing.T) {
	initial := testSnapshot()
	changed := testSnapshot()
	flag := changed.Flags["checkout.v2"]
	flag.Enabled = false
	flag.Rules = nil
	changed.Flags[flag.Key] = flag
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(changed)
	}))
	defer server.Close()
	provider, err := NewProvider(Config{
		Endpoint:        server.URL,
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &initial,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	if err := provider.refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "immutable content") {
		t.Fatalf("refresh error = %v", err)
	}
	details := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if !details.Value {
		t.Fatalf("provider replaced immutable revision: %#v", details)
	}
}

func TestProviderRefreshesImmediatelyFromSSE(t *testing.T) {
	initial := testSnapshot()
	updated := testSnapshot()
	updated.Revision = initial.Revision + 1
	updated.ETag = "snapshot-8"
	flag := updated.Flags["checkout.v2"]
	flag.Enabled = false
	flag.Rules = nil
	updated.Flags[flag.Key] = flag

	var current atomic.Pointer[Snapshot]
	current.Store(&initial)
	connected := make(chan struct{})
	push := make(chan struct{})
	var connectedOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v1/runtime/projects/checkout/environments/test/snapshot":
			snapshot := current.Load()
			if request.Header.Get("If-None-Match") == snapshot.ETag {
				writer.WriteHeader(http.StatusNotModified)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(snapshot)
		case "/api/v1/runtime/projects/checkout/environments/test/events":
			writer.Header().Set("Content-Type", "text/event-stream")
			writer.WriteHeader(http.StatusOK)
			flusher := writer.(http.Flusher)
			flusher.Flush()
			connectedOnce.Do(func() { close(connected) })
			select {
			case <-push:
				snapshot := current.Load()
				_, _ = fmt.Fprintf(writer, "event: snapshot\ndata: {\"revision\":%d,\"etag\":%q}\n\n", snapshot.Revision, snapshot.ETag)
				flusher.Flush()
				<-request.Context().Done()
			case <-request.Context().Done():
			}
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	provider, err := NewProvider(Config{
		Endpoint:        server.URL,
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		RetryInitial:    10 * time.Millisecond,
		RetryMax:        50 * time.Millisecond,
		Timeout:         time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()

	select {
	case <-connected:
	case <-time.After(time.Second):
		t.Fatal("SSE provider did not connect")
	}
	current.Store(&updated)
	close(push)

	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-provider.EventChannel():
			if event.EventType == openfeature.ProviderConfigChange {
				details := provider.BooleanEvaluation(context.Background(), "checkout.v2", true, nil)
				if details.Value || details.Reason != openfeature.DisabledReason {
					t.Fatalf("details after SSE refresh = %#v", details)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE configuration change")
		}
	}
}

func TestRefreshLoopRetriesInitialFailureWithBackoff(t *testing.T) {
	initial := testSnapshot()
	updated := testSnapshot()
	updated.Revision++
	updated.ETag = "snapshot-8"
	flag := updated.Flags["checkout.v2"]
	flag.Enabled = false
	flag.Rules = nil
	updated.Flags[flag.Key] = flag
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			http.Error(writer, "temporary", http.StatusServiceUnavailable)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(updated)
	}))
	defer server.Close()
	provider, err := NewProvider(Config{
		Endpoint:        server.URL,
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		RetryInitial:    10 * time.Millisecond,
		RetryMax:        40 * time.Millisecond,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()

	deadline := time.After(time.Second)
	for {
		select {
		case event := <-provider.EventChannel():
			if event.EventType == openfeature.ProviderConfigChange {
				if requests.Load() < 2 {
					t.Fatalf("snapshot requests = %d", requests.Load())
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for retry; requests = %d", requests.Load())
		}
	}
}

func TestBackoffAndJitter(t *testing.T) {
	provider := &Provider{
		config: Config{JitterRatio: 0.2},
		random: mathrand.New(mathrand.NewSource(7)),
	}
	base := 100 * time.Millisecond
	for range 100 {
		jittered := provider.jitterDuration(base)
		if jittered < 80*time.Millisecond || jittered > 120*time.Millisecond {
			t.Fatalf("jittered duration %s is outside expected bounds", jittered)
		}
	}
	if got := nextBackoff(500*time.Millisecond, 2*time.Second); got != time.Second {
		t.Fatalf("nextBackoff() = %s", got)
	}
	if got := nextBackoff(1500*time.Millisecond, 2*time.Second); got != 2*time.Second {
		t.Fatalf("capped nextBackoff() = %s", got)
	}
}
