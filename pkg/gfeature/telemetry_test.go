package gfeature

import (
	"context"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"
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
	provider, err := NewProvider(Config{
		Project:         "checkout",
		Environment:     "test",
		InitialSnapshot: &snapshot,
		Telemetry: TelemetryConfig{
			TracerProvider: tracerProvider,
			MeterProvider:  meterProvider,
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

	spans := exporter.GetSpans()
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
}
