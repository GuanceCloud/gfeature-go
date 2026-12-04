package gfeature

import (
	"context"
	"encoding/json"
	"github.com/open-feature/go-sdk/openfeature"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDataKitDeltaAndProviderIsolation(t *testing.T) {
	var fixture struct {
		Windows          []int
		Durations        []float64
		Summary, Buckets map[string]float64
	}
	raw, err := os.ReadFile("../../testdata/datakit-metrics/delta.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	var batches [][]metricPoint
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/write/metric" || r.Method != "POST" || r.Header.Get("X-Token") != "" {
			t.Error("bad DataKit request")
		}
		var points []metricPoint
		if err := json.NewDecoder(r.Body).Decode(&points); err != nil {
			t.Error(err)
		}
		batches = append(batches, points)
		w.WriteHeader(http.StatusServiceUnavailable) // ambiguous batch must not be replayed
	}))
	defer server.Close()
	t.Setenv("GFEATURE_METRICS_EXPORTER", "datakit")
	t.Setenv("GFEATURE_DATAKIT_METRICS_ENDPOINT", server.URL+"/v1/write/metric")
	reader := sdkmetric.NewManualReader()
	host := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	spans := tracetest.NewInMemoryExporter()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	snap := testSnapshot()
	p, err := NewProvider(Config{Project: snap.Project, Environment: snap.Environment, InitialSnapshot: &snap, Telemetry: TelemetryConfig{MeterProvider: host, TracerProvider: tracer}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Init(openfeature.NewTargetlessEvaluationContext(nil)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	labels := metric.WithAttributes(attribute.String("feature_flag.result.variant", "fixture"))
	for i, n := range fixture.Windows {
		for j := 0; j < n; j++ {
			p.BooleanEvaluation(ctx, "checkout.v2", false, nil)
		}
		if i == 0 {
			for _, value := range fixture.Durations {
				p.telemetry.evaluationLatency.Record(ctx, value, labels)
			}
			p.telemetry.direct.flush()
		}
	}
	p.Shutdown()
	p.Shutdown()
	if len(batches) != 2 {
		t.Fatalf("got %d batches", len(batches))
	}
	for i, batch := range batches {
		total := 0.0
		seen := map[string]float64{}
		for _, pt := range batch {
			if pt.Measurement != "otel_service" || pt.Tags["__temporality"] != "delta" {
				t.Fatal(pt)
			}
			total += pt.Fields["gfeature.evaluations"]
			if pt.Tags["feature_flag_result_variant"] != "fixture" {
				continue
			}
			if bucket, ok := pt.Fields["gfeature.evaluation.duration_bucket"]; ok {
				seen[pt.Tags["le"]] = bucket
				continue
			}
			for k, v := range fixture.Summary {
				if pt.Fields["gfeature.evaluation.duration_"+k] != v {
					t.Fatal(pt)
				}
			}
		}
		if total != float64(fixture.Windows[i]) {
			t.Fatalf("window %d: %g", i, total)
		}
		if i == 0 {
			if len(seen) != len(fixture.Buckets) {
				t.Fatal(seen)
			}
			for k, v := range fixture.Buckets {
				if seen[k] != v {
					t.Fatal(seen)
				}
			}
		}
	}
	if len(spans.GetSpans()) != 5 {
		t.Fatal("trace path lost")
	}
	app, _ := host.Meter("application").Int64Counter("business")
	app.Add(ctx, 1)
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil || len(rm.ScopeMetrics) != 1 || rm.ScopeMetrics[0].Scope.Name != "application" {
		t.Fatalf("host meter received SDK metrics: %v", rm)
	}
}

// Simulate a receiver that has read the POST but never returns an acknowledgement.
func TestDataKitLostAcknowledgementIsNotReplayed(t *testing.T) {
	var mu sync.Mutex
	var totals []float64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var points []metricPoint
		if err := json.NewDecoder(r.Body).Decode(&points); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		totals = append(totals, points[0].Fields["gfeature.evaluations"])
		first := len(totals) == 1
		mu.Unlock()
		if first {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("GFEATURE_METRICS_EXPORTER", "datakit")
	t.Setenv("GFEATURE_DATAKIT_METRICS_ENDPOINT", server.URL+"/v1/write/metric")
	meter, err := configuredDataKitMeter(slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	meter.client.Timeout = 100 * time.Millisecond
	labels := attribute.NewSet(attribute.String("gfeature.outcome", "success"))
	meter.record("gfeature.evaluations", 3, labels, false)
	meter.flush()
	meter.record("gfeature.evaluations", 2, labels, false)
	meter.flush()
	meter.flush()
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(totals, []float64{3, 2}) {
		t.Fatalf("batches after timeout = %v", totals)
	}
}
