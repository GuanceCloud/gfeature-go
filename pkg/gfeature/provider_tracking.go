package gfeature

import (
	"context"
	"fmt"
	"math"

	"github.com/open-feature/go-sdk/openfeature"
)

// TrackingEvent is the provider-neutral representation passed to an
// application-owned TrackingHandler.
type TrackingEvent struct {
	Name         string
	TargetingKey string
	Context      map[string]any
	Value        float64
	Attributes   map[string]any
}

type TrackingHandler func(context.Context, TrackingEvent) error

// Track implements the optional OpenFeature tracking contract. If no handler
// is configured, the event is still represented in OpenTelemetry signals.
func (p *Provider) Track(ctx context.Context, name string, evaluationContext openfeature.EvaluationContext, details openfeature.TrackingEventDetails) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !p.readyForEvaluation() {
		p.recordTrackingFailure(ctx, name, fmt.Errorf("provider is not initialized"))
		return
	}
	flatContext := openfeature.FlattenedContext(evaluationContext.Attributes())
	if evaluationContext.TargetingKey() != "" {
		flatContext["targetingKey"] = evaluationContext.TargetingKey()
	}
	normalizedContext, err := normalizeEvaluationContext(flatContext)
	if err != nil {
		p.recordTrackingFailure(ctx, name, err)
		return
	}
	normalizedAttributes, err := normalizeEvaluationContext(openfeature.FlattenedContext(details.Attributes()))
	if err != nil {
		p.recordTrackingFailure(ctx, name, err)
		return
	}
	value := details.Value()
	if math.IsNaN(value) || math.IsInf(value, 0) {
		p.recordTrackingFailure(ctx, name, fmt.Errorf("tracking value must be finite"))
		return
	}
	targetingKey, _ := normalizedContext["targetingKey"].(string)
	event := TrackingEvent{
		Name:         name,
		TargetingKey: targetingKey,
		Context:      normalizedContext,
		Value:        value,
		Attributes:   normalizedAttributes,
	}
	err = nil
	if p.config.TrackingHandler != nil {
		err = callTrackingHandler(p.config.TrackingHandler, ctx, event)
		if err != nil {
			p.recordError("track", err)
		}
	}
	if err == nil {
		p.clearError("track")
	}
	if p.telemetry != nil {
		p.telemetry.recordTracking(ctx, name, err)
	}
}

func (p *Provider) recordTrackingFailure(ctx context.Context, name string, err error) {
	p.recordError("track", err)
	if p.telemetry != nil {
		p.telemetry.recordTracking(ctx, name, err)
	}
}

func callTrackingHandler(handler TrackingHandler, ctx context.Context, event TrackingEvent) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("tracking handler panicked: %v", recovered)
		}
	}()
	return handler(ctx, event)
}
