package gfeature

import (
	"context"
	"slices"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestProviderEmitsOpenTelemetrySignals(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() { _ = tracerProvider.Shutdown(context.Background()) }()
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer func() { _ = meterProvider.Shutdown(context.Background()) }()

	snapshot := testSnapshot()
	snapshot.Flags["fraction"] = Flag{Key: "fraction", Type: TypeNumber, OffVariant: "half", Variants: map[string]any{"half": 0.5, "integer": 42}}
	provider, err := NewProvider(Config{
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &snapshot,
		Telemetry: TelemetryConfig{
			TracerProvider:    tracerProvider,
			MeterProvider:     meterProvider,
			ExportedPipelines: collectedPipelines(reader),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		t.Fatal(err)
	}
	defer openfeature.Shutdown()
	details, err := openfeature.NewDefaultClient().BooleanValueDetails(
		context.Background(),
		"checkout.v2",
		false,
		openfeature.NewEvaluationContext("user-42", map[string]any{"plan": "pro"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !details.Value {
		t.Fatalf("details = %#v", details)
	}
	provider.Track(context.Background(), "checkout-completed", openfeature.NewEvaluationContext("user-42", nil), openfeature.NewTrackingEventDetails(1))

	mismatch := provider.IntEvaluation(context.Background(), "fraction", 42, nil)
	if mismatch.ProviderResolutionDetail.ResolutionDetail().ErrorCode != openfeature.TypeMismatchCode || mismatch.Value != 42 {
		t.Fatalf("unexpected fallback: %#v", mismatch)
	}
	spans := exporter.GetSpans()
	var typedErrors int
	foundObservedRevision := false
	failedEvaluationHasNoRevision := false
	for _, span := range spans {
		attrs := attribute.NewSet(span.Attributes...)
		key, _ := attrs.Value("gfeature.flag_key")
		if span.Name == "gfeature.evaluate" && key.AsString() == "checkout.v2" {
			revision, ok := attrs.Value("gfeature_snapshot_revision")
			foundObservedRevision = ok && revision.AsInt64() == snapshot.Revision
		}
		if span.Name == "gfeature.evaluate" && key.AsString() == "fraction" {
			outcome, _ := attrs.Value("gfeature.outcome")
			code, _ := attrs.Value("gfeature.error_code")
			if outcome.AsString() == "error" && code.AsString() == "TYPE_MISMATCH" {
				typedErrors++
				fallback, ok := attrs.Value("gfeature.fallback_variant")
				if !ok || fallback.AsString() != "integer" {
					t.Errorf("missing typed fallback: %v", attrs)
				}
			}
			_, ok := attrs.Value("gfeature_snapshot_revision")
			failedEvaluationHasNoRevision = !ok
		}
	}
	if typedErrors != 1 {
		t.Fatalf("got %d evaluation type errors, want one", typedErrors)
	}
	if !foundObservedRevision {
		t.Fatal("successful evaluation span omitted the applied snapshot revision")
	}
	if !failedEvaluationHasNoRevision {
		t.Fatal("failed default evaluation reported an applied snapshot revision")
	}
	foundSpan := false
	for _, span := range spans {
		if span.Name == "gfeature.evaluate" {
			foundSpan = true
			break
		}
	}
	if !foundSpan {
		t.Fatalf("evaluation span not found in %#v", spans)
	}

	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatal(err)
	}
	foundCounter := false
	foundDuration := false
	foundHook := false
	foundTracking := false
	for _, scope := range metrics.ScopeMetrics {
		for _, metric := range scope.Metrics {
			switch metric.Name {
			case "gfeature.evaluations":
				foundCounter = true
			case "gfeature.evaluation.duration":
				foundDuration = true
			case "gfeature.hook.invocations":
				foundHook = true
			case "gfeature.tracking.events":
				foundTracking = true
			}
		}
	}
	if !foundCounter || !foundDuration || !foundHook || !foundTracking {
		t.Fatalf("telemetry metrics missing: counter=%v duration=%v hook=%v tracking=%v", foundCounter, foundDuration, foundHook, foundTracking)
	}

	// A resolver interrupted before it produces a result must not emit a success.
	exporter.Reset()
	func() {
		defer func() {
			if recover() != "conversion interrupted" {
				t.Fatal("expected the converter panic to propagate")
			}
		}()
		resolveTyped(provider, context.Background(), "checkout.v2", false, nil, func(any) (bool, bool) {
			panic("conversion interrupted")
		}, "boolean")
	}()
	spans = exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("interrupted evaluation emitted %d spans", len(spans))
	}
	attrs := attribute.NewSet(spans[0].Attributes...)
	code, _ := attrs.Value("gfeature.error_code")
	fallback, ok := attrs.Value("gfeature.fallback_boolean")
	if code.AsString() != ErrorGeneral || !ok || fallback.AsBool() {
		t.Fatalf("interrupted evaluation attributes = %v", attrs)
	}
}

func TestMultiProviderTracksEachClientCallOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
	}{
		{"telemetry", false}, {"without telemetry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() { _ = meter.Shutdown(context.Background()) })
			type payment struct {
				buyer   string
				variant any
				amount  float64
			}
			var calls []payment
			snapshot := testSnapshot()
			config := Config{Project: "checkout", Environment: "test", InitialSnapshot: &snapshot,
				Telemetry: TelemetryConfig{Disabled: tc.disabled, MeterProvider: meter, ExportedPipelines: collectedPipelines(reader)},
				TrackingHandler: func(_ context.Context, event TrackingEvent) error {
					calls = append(calls, payment{event.TargetingKey, event.Attributes["variant"], event.Value})
					return nil
				},
			}
			primary, err := NewProvider(config)
			if err != nil {
				t.Fatal(err)
			}
			backup, err := NewProvider(config)
			if err != nil {
				t.Fatal(err)
			}
			root, err := NewMultiProvider(primary, backup)
			if err != nil {
				t.Fatal(err)
			}
			if tc.disabled {
				if err := primary.Init(openfeature.NewTargetlessEvaluationContext(nil)); err == nil {
					t.Fatal("disabled pipeline initialized")
				}
				return
			}
			if err = openfeature.SetProviderAndWait(root); err != nil {
				t.Fatal(err)
			}
			defer openfeature.Shutdown()
			if !primary.readyForEvaluation() || !backup.readyForEvaluation() {
				t.Fatal("children not initialized")
			}
			ctx := context.Background()
			client := openfeature.NewDefaultClient()
			buyer := openfeature.NewEvaluationContext("buyer", map[string]any{"plan": "pro"})
			details, err := client.BooleanValueDetails(ctx, "checkout.v2", false, buyer)
			if err != nil || details.Variant != "on" {
				t.Fatalf("group = %#v, error = %v", details, err)
			}
			other := openfeature.NewEvaluationContext("other", map[string]any{"plan": "free"})
			otherDetails, err := client.BooleanValueDetails(ctx, "checkout.v2", true, other)
			if err != nil || otherDetails.Variant != "off" {
				t.Fatalf("other group = %#v, error = %v", otherDetails, err)
			}
			client.Track(ctx, "paid", other, openfeature.NewTrackingEventDetails(5).Add("variant", otherDetails.Variant))
			for range 2 {
				client.Track(ctx, "paid", buyer, openfeature.NewTrackingEventDetails(19).Add("variant", details.Variant))
			}
			if !slices.Equal(calls, []payment{{"other", "off", 5}, {"buyer", "on", 19}, {"buyer", "on", 19}}) {
				t.Fatalf("payments = %v", calls)
			}
			var metrics metricdata.ResourceMetrics
			if err := reader.Collect(ctx, &metrics); err != nil {
				t.Fatal(err)
			}
			var count int64
			for _, scope := range metrics.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name == "gfeature.tracking.events" {
						for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
							count += p.Value
						}
					}
				}
			}
			if (!tc.disabled && count != 3) || (tc.disabled && count != 0) {
				t.Fatalf("payment counter = %d", count)
			}
		})
	}
}

func collectedPipelines(reader *sdkmetric.ManualReader) func() []string {
	return func() []string {
		var batch metricdata.ResourceMetrics
		if reader.Collect(context.Background(), &batch) != nil {
			return nil
		}
		return probeIDs(&batch)
	}
}

func newTestProvider(config Config) (*Provider, error) {
	reader := sdkmetric.NewManualReader()
	config.Telemetry.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	config.Telemetry.ExportedPipelines = collectedPipelines(reader)
	return NewProvider(config)
}
