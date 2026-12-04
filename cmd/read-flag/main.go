package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
	"github.com/open-feature/go-sdk/openfeature"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log/global"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	flagKey, targetingKey := os.Getenv("FLAG_KEY"), os.Getenv("TARGETING_KEY")
	if strings.TrimSpace(flagKey) == "" {
		return fmt.Errorf("set FLAG_KEY to your published Boolean flag key")
	}
	if strings.TrimSpace(targetingKey) == "" {
		return fmt.Errorf("set TARGETING_KEY to the subject's stable ID")
	}
	evaluationContext := openfeature.NewEvaluationContext(targetingKey, nil)
	config, err := gfeature.LoadConfigFromEnv()
	if err != nil {
		return err
	}
	ctx := context.Background()
	res := resource.Default()
	traces, err := otlptracehttp.New(ctx)
	if err != nil {
		return err
	}
	tracer := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(traces))
	otel.SetTracerProvider(tracer)
	defer shutdown(tracer.Shutdown)
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		return err
	}
	logger := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(logs)))
	global.SetLoggerProvider(logger)
	defer shutdown(logger.Shutdown)
	if os.Getenv("GFEATURE_METRICS_EXPORTER") != "datakit" {
		exporter, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return err
		}
		meters := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(
			sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithInterval(time.Second))))
		otel.SetMeterProvider(meters)
		defer shutdown(meters.Shutdown)
	}
	provider, err := gfeature.NewProvider(config)
	if err != nil {
		return err
	}
	defer openfeature.Shutdown()
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		return err
	}

	windows := os.Args[1:]
	if len(windows) == 0 {
		windows = []string{"1"}
	}
	for i, window := range windows {
		count, err := strconv.Atoi(window)
		if err != nil || count < 1 {
			return fmt.Errorf("expected a positive evaluation count, got %q", window)
		}
		for range count {
			details, err := openfeature.NewDefaultClient().BooleanValueDetails(
				ctx, flagKey, false, evaluationContext,
			)
			if err != nil {
				return err
			}
			fmt.Printf("%t / %s / %s\n", details.Value, details.Variant, details.Reason)
		}
		if i+1 < len(windows) {
			time.Sleep(1100 * time.Millisecond)
		}
	}
	return nil
}

func shutdown(stop func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := stop(ctx); err != nil {
		log.Printf("telemetry shutdown: %v", err)
	}
}
