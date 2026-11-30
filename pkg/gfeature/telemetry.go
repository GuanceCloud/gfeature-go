package gfeature

import (
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const instrumentationName = "github.com/GuanceCloud/gfeature-go/pkg/gfeature"

// TelemetryConfig injects application-owned OpenTelemetry providers. GFeature
// uses global providers when these are nil. DataKit mode owns its metrics.
type TelemetryConfig struct {
	Disabled       bool
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
}

type telemetryRuntime struct {
	tracer trace.Tracer
	direct *dataKitMeter

	evaluations       metric.Int64Counter
	evaluationLatency metric.Float64Histogram
	refreshes         metric.Int64Counter
	refreshLatency    metric.Float64Histogram
	healthChecks      metric.Int64Counter
	healthLatency     metric.Float64Histogram
	sseConnections    metric.Int64Counter
	sseEvents         metric.Int64Counter
	hookInvocations   metric.Int64Counter
	trackingEvents    metric.Int64Counter

	baseAttributes []attribute.KeyValue
}

func newTelemetry(config TelemetryConfig, project, environment string, mode Mode, logger *slog.Logger) (*telemetryRuntime, error) {
	if config.Disabled {
		return nil, nil
	}
	tracerProvider := config.TracerProvider
	if tracerProvider == nil {
		tracerProvider = otel.GetTracerProvider()
	}
	meterProvider := config.MeterProvider
	if meterProvider == nil {
		meterProvider = otel.GetMeterProvider()
	}

	direct, err := configuredDataKitMeter(logger)
	if err != nil {
		return nil, err
	}
	var meter metric.Meter
	if direct != nil {
		meter = direct
	} else {
		meter = meterProvider.Meter(instrumentationName)
	}
	runtime := &telemetryRuntime{
		direct: direct,
		tracer: tracerProvider.Tracer(instrumentationName),
		baseAttributes: []attribute.KeyValue{
			attribute.String("gfeature.project", project),
			attribute.String("gfeature.environment", environment),
			attribute.String("gfeature.mode", string(mode)),
			attribute.String("feature_flag.provider.name", "gfeature"),
		},
	}
	if runtime.evaluations, err = meter.Int64Counter("gfeature.evaluations", metric.WithDescription("Feature flag evaluations")); err != nil {
		return nil, fmt.Errorf("create evaluation counter: %w", err)
	}
	if runtime.evaluationLatency, err = meter.Float64Histogram("gfeature.evaluation.duration", metric.WithUnit("ms")); err != nil {
		return nil, fmt.Errorf("create evaluation duration histogram: %w", err)
	}
	if runtime.refreshes, err = meter.Int64Counter("gfeature.snapshot.refreshes", metric.WithDescription("Snapshot refresh attempts")); err != nil {
		return nil, fmt.Errorf("create refresh counter: %w", err)
	}
	if runtime.refreshLatency, err = meter.Float64Histogram("gfeature.snapshot.refresh.duration", metric.WithUnit("ms")); err != nil {
		return nil, fmt.Errorf("create refresh duration histogram: %w", err)
	}
	if runtime.healthChecks, err = meter.Int64Counter("gfeature.center.health_checks"); err != nil {
		return nil, fmt.Errorf("create health check counter: %w", err)
	}
	if runtime.healthLatency, err = meter.Float64Histogram("gfeature.center.health_check.duration", metric.WithUnit("ms")); err != nil {
		return nil, fmt.Errorf("create health check duration histogram: %w", err)
	}
	if runtime.sseConnections, err = meter.Int64Counter("gfeature.sse.connections"); err != nil {
		return nil, fmt.Errorf("create SSE connection counter: %w", err)
	}
	if runtime.sseEvents, err = meter.Int64Counter("gfeature.sse.events"); err != nil {
		return nil, fmt.Errorf("create SSE event counter: %w", err)
	}
	if runtime.hookInvocations, err = meter.Int64Counter("gfeature.hook.invocations"); err != nil {
		return nil, fmt.Errorf("create hook counter: %w", err)
	}
	if runtime.trackingEvents, err = meter.Int64Counter("gfeature.tracking.events"); err != nil {
		return nil, fmt.Errorf("create tracking counter: %w", err)
	}
	return runtime, nil
}

func (t *telemetryRuntime) attributes(extra ...attribute.KeyValue) []attribute.KeyValue {
	attributes := make([]attribute.KeyValue, 0, len(t.baseAttributes)+len(extra))
	attributes = append(attributes, t.baseAttributes...)
	return append(attributes, extra...)
}
