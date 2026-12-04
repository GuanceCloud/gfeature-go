package gfeature

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

func TestProviderImplementsOpenFeatureAndUsesInitialSnapshot(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &snapshot,
	})
	if err != nil {
		t.Fatalf("newTestProvider() error = %v", err)
	}
	mutated := snapshot.Flags["checkout.v2"]
	mutated.Enabled = false
	snapshot.Flags[mutated.Key] = mutated
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	defer provider.Shutdown()
	if len(provider.Hooks()) != 1 {
		t.Fatalf("provider hooks = %d, want 1", len(provider.Hooks()))
	}

	details := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"plan": "pro"})
	if !details.Value || details.Variant != "on" || details.Reason != openfeature.TargetingMatchReason {
		t.Fatalf("details = %#v", details)
	}
}

func TestProviderThroughOpenFeatureClient(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &snapshot,
	})
	if err != nil {
		t.Fatalf("newTestProvider() error = %v", err)
	}
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		t.Fatalf("SetProviderAndWait() error = %v", err)
	}
	defer openfeature.Shutdown()

	client := openfeature.NewDefaultClient()
	details, err := client.BooleanValueDetails(
		context.Background(),
		"checkout.v2",
		false,
		openfeature.NewEvaluationContext("user-42", map[string]any{"plan": "pro"}),
	)
	if err != nil {
		t.Fatalf("BooleanValueDetails() error = %v", err)
	}
	if !details.Value || details.Variant != "on" {
		t.Fatalf("details = %#v", details)
	}
}

func TestProviderRejectsNonInteroperableContextValues(t *testing.T) {
	snapshot := testSnapshot()
	provider, err := newTestProvider(Config{
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatal(err)
	}
	defer provider.Shutdown()

	circular := map[string]any{}
	circular["self"] = circular
	contexts := []openfeature.FlattenedContext{
		{"value": maxSafeInteger + 1},
		{"value": float64(maxSafeInteger + 1)},
		{"value": circular},
		{"value": string([]byte{0xff})},
		{string([]byte{0xff}): true},
	}
	for _, evaluationContext := range contexts {
		details := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, evaluationContext)
		if details.Value || details.ProviderResolutionDetail.ResolutionDetail().ErrorCode != openfeature.InvalidContextCode {
			t.Fatalf("context %#v produced %#v", evaluationContext, details)
		}
	}
	timestamp := time.Date(2026, time.July, 1, 2, 3, 4, 120_000_000, time.FixedZone("UTC+8", 8*3600))
	normalized, err := normalizeEvaluationContext(openfeature.FlattenedContext{"createdAt": timestamp})
	if err != nil || normalized["createdAt"] != "2026-06-30T18:03:04.12Z" {
		t.Fatalf("datetime context normalization = %#v, %v", normalized, err)
	}
}

func TestProviderRefreshesSnapshotAndEmitsConfigurationChange(t *testing.T) {
	initial := testSnapshot()
	updated := testSnapshot()
	updated.Revision = 8
	updated.ETag = "snapshot-8"
	delete(updated.Flags, "disabled")
	updated.Flags["checkout.v2"] = Flag{
		Key:        "checkout.v2",
		Type:       TypeBoolean,
		Enabled:    false,
		OffVariant: "off",
		Variants:   map[string]any{"on": true, "off": false},
	}
	initial = withSnapshotChecksum(t, initial)
	updated = withSnapshotChecksum(t, updated)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("If-None-Match") == initial.ETag {
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(updated)
			return
		}
		_ = json.NewEncoder(writer).Encode(initial)
	}))
	defer server.Close()

	provider, err := newTestProvider(Config{
		Endpoint:        server.URL,
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &initial,
		RefreshInterval: time.Hour,
		DisableSSE:      true,
	})
	if err != nil {
		t.Fatalf("newTestProvider() error = %v", err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	defer provider.Shutdown()

	select {
	case event := <-provider.EventChannel():
		if event.EventType != openfeature.ProviderConfigChange {
			t.Fatalf("event type = %v", event.EventType)
		}
		if !slices.Contains(event.FlagChanges, "disabled") {
			t.Fatalf("configuration change omitted deleted flag: %v", event.FlagChanges)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for configuration change event")
	}

	details := provider.BooleanEvaluation(context.Background(), "checkout.v2", true, nil)
	if details.Value || details.Reason != openfeature.DisabledReason {
		t.Fatalf("details after refresh = %#v", details)
	}
	removed := provider.StringEvaluation(context.Background(), "disabled", "fallback", nil)
	if removed.Value != "fallback" || removed.Variant != "" || removed.ResolutionDetail().ErrorCode != openfeature.FlagNotFoundCode {
		t.Fatalf("deleted flag after refresh = %#v", removed)
	}
}

func TestRemoteProviderUsesOFREPEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/healthz":
			writer.WriteHeader(http.StatusNoContent)
		case "/ofrep/v1/evaluate/flags/checkout.v2":
			_ = json.NewEncoder(writer).Encode(remoteResponse{
				Key:     "checkout.v2",
				Value:   true,
				Variant: "on",
				Reason:  ReasonTargetingMatch,
			})
		default:
			t.Fatalf("path = %s", request.URL.Path)
		}
	}))
	defer server.Close()

	provider, err := newTestProvider(Config{
		Endpoint:    server.URL,
		Project:     "checkout",
		Environment: "test",
		Mode:        ModeRemoteOFREP,
	})
	if err != nil {
		t.Fatalf("newTestProvider() error = %v", err)
	}
	if err := provider.Init(openfeature.EvaluationContext{}); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	defer provider.Shutdown()

	details := provider.BooleanEvaluation(context.Background(), "checkout.v2", false, nil)
	if !details.Value || details.Variant != "on" {
		t.Fatalf("remote details = %#v", details)
	}
}
