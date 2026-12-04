package gfeature

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestEvaluationRequiresConfigurationOnly(t *testing.T) {
	for _, mode := range []Mode{ModeLocalSnapshot, ModeRemoteOFREP} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
			t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				fmt.Fprint(w, `{"key":"checkout.v2","value":true,"variant":"on","reason":"STATIC"}`)
			}))
			defer server.Close()
			snapshot := testSnapshot()
			cfg := Config{Mode: mode, Project: snapshot.Project, Environment: snapshot.Environment, InitialSnapshot: &snapshot, DisableRemoteHealthCheck: true}
			if mode == ModeRemoteOFREP {
				cfg.Endpoint = server.URL
				cfg.InitialSnapshot = nil
			}
			subject := openfeature.NewTargetlessEvaluationContext(nil)
			read := func(provider *Provider) openfeature.BoolResolutionDetail {
				return provider.BooleanEvaluation(context.Background(), "checkout.v2", false, openfeature.FlattenedContext{"targetingKey": "user", "plan": "pro"})
			}
			for _, config := range []TelemetryConfig{{}, {Disabled: true}} {
				cfg.Telemetry = config
				p, err := NewProvider(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err = p.Init(subject); err == nil || !strings.Contains(err.Error(), "OpenTelemetry Metrics") {
					t.Fatalf("init: %v", err)
				}
				if r := read(p); r.ResolutionDetail().ErrorCode != openfeature.ProviderNotReadyCode {
					t.Fatalf("allowed without export: %+v", r)
				}
				p.Shutdown()
			}
			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			defer meter.Shutdown(context.Background())
			cfg.Telemetry = TelemetryConfig{MeterProvider: meter, ExportedPipelines: func() []string {
				t.Fatal("evaluation contacted a receipt callback")
				return nil
			}}
			p, err := NewProvider(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Shutdown()
			if err = p.Init(subject); err != nil {
				t.Fatal(err)
			}
			if r := read(p); !r.Value {
				t.Fatalf("first evaluation: %+v", r)
			}
			if r := read(p); !r.Value {
				t.Fatalf("evaluation during outage: %+v", r)
			}
			if r := read(p); !r.Value {
				t.Fatalf("recovery: %+v", r)
			}
			if mode == ModeRemoteOFREP && calls.Load() != 3 {
				t.Fatalf("OFREP received %d calls", calls.Load())
			}
			var batch metricdata.ResourceMetrics
			if err := reader.Collect(context.Background(), &batch); err != nil {
				t.Fatal(err)
			}
			var evaluations int64
			for _, scope := range batch.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name == "gfeature.evaluations" {
						for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
							evaluations += p.Value
						}
					}
				}
			}
			if evaluations != 3 {
				t.Fatalf("recorded %d evaluations", evaluations)
			}
		})
	}
}

// A collector can acknowledge an HTTP request while rejecting the batch's points.
func TestObservedOTLPExporterReportsPartialRejectionAndShutdown(t *testing.T) {
	var reject atomic.Bool
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		if reject.Load() {
			reply, err := proto.Marshal(&collectormetrics.ExportMetricsServiceResponse{
				PartialSuccess: &collectormetrics.ExportMetricsPartialSuccess{RejectedDataPoints: 1},
			})
			if err != nil {
				t.Error(err)
			}
			_, _ = w.Write(reply)
		}
	}))
	defer collector.Close()
	ctx := context.Background()
	exporter, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(collector.URL))
	if err != nil {
		t.Fatal(err)
	}
	observed := ObserveMetricExporter(exporter)
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(observed)))
	counter, err := meter.Meter(instrumentationName).Int64Counter("gfeature.evaluations")
	if err != nil {
		t.Fatal(err)
	}
	probe := func() {
		counter.Add(ctx, 0, metric.WithAttributes(attribute.String("gfeature.pipeline.id", "example")))
	}
	probe()
	if err := meter.ForceFlush(ctx); err != nil || len(observed.ExportedPipelines()) != 1 {
		t.Fatalf("successful export: %v", err)
	}
	reject.Store(true)
	probe()
	_ = meter.ForceFlush(ctx)
	if len(observed.ExportedPipelines()) != 0 {
		t.Fatal("partial rejection left pipeline ready")
	}
	reject.Store(false)
	probe()
	if err := meter.ForceFlush(ctx); err != nil || len(observed.ExportedPipelines()) != 1 {
		t.Fatalf("recovery: %v", err)
	}
	if err := meter.Shutdown(ctx); err != nil || len(observed.ExportedPipelines()) != 0 {
		t.Fatalf("shutdown: %v", err)
	}
}

type exporterWithFlushFailure struct {
	sdkmetric.Exporter
}

func (exporterWithFlushFailure) ForceFlush(context.Context) error {
	return fmt.Errorf("flush failed")
}

func TestObservedExporterInvalidatesReceiptsOnFlushFailure(t *testing.T) {
	observed := ObserveMetricExporter(exporterWithFlushFailure{})
	observed.acknowledged["previously-exported"] = time.Now()
	if err := observed.ForceFlush(context.Background()); err == nil || len(observed.ExportedPipelines()) != 0 {
		t.Fatalf("failed flush left receipts: %v", observed.ExportedPipelines())
	}
}

func TestDataWayMetricsExporterList(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://localhost/otel/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_HEADERS", "X-Token=test,To-Headless=true")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
	for _, tc := range []struct {
		exporters string
		want      bool
	}{{"", true}, {"console, otlp", true}, {"otlp,console", true}, {"console", false}, {"none,otlp", false}, {"my-otlp", false}} {
		t.Setenv("OTEL_METRICS_EXPORTER", tc.exporters)
		if got := datawayMetricsConfigured(); got != tc.want {
			t.Errorf("exporters %q: got %t, want %t", tc.exporters, got, tc.want)
		}
	}
}
