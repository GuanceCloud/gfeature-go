package gfeature

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestProviderEmitsReadyAfterStaleRecovery(t *testing.T) {
	initial := testSnapshot()
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			http.Error(writer, "temporary", http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()

	provider, err := newTestProvider(Config{
		Endpoint:        server.URL,
		Project:         initial.Project,
		Environment:     initial.Environment,
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		RetryInitial:    10 * time.Millisecond,
		RetryMax:        20 * time.Millisecond,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()

	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateStale || diagnostics.LastErrorOp != "refresh" {
		t.Fatalf("stale diagnostics = %#v", diagnostics)
	}
	healthy.Store(true)
	assertProviderEvent(t, provider.EventChannel(), openfeature.ProviderReady)
	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateReady || diagnostics.LastError != "" {
		t.Fatalf("recovered diagnostics = %#v", diagnostics)
	}
}

func TestOpenFeatureClientStateRecoversFromStale(t *testing.T) {
	initial := testSnapshot()
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(writer, "temporary", http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
		Endpoint:        server.URL,
		Project:         initial.Project,
		Environment:     initial.Environment,
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	domain := t.Name()
	if err := openfeature.SetNamedProviderAndWait(domain, provider); err != nil {
		t.Fatal(err)
	}
	defer openfeature.Shutdown()
	client := openfeature.NewClient(domain)
	if client.State() != openfeature.ReadyState {
		t.Fatalf("initial client state = %s", client.State())
	}

	fail.Store(true)
	if err := provider.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh() succeeded during outage")
	}
	waitForClientState(t, client, openfeature.StaleState)
	fail.Store(false)
	if err := provider.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForClientState(t, client, openfeature.ReadyState)
}

func TestOpenFeatureClientStartsReadyWithDegradedDiagnostics(t *testing.T) {
	initial := testSnapshot()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "temporary", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
		Endpoint:        server.URL,
		Project:         initial.Project,
		Environment:     initial.Environment,
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		RetryInitial:    10 * time.Millisecond,
		RetryMax:        20 * time.Millisecond,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	domain := t.Name()
	if err := openfeature.SetNamedProviderAndWait(domain, provider); err != nil {
		t.Fatal(err)
	}
	defer openfeature.Shutdown()
	client := openfeature.NewClient(domain)
	if client.State() != openfeature.ReadyState {
		t.Fatalf("initial client state = %s", client.State())
	}
	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateStale {
		t.Fatalf("degraded diagnostics = %#v", diagnostics)
	}
	resolution, err := client.BooleanValue(context.Background(), "checkout.v2", false, openfeature.NewTargetlessEvaluationContext(map[string]any{"plan": "pro"}))
	if err != nil || !resolution {
		t.Fatalf("degraded provider did not serve its last valid snapshot: value=%t error=%v", resolution, err)
	}
}

func TestProviderInitIsIdempotentAndShutdownIsTerminal(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project:         snapshot.Project,
		Environment:     snapshot.Environment,
		InitialSnapshot: &snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	var _ openfeature.ContextAwareStateHandler = provider
	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateNotReady || diagnostics.SnapshotSource != SnapshotSourceInitial {
		t.Fatalf("initial diagnostics = %#v", diagnostics)
	}
	beforeInit := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, nil)
	if code := beforeInit.ProviderResolutionDetail.ResolutionDetail().ErrorCode; code != openfeature.ProviderNotReadyCode {
		t.Fatalf("evaluation before Init() error code = %q", code)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatalf("second Init() error = %v", err)
	}
	provider.Shutdown()
	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateNotReady {
		t.Fatalf("shutdown diagnostics = %#v", diagnostics)
	}
	afterShutdown := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, nil)
	if code := afterShutdown.ProviderResolutionDetail.ResolutionDetail().ErrorCode; code != openfeature.ProviderNotReadyCode {
		t.Fatalf("evaluation after Shutdown() error code = %q", code)
	}
	for name, operation := range map[string]func() error{
		"refresh":      func() error { return provider.Refresh(context.Background()) },
		"health":       func() error { return provider.CheckHealth(context.Background()) },
		"trusted keys": func() error { return provider.UpdateTrustedSigningKeys(nil) },
	} {
		if err := operation(); err == nil || !strings.Contains(err.Error(), "shut down") {
			t.Fatalf("%s after Shutdown() error = %v", name, err)
		}
	}
	provider.Track(context.Background(), "closed", openfeature.EvaluationContext{}, openfeature.TrackingEventDetails{})
	if diagnostics := provider.Diagnostics(); diagnostics.LastErrorOp != "track" {
		t.Fatalf("tracking after Shutdown() diagnostics = %#v", diagnostics)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil {
		t.Fatal("reinitialize after shutdown succeeded")
	}
	provider.Shutdown()
}

func TestProviderShutdownBeforeInitIsTerminal(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.Shutdown()
	if err := provider.Init(openfeature.EvaluationContext{}); err == nil {
		t.Fatal("Init() after shutdown succeeded")
	}
	root, err := NewMultiProvider(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Shutdown()
	if err := root.Init(openfeature.EvaluationContext{}); err == nil {
		t.Fatal("a new composite reopened an already shut-down child")
	}
}

func TestCompositeHandoffWaitsForInFlightWork(t *testing.T) {
	snapshot := testSnapshot()
	child, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot})
	if err != nil {
		t.Fatal(err)
	}
	user := openfeature.EvaluationContext{}
	if err := child.Init(user); err != nil {
		t.Fatal(err)
	}
	root, err := NewMultiProvider(child)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Shutdown()

	operation, finish, err := child.beginOperation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := child.ShutdownWithContext(ctx); err != context.DeadlineExceeded {
		t.Fatalf("shutdown = %v", err)
	}
	if operation.Err() != context.Canceled {
		t.Fatal("old operation is still running without cancellation")
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := root.InitWithContext(ctx, user); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("takeover during shutdown = %v", err)
	}
	finish()
	if err := root.Init(user); err != nil {
		t.Fatal(err)
	}
	if !child.readyForEvaluation() {
		t.Fatal("replacement did not initialize the child")
	}
}

func TestProviderShutdownDeadlineIsNotBlockedByHealthCheck(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	client := &http.Client{Transport: sseRoundTripper(func(request *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Status:     "204 No Content",
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    request,
		}, nil
	})}
	provider, err := newTestProvider(Config{
		Endpoint: "https://flags.example.test", Project: "checkout", Environment: "test",
		Mode: ModeRemoteOFREP, HTTPClient: client, Timeout: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	healthDone := make(chan error, 1)
	go func() { healthDone <- provider.CheckHealth(context.Background()) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("health check did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	startedAt := time.Now()
	if err := provider.ShutdownWithContext(ctx); err != context.DeadlineExceeded {
		t.Fatalf("ShutdownWithContext() error = %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 500*time.Millisecond {
		t.Fatalf("shutdown ignored deadline and took %s", elapsed)
	}
	if err := provider.CheckHealth(context.Background()); err == nil || !strings.Contains(err.Error(), "shut down") {
		t.Fatalf("health check after timed-out shutdown error = %v", err)
	}
	close(release)
	select {
	case <-healthDone:
	case <-time.After(time.Second):
		t.Fatal("canceled health check did not finish")
	}
	if err := provider.ShutdownWithContext(context.Background()); err != nil {
		t.Fatalf("second ShutdownWithContext() error = %v", err)
	}
}

func TestProviderShutdownDeadlineIsNotBlockedByInitialization(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	client := &http.Client{Transport: sseRoundTripper(func(request *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return &http.Response{
			StatusCode: http.StatusNoContent, Status: "204 No Content",
			Header: make(http.Header), Body: http.NoBody, Request: request,
		}, nil
	})}
	provider, err := newTestProvider(Config{
		Endpoint: "https://flags.example.test", Project: "checkout", Environment: "test",
		Mode: ModeRemoteOFREP, HTTPClient: client, Timeout: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	initDone := make(chan error, 1)
	go func() { initDone <- provider.Init(openfeature.EvaluationContext{}) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("initialization health check did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := provider.ShutdownWithContext(ctx); err != context.DeadlineExceeded {
		t.Fatalf("ShutdownWithContext() error = %v", err)
	}
	close(release)
	select {
	case err := <-initDone:
		if err == nil || !strings.Contains(err.Error(), "shut down") {
			t.Fatalf("Init() error after shutdown = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled initialization did not finish")
	}
	if err := provider.ShutdownWithContext(context.Background()); err != nil {
		t.Fatalf("second ShutdownWithContext() error = %v", err)
	}
}

func TestProviderInitHonorsCanceledContext(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := provider.InitWithContext(ctx, openfeature.EvaluationContext{}); err != context.Canceled {
		t.Fatalf("InitWithContext() error = %v", err)
	}
	if diagnostics := provider.Diagnostics(); diagnostics.State != ProviderStateNotReady {
		t.Fatalf("diagnostics = %#v", diagnostics)
	}
}

func TestProviderImplementsAllTypedResolutions(t *testing.T) {
	snapshot := testSnapshot()
	snapshot.Flags["number"] = Flag{Key: "number", Type: TypeNumber, Enabled: false, OffVariant: "value", Variants: map[string]any{"value": float64(3)}}
	snapshot.Flags["object"] = Flag{Key: "object", Type: TypeObject, Enabled: false, OffVariant: "value", Variants: map[string]any{"value": map[string]any{"color": "blue"}}}
	provider, err := newTestProvider(Config{Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	var _ openfeature.FeatureProvider = provider
	if got := provider.StringEvaluation(context.Background(), "disabled", "fallback", nil); got.Value != "off" {
		t.Fatalf("string resolution = %#v", got)
	}
	if got := provider.FloatEvaluation(context.Background(), "number", float64(maxSafeInteger+1), nil); got.Value != 3 {
		t.Fatalf("float resolution = %#v", got)
	}
	if got := provider.IntEvaluation(context.Background(), "number", 1<<60, nil); got.Value != 3 {
		t.Fatalf("int resolution = %#v", got)
	}
	if got := provider.ObjectEvaluation(context.Background(), "object", map[string]any{}, nil); got.Value.(map[string]any)["color"] != "blue" {
		t.Fatalf("object resolution = %#v", got)
	} else {
		got.Value.(map[string]any)["color"] = "red"
		again := provider.ObjectEvaluation(context.Background(), "object", map[string]any{}, nil)
		if again.Value.(map[string]any)["color"] != "blue" {
			t.Fatalf("object mutation escaped resolution boundary: %#v", again)
		}
	}
}

func TestStaleSnapshotWithFutureRefreshTimeFailsClosed(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project:         snapshot.Project,
		Environment:     snapshot.Environment,
		InitialSnapshot: &snapshot,
		MaxStale:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	provider.mu.Lock()
	provider.stale = true
	provider.lastRefresh = time.Now().Add(time.Hour)
	provider.mu.Unlock()

	resolution, _ := provider.resolveRaw(context.Background(), "disabled", "fallback", nil)
	if resolution.Value != "fallback" || resolution.ErrorCode != ErrorGeneral {
		t.Fatalf("resolution = %#v", resolution)
	}
}

func TestProviderUsesDynamicTokenSource(t *testing.T) {
	var mu sync.Mutex
	var headers []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		headers = append(headers, request.Header.Get("X-Token"))
		mu.Unlock()
		switch request.URL.Path {
		case "/healthz":
			writer.WriteHeader(http.StatusNoContent)
		case "/ofrep/v1/evaluate/flags/checkout.v2":
			_ = json.NewEncoder(writer).Encode(remoteResponse{Key: "checkout.v2", Value: true, Variant: "on", Reason: ReasonTargetingMatch})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	var tokens atomic.Int64
	provider, err := newTestProvider(Config{
		Endpoint:    server.URL,
		Project:     "checkout",
		Environment: "test",
		Mode:        ModeRemoteOFREP,
		TokenSource: func(context.Context) (string, error) {
			return "token-" + strconv.FormatInt(tokens.Add(1), 10), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	details := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if !details.Value {
		t.Fatalf("details = %#v", details)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(headers) != 2 || headers[0] != "token-1" || headers[1] != "token-2" {
		t.Fatalf("authorization headers = %#v", headers)
	}
}

func TestRemoteProviderHandlesOFREPCodeDefaultAndFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/ofrep/v1/evaluate/flags/missing-value":
			_, _ = writer.Write([]byte(`{"key":"missing-value","reason":"SPLIT","variant":"B","metadata":{"gfeature.flag_version":"R5"}}`))
		case "/ofrep/v1/evaluate/flags/code-default":
			_, _ = writer.Write([]byte(`{"key":"code-default","reason":"UNKNOWN"}`))
		case "/ofrep/v1/evaluate/flags/invalid":
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"key":"invalid","errorCode":"INVALID_CONTEXT","errorDetails":"bad context"}`))
		case "/ofrep/v1/evaluate/flags/scalar":
			_, _ = writer.Write([]byte(`{"key":"scalar","value":"not-an-object","reason":"DEFAULT"}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
		Endpoint:                 server.URL,
		Project:                  "checkout",
		Environment:              "test",
		Mode:                     ModeRemoteOFREP,
		DisableRemoteHealthCheck: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()

	missing := provider.BooleanEvaluation(context.Background(), "missing-value", false, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if missing.FlagMetadata["gfeature.flag_version"] != "R5" || missing.Value || missing.Variant != "" || missing.ResolutionDetail().ErrorCode != "PARSE_ERROR" {
		t.Fatalf("missing assigned value = %#v", missing)
	}
	codeDefault := provider.BooleanEvaluation(context.Background(), "code-default", true, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if !codeDefault.Value || codeDefault.ProviderResolutionDetail.ResolutionDetail().ErrorCode != "" {
		t.Fatalf("code default = %#v", codeDefault)
	}
	integerDefault := maxSafeInteger + 1
	integerCodeDefault := provider.IntEvaluation(context.Background(), "code-default", integerDefault, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if integerCodeDefault.Value != integerDefault || integerCodeDefault.ProviderResolutionDetail.ResolutionDetail().ErrorCode != "" {
		t.Fatalf("integer code default = %#v", integerCodeDefault)
	}
	invalid := provider.BooleanEvaluation(context.Background(), "invalid", false, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if invalid.ProviderResolutionDetail.ResolutionDetail().ErrorCode != openfeature.InvalidContextCode {
		t.Fatalf("invalid context = %#v", invalid)
	}
	objectDefault := map[string]any{"fallback": true}
	scalar := provider.ObjectEvaluation(context.Background(), "scalar", objectDefault, openfeature.FlattenedContext{"targetingKey": "user-1"})
	if !reflect.DeepEqual(scalar.Value, objectDefault) || scalar.ProviderResolutionDetail.ResolutionDetail().ErrorCode != openfeature.TypeMismatchCode {
		t.Fatalf("scalar object resolution = %#v", scalar)
	}
}

func TestProviderRejectsOversizedSnapshot(t *testing.T) {
	initial := testSnapshot()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"padding":"` + strings.Repeat("x", 2048) + `"}`))
	}))
	defer server.Close()
	provider, err := newTestProvider(Config{
		Endpoint:        server.URL,
		Project:         initial.Project,
		Environment:     initial.Environment,
		InitialSnapshot: &initial,
		DisableSSE:      true,
		RetryInitial:    time.Hour,
		RetryMax:        time.Hour,
		MaxPayloadBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	if err := provider.Refresh(context.Background()); err == nil || !strings.Contains(err.Error(), "exceeds 1024 bytes") {
		t.Fatalf("Refresh() error = %v", err)
	}
}

func TestProviderTrackingHandler(t *testing.T) {
	snapshot := testSnapshot()
	received := make(chan TrackingEvent, 1)
	provider, err := newTestProvider(Config{
		Project:         snapshot.Project,
		Environment:     snapshot.Environment,
		InitialSnapshot: &snapshot,
		TrackingHandler: func(_ context.Context, event TrackingEvent) error {
			received <- event
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()
	var _ openfeature.Tracker = provider
	provider.Track(
		context.Background(),
		"checkout-completed",
		openfeature.NewEvaluationContext("user-1", map[string]any{"plan": "pro"}),
		openfeature.NewTrackingEventDetails(99.5).Add("currency", "USD").Add(
			"createdAt", time.Date(2026, time.July, 1, 2, 3, 4, 0, time.UTC)),
	)
	event := <-received
	if event.Name != "checkout-completed" || event.TargetingKey != "user-1" || event.Value != 99.5 || event.Context["plan"] != "pro" || event.Attributes["currency"] != "USD" || event.Attributes["createdAt"] != "2026-07-01T02:03:04Z" {
		t.Fatalf("tracking event = %#v", event)
	}
	for _, subject := range []openfeature.EvaluationContext{
		openfeature.NewTargetlessEvaluationContext(map[string]any{"targetingKey": "buyer-7"}),
		openfeature.NewEvaluationContext("buyer-7", map[string]any{"targetingKey": "guest"}),
	} {
		provider.Track(context.Background(), "paid", subject, openfeature.NewTrackingEventDetails(1))
		if event := <-received; event.TargetingKey != "buyer-7" || event.Context["targetingKey"] != event.TargetingKey {
			t.Fatalf("inconsistent tracking subject: %#v", event)
		}
	}
	provider.config.TrackingHandler = func(context.Context, TrackingEvent) error { panic("boom") }
	provider.Track(context.Background(), "panic", openfeature.EvaluationContext{}, openfeature.NewTrackingEventDetails(1))
	if diagnostics := provider.Diagnostics(); diagnostics.LastErrorOp != "track" || !strings.Contains(diagnostics.LastError, "panicked") {
		t.Fatalf("panic diagnostics = %#v", diagnostics)
	}
}

func assertProviderEvent(t *testing.T, events <-chan openfeature.Event, expected openfeature.EventType) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.EventType == expected {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", expected)
		}
	}
}

func waitForClientState(t *testing.T, client *openfeature.Client, expected openfeature.State) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if client.State() == expected {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("client state = %s, want %s", client.State(), expected)
}
