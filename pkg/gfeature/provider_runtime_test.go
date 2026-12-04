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
	provider, err := newTestProvider(Config{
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

func TestMultiProviderStartsWithOneHealthyChildAndStopsPolling(t *testing.T) {
	for _, healthyIndex := range []int{0, 1, -1} {
		t.Run(fmt.Sprintf("healthy=%d", healthyIndex), func(t *testing.T) {
			ctx := context.Background()
			snapshot := withSnapshotChecksum(t, testSnapshot())
			interval := 10 * time.Millisecond
			var requests atomic.Int32
			polled := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					http.Error(w, "offline", http.StatusServiceUnavailable)
					return
				}
				if requests.Add(1) == 2 {
					close(polled)
				}
				_ = json.NewEncoder(w).Encode(snapshot)
			}))
			defer server.Close()

			var children []*Provider
			var payments []int
			for i := range 2 {
				config := Config{Project: "checkout", Environment: "test", Endpoint: server.URL,
					Mode: ModeRemoteOFREP, TrackingHandler: func(context.Context, TrackingEvent) error {
						payments = append(payments, i)
						return nil
					}}
				if i == healthyIndex {
					config.Mode = ModeLocalSnapshot
					config.RefreshInterval = interval
					config.DisableSSE, config.DisableJitter = true, true
				}
				child, err := newTestProvider(config)
				if err != nil {
					t.Fatal(err)
				}
				defer child.Shutdown()
				children = append(children, child)
			}
			root, err := NewMultiProvider(children...)
			if err != nil {
				t.Fatal(err)
			}
			err = openfeature.SetProviderAndWait(root)
			t.Cleanup(openfeature.Shutdown)
			user := openfeature.NewEvaluationContext("buyer", map[string]any{"plan": "pro"})
			client := openfeature.NewDefaultClient()
			if healthyIndex == -1 {
				if err == nil || !strings.Contains(err.Error(), "503") {
					t.Fatalf("startup error = %v", err)
				}
				client.Track(ctx, "paid", user, openfeature.NewTrackingEventDetails(1))
				if len(payments) != 0 {
					t.Fatalf("payments with no ready child = %v", payments)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				details, err := client.BooleanValueDetails(ctx, "checkout.v2", false, user)
				if err != nil || details.Variant != "on" {
					t.Fatalf("group = %v, error = %v", details.Variant, err)
				}
				client.Track(ctx, "paid", user, openfeature.NewTrackingEventDetails(1))
				if len(payments) != 1 || payments[0] != healthyIndex {
					t.Fatalf("payments = %v", payments)
				}
				select {
				case <-polled:
				case <-time.After(2 * time.Second):
					t.Fatal("healthy child did not poll")
				}
			}
			openfeature.Shutdown()
			before := requests.Load()
			time.Sleep(3 * interval)
			if requests.Load() != before {
				t.Fatal("child continued polling after shutdown")
			}
			for _, child := range children {
				if !child.isClosed() {
					t.Fatal("child still open after shutdown")
				}
			}
		})
	}
}

// OpenFeature retires replaced providers asynchronously.
type observedShutdown struct {
	openfeature.FeatureProvider
	openfeature.ContextAwareStateHandler
	done chan struct{}
}

func (p *observedShutdown) ShutdownWithContext(ctx context.Context) error {
	err := p.ContextAwareStateHandler.ShutdownWithContext(ctx)
	close(p.done)
	return err
}

