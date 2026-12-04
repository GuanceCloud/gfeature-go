package gfeature

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

var durationBounds = [...]int{1, 5, 10, 25, 50, 100, 250, 500, 1000, 5000}

type metricPoint struct {
	Measurement string             `json:"measurement"`
	Tags        map[string]string  `json:"tags"`
	Fields      map[string]float64 `json:"fields"`
	Time        int64              `json:"time"`
}

type seriesKey struct {
	name       string
	attributes attribute.Distinct
}

type metricSeries struct {
	name          string
	tags          map[string]string
	count         int
	sum, min, max float64
	buckets       [len(durationBounds) + 1]int
	histogram     bool
}

// DataKit owns only this provider's metrics. A batch is detached before I/O
// and sent at most once, including when the response to a write is lost.
type dataKitMeter struct {
	noop.Meter
	endpoint    string
	client      *http.Client
	resource    map[string]string
	mu, sending sync.Mutex
	logger      *slog.Logger
	series      map[seriesKey]*metricSeries
	timer       *time.Timer
}

func configuredDataKitMeter(logger *slog.Logger) (*dataKitMeter, error) {
	switch os.Getenv("GFEATURE_METRICS_EXPORTER") {
	case "", "otel":
		return nil, nil
	case "datakit":
	default:
		return nil, fmt.Errorf("GFEATURE_METRICS_EXPORTER must be otel or datakit")
	}
	endpoint := os.Getenv("GFEATURE_DATAKIT_METRICS_ENDPOINT")
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Path != "/v1/write/metric" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("GFEATURE_DATAKIT_METRICS_ENDPOINT must be an HTTP(S) /v1/write/metric URL")
	}
	host, _ := os.Hostname()
	tags := map[string]string{"scope_name": instrumentationName, "service_instance_id": host + ":" + strconv.Itoa(os.Getpid()), "__temporality": "delta"}
	if service := os.Getenv("OTEL_SERVICE_NAME"); service != "" {
		tags["service"] = service
	}
	return &dataKitMeter{
		endpoint: endpoint, resource: tags, logger: logger, series: make(map[seriesKey]*metricSeries),
		client: &http.Client{
			Timeout:       2 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

type directCounter struct {
	noop.Int64Counter
	meter *dataKitMeter
	name  string
}

func (c directCounter) Add(_ context.Context, value int64, opts ...metric.AddOption) {
	config := metric.NewAddConfig(opts)
	c.meter.record(c.name, float64(value), config.Attributes(), false)
}

type directHistogram struct {
	noop.Float64Histogram
	meter *dataKitMeter
	name  string
}

func (h directHistogram) Record(_ context.Context, value float64, opts ...metric.RecordOption) {
	config := metric.NewRecordConfig(opts)
	h.meter.record(h.name, value, config.Attributes(), true)
}
func (m *dataKitMeter) Int64Counter(name string, _ ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return directCounter{meter: m, name: name}, nil
}
func (m *dataKitMeter) Float64Histogram(name string, _ ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return directHistogram{meter: m, name: name}, nil
}

func (m *dataKitMeter) record(name string, value float64, attrs attribute.Set, histogram bool) {
	key := seriesKey{name, attrs.Equivalent()}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.series[key]
	if s == nil {
		if len(m.series) >= 128 {
			return
		}
		tags := maps.Clone(m.resource)
		for iter := attrs.Iter(); iter.Next(); {
			attr := iter.Attribute()
			value := attr.Value.Emit()
			if len(value) > 512 {
				return
			}
			tags[strings.ReplaceAll(string(attr.Key), ".", "_")] = value
		}
		if histogram {
			tags["unit"] = "ms"
		}
		s = &metricSeries{name: name, tags: tags, histogram: histogram, min: value, max: value}
		m.series[key] = s
		if m.timer == nil {
			m.timer = time.AfterFunc(time.Second, m.flush)
		}
	}
	s.sum += value
	if histogram {
		s.count++
		s.min = min(s.min, value)
		s.max = max(s.max, value)
		for i, b := range durationBounds {
			if value <= float64(b) {
				s.buckets[i]++
			}
		}
		s.buckets[len(durationBounds)]++
	}
}

func (m *dataKitMeter) flush() {
	m.sending.Lock()
	defer m.sending.Unlock()
	m.mu.Lock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	batch := m.series
	m.series = make(map[seriesKey]*metricSeries)
	m.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	stamp := time.Now().UnixNano()
	var points []metricPoint
	for _, s := range batch {
		fields := map[string]float64{s.name: s.sum}
		if s.histogram {
			fields = map[string]float64{s.name + "_sum": s.sum, s.name + "_count": float64(s.count), s.name + "_min": s.min, s.name + "_max": s.max}
			for i, count := range s.buckets {
				tags := maps.Clone(s.tags)
				tags["le"] = "+Inf"
				if i < len(durationBounds) {
					tags["le"] = strconv.Itoa(durationBounds[i])
				}
				points = append(points, metricPoint{"otel_service", tags, map[string]float64{s.name + "_bucket": float64(count)}, stamp})
			}
		}
		points = append(points, metricPoint{"otel_service", s.tags, fields, stamp})
	}
	body, err := json.Marshal(points)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, m.endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		m.logger.Warn("DataKit metric batch could not be delivered")
		return
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		m.logger.Warn("DataKit metric batch dropped", "status", resp.StatusCode)
	}
}
