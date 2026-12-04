package gfeature

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// ObservedMetricExporter preserves the application's exporter and reports which
// GFeature providers have sent a probe through a successfully exported batch.
type ObservedMetricExporter struct {
	metric.Exporter
	mu           sync.RWMutex
	acknowledged map[string]time.Time
	closed       bool
}

// Deprecated: applications can attach their exporter directly to the metric reader.
func ObserveMetricExporter(exporter metric.Exporter) *ObservedMetricExporter {
	return &ObservedMetricExporter{Exporter: exporter, acknowledged: make(map[string]time.Time)}
}

func (o *ObservedMetricExporter) Export(ctx context.Context, batch *metricdata.ResourceMetrics) error {
	err := o.Exporter.Export(ctx, batch)
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		clear(o.acknowledged)
		return err
	}
	if o.closed {
		return nil
	}
	for id, last := range o.acknowledged {
		if time.Since(last) >= 2*time.Minute {
			delete(o.acknowledged, id)
		}
	}
	for _, id := range probeIDs(batch) {
		o.acknowledged[id] = time.Now()
	}
	return nil
}

func probeIDs(batch *metricdata.ResourceMetrics) []string {
	var ids []string
	for _, scope := range batch.ScopeMetrics {
		if scope.Scope.Name != instrumentationName {
			continue
		}
		for _, m := range scope.Metrics {
			if m.Name != "gfeature.evaluations" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				continue
			}
			for _, point := range sum.DataPoints {
				if value, ok := point.Attributes.Value("gfeature.pipeline.id"); ok && point.Value == 0 {
					ids = append(ids, value.AsString())
				}
			}
		}
	}
	return ids
}

func (o *ObservedMetricExporter) ExportedPipelines() []string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	ids := make([]string, 0, len(o.acknowledged))
	for id, last := range o.acknowledged {
		if time.Since(last) < 2*time.Minute {
			ids = append(ids, id)
		}
	}
	return ids
}

func (o *ObservedMetricExporter) ForceFlush(ctx context.Context) error {
	err := o.Exporter.ForceFlush(ctx)
	if err != nil {
		o.mu.Lock()
		clear(o.acknowledged)
		o.mu.Unlock()
	}
	return err
}

func (o *ObservedMetricExporter) Shutdown(ctx context.Context) error {
	o.mu.Lock()
	o.closed = true
	clear(o.acknowledged)
	o.mu.Unlock()
	return o.Exporter.Shutdown(ctx)
}