func paymentProvider(t *testing.T, variant string, payments *[]string) *Provider {
	t.Helper()
	snapshot := testSnapshot()
	flag := snapshot.Flags["checkout.v2"]
	flag.Enabled, flag.OffVariant = false, variant
	snapshot.Flags[flag.Key] = flag
	p, err := newTestProvider(Config{Project: "checkout", Environment: "test", InitialSnapshot: &snapshot,
		TrackingHandler: func(context.Context, TrackingEvent) error {
			*payments = append(*payments, variant)
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMultiProviderKeepsSharedChildUntilLastBindingCloses(t *testing.T) {
	for _, retire := range []string{"direct", "composite"} {
		t.Run(retire, func(t *testing.T) {
			t.Cleanup(openfeature.Shutdown)
			var payments []string
			primary, backup := paymentProvider(t, "on", &payments), paymentProvider(t, "off", &payments)
			root, err := NewMultiProvider(primary, backup)
			if err != nil {
				t.Fatal(err)
			}
			watched := &observedShutdown{done: make(chan struct{})}
			var kept openfeature.FeatureProvider
			if retire == "direct" {
				watched.FeatureProvider, watched.ContextAwareStateHandler, kept = primary, primary, root
			} else {
				watched.FeatureProvider, watched.ContextAwareStateHandler, kept = root, root, primary
			}
			if err := openfeature.SetNamedProviderAndWait("retiring", watched); err != nil {
				t.Fatal(err)
			}
			if err := openfeature.SetNamedProviderAndWait("kept", kept); err != nil {
				t.Fatal(err)
			}
			client := openfeature.NewClient("kept")
			ctx := context.Background()
			user := openfeature.NewEvaluationContext("buyer", nil)
			pay := func() {
				t.Helper()
				result, err := client.BooleanValueDetails(ctx, "checkout.v2", false, user)
				if err != nil || result.Variant != "on" {
					t.Fatalf("group = %q, error = %v", result.Variant, err)
				}
				client.Track(ctx, "paid", user, openfeature.NewTrackingEventDetails(1))
			}
			pay()
			if err := openfeature.SetNamedProviderAndWait("retiring", paymentProvider(t, "off", &payments)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-watched.done:
			case <-time.After(2 * time.Second):
				t.Fatal("OpenFeature did not retire the replaced provider")
			}
			pay()
			if len(payments) != 2 || payments[0] != "on" || payments[1] != "on" {
				t.Fatalf("payments = %v", payments)
			}
			openfeature.Shutdown()
			if !primary.isClosed() || !backup.isClosed() {
				t.Fatal("a child remained open after its last binding closed")
			}
		})
	}
}

// Hold the replacement's initialization until OpenFeature has retired the old binding.
type afterRetirement struct {
	openfeature.FeatureProvider
	openfeature.ContextAwareStateHandler
	openfeature.Tracker
	retired <-chan struct{}
}

func (p *afterRetirement) InitWithContext(ctx context.Context, eval openfeature.EvaluationContext) error {
	select {
	case <-p.retired:
		return p.ContextAwareStateHandler.InitWithContext(ctx, eval)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestSameDomainHandoffKeepsPrimaryAndPayment(t *testing.T) {
	for _, direction := range []string{"direct to composite", "composite to direct", "composite to composite"} {
		t.Run(direction, func(t *testing.T) {
			t.Cleanup(openfeature.Shutdown)
			var payments []string
			primary := paymentProvider(t, "on", &payments)
			group := func() *MultiProvider {
				root, err := NewMultiProvider(primary, paymentProvider(t, "off", &payments))
				if err != nil {
					t.Fatal(err)
				}
				return root
			}
			previous := &observedShutdown{done: make(chan struct{})}
			next := &afterRetirement{retired: previous.done}
			if direction == "direct to composite" {
				previous.FeatureProvider, previous.ContextAwareStateHandler = primary, primary
			} else {
				old := group()
				previous.FeatureProvider, previous.ContextAwareStateHandler = old, old
			}
			if direction == "composite to direct" {
				next.FeatureProvider, next.ContextAwareStateHandler, next.Tracker = primary, primary, primary
			} else {
				root := group()
				next.FeatureProvider, next.ContextAwareStateHandler, next.Tracker = root, root, root
			}
			if err := openfeature.SetNamedProviderAndWait("shop", previous); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := openfeature.SetNamedProviderWithContextAndWait(ctx, "shop", next); err != nil {
				t.Fatal(err)
			}
			user := openfeature.NewEvaluationContext("buyer", nil)
			client := openfeature.NewClient("shop")
			details, err := client.BooleanValueDetails(ctx, "checkout.v2", false, user)
			if err != nil || details.Variant != "on" {
				t.Fatalf("variant = %q, error = %v", details.Variant, err)
			}
			client.Track(ctx, "paid", user, openfeature.NewTrackingEventDetails(1))
			if len(payments) != 1 || payments[0] != "on" {
				t.Fatalf("payments = %v", payments)
			}
		})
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
	for _, c := range []Config{config, {Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot}} {
		if _, err := newTestProvider(c); err == nil {
			t.Fatal("provider accepted a signed snapshot")
		}
	}
}

func TestProviderRejectsChangedContentAtSameRevision(t *testing.T) {
	initial := testSnapshot()
	changed := testSnapshot()
	flag := changed.Flags["checkout.v2"]
	flag.Enabled = false
	flag.Rules = nil
	changed.Flags[flag.Key] = flag
	changed = withSnapshotChecksum(t, changed)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(changed)
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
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
	if details.Value || details.ProviderResolutionDetail.ResolutionDetail().ErrorCode != ErrorProviderNotReady {
		t.Fatalf("provider did not fail closed on immutable revision conflict: %#v", details)
	}
	if current := provider.currentSnapshot(); current == nil || current.Revision != initial.Revision || sameRevisionSnapshot(*current, changed) {
		t.Fatalf("provider replaced immutable revision: %#v", current)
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
	updated = withSnapshotChecksum(t, updated)

	var current atomic.Pointer[Snapshot]
	initial = withSnapshotChecksum(t, initial)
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

	provider, err := newTestProvider(Config{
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
	updated = withSnapshotChecksum(t, updated)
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
	provider, err := newTestProvider(Config{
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
