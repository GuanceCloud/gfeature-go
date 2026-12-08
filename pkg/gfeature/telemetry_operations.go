package gfeature

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

func (t *telemetryRuntime) startEvaluation(ctx context.Context, flagKey string) (context.Context, func(Resolution)) {
	return t.startEvaluationAt(ctx, flagKey, time.Now())
}

func (t *telemetryRuntime) startEvaluationAt(ctx context.Context, flagKey string, started time.Time) (context.Context, func(Resolution)) {
	base := t.attributes(
		attribute.String("gfeature.flag_key", flagKey),
		attribute.String("feature_flag.key", flagKey),
	)
	ctx, span := t.tracer.Start(ctx, "gfeature.evaluate", trace.WithTimestamp(started), trace.WithAttributes(base...))
	return ctx, func(resolution Resolution) {
		outcome := "success"
		if resolution.ErrorCode != "" {
			outcome = "error"
			span.SetStatus(codes.Error, resolution.ErrorMessage)
		}
		attributes := append(base,
			attribute.String("gfeature.outcome", outcome),
			attribute.String("gfeature.reason", resolution.Reason),
			attribute.String("gfeature.error_code", resolution.ErrorCode),
			attribute.String("feature_flag.result.reason", resolution.Reason),
			attribute.String("feature_flag.result.variant", resolution.Variant),
			attribute.String("error.type", resolution.ErrorCode),
		)
		if resolution.ErrorCode != "" {
			if value, ok := resolution.Value.(bool); ok {
				attributes = append(attributes, attribute.Bool("gfeature.fallback_boolean", value))
			}
			if key, ok := resolution.Metadata["gfeature.fallback_variant"].(string); ok {
				attributes = append(attributes, attribute.String("gfeature.fallback_variant", key))
			}
		}
		metricAttrs := append([]attribute.KeyValue(nil), attributes...)
		for key, value := range resolution.Metadata {
			if resolution.ErrorCode != "" && key == "gfeature.fallback_variant" {
				continue
			}
			attr, ok := metadataAttribute(key, value)
			if !ok {
				continue
			}
			attributes = append(attributes, attr)
			if t.metricMetadataKeys[key] && (attr.Value.Type() != attribute.STRING || len(attr.Value.AsString()) <= 512) {
				metricAttrs = append(metricAttrs, attr)
			}
		}
		t.evaluations.Add(ctx, 1, metric.WithAttributes(metricAttrs...))
		t.evaluationLatency.Record(ctx, elapsedMilliseconds(started), metric.WithAttributes(metricAttrs...))
		span.SetAttributes(attributes[len(base):]...)
		var record otellog.Record
		record.SetTimestamp(time.Now())
		record.SetSeverity(otellog.SeverityInfo)
		record.SetBody(attribute.StringValue("gfeature.evaluate"))
		record.AddAttributes(attributes...)
		t.logs.Emit(ctx, record)
		span.End()
	}
}

func (t *telemetryRuntime) startRefresh(ctx context.Context) (context.Context, func(error)) {
	started := time.Now()
	ctx, span := t.tracer.Start(ctx, "gfeature.snapshot.refresh", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(t.baseAttributes...))
	return ctx, func(err error) {
		outcome := telemetryOutcome(err)
		attributes := t.attributes(attribute.String("gfeature.outcome", outcome))
		t.refreshes.Add(ctx, 1, metric.WithAttributes(attributes...))
		t.refreshLatency.Record(ctx, elapsedMilliseconds(started), metric.WithAttributes(attributes...))
		finishSpan(span, err, attribute.String("gfeature.outcome", outcome))
	}
}

func (t *telemetryRuntime) startHealthCheck(ctx context.Context) (context.Context, func(error)) {
	started := time.Now()
	ctx, span := t.tracer.Start(ctx, "gfeature.center.health_check", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(t.baseAttributes...))
	return ctx, func(err error) {
		outcome := telemetryOutcome(err)
		attributes := t.attributes(attribute.String("gfeature.outcome", outcome))
		t.healthChecks.Add(ctx, 1, metric.WithAttributes(attributes...))
		t.healthLatency.Record(ctx, elapsedMilliseconds(started), metric.WithAttributes(attributes...))
		finishSpan(span, err, attribute.String("gfeature.outcome", outcome))
	}
}

func (t *telemetryRuntime) startSSEConnection(ctx context.Context) (context.Context, func(error)) {
	ctx, span := t.tracer.Start(ctx, "gfeature.sse.connect", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(t.baseAttributes...))
	return ctx, func(err error) {
		outcome := telemetryOutcome(err)
		t.sseConnections.Add(ctx, 1, metric.WithAttributes(t.attributes(attribute.String("gfeature.outcome", outcome))...))
		finishSpan(span, err, attribute.String("gfeature.outcome", outcome))
	}
}

func (t *telemetryRuntime) recordSSEEvent(ctx context.Context, eventType string) {
	label := "other"
	if eventType == "snapshot" {
		label = "snapshot"
	}
	attributes := t.attributes(attribute.String("gfeature.sse.event_type", label))
	t.sseEvents.Add(ctx, 1, metric.WithAttributes(attributes...))
	trace.SpanFromContext(ctx).AddEvent("gfeature.sse.event", trace.WithAttributes(attributes...))
}

func (t *telemetryRuntime) recordHook(ctx context.Context, stage, flagKey string) {
	attributes := t.attributes(
		attribute.String("gfeature.hook.stage", stage),
		attribute.String("gfeature.flag_key", flagKey),
	)
	t.hookInvocations.Add(ctx, 1, metric.WithAttributes(attributes...))
	trace.SpanFromContext(ctx).AddEvent("gfeature.hook."+stage, trace.WithAttributes(attributes...))
}

func (t *telemetryRuntime) recordHookError(ctx context.Context, err error) {
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
}

func (t *telemetryRuntime) recordTracking(ctx context.Context, name string, err error) {
	attributes := t.attributes(
		attribute.String("gfeature.tracking.name", name),
		attribute.String("gfeature.outcome", telemetryOutcome(err)),
	)
	t.trackingEvents.Add(ctx, 1, metric.WithAttributes(attributes...))
	trace.SpanFromContext(ctx).AddEvent("gfeature.track", trace.WithAttributes(attributes...))
}

func finishSpan(span trace.Span, err error, attributes ...attribute.KeyValue) {
	span.SetAttributes(attributes...)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

func telemetryOutcome(err error) string {
	if err != nil {
		return "error"
	}
	return "success"
}

func elapsedMilliseconds(started time.Time) float64 {
	return float64(time.Since(started)) / float64(time.Millisecond)
}
