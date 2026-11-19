# GFeature Go Provider

Go 1.25+ OpenFeature Provider for GFeature. Follow the integration below to
send flag evaluation metrics and traces to your Guance workspace.

## OpenTelemetry

**Guance integration requires OpenTelemetry export through DataKit.** Install
the OpenTelemetry Go SDK with the OTLP/HTTP Trace and Metric exporters.
Initialize both providers before registering GFeature, then verify both
signals in Guance. In this Go setup the application initializes OpenTelemetry.

**Enable Metrics export to see evaluation counts in Guance.** The
`gfeature.evaluations` counter and the `gfeature.evaluation.duration` histogram
require a meter provider, an exporting metric reader, and an OTLP metric
exporter. The Trace exporter sends the separate `gfeature.evaluate` span.
If your app calls `track()`, it records `gfeature.tracking.events` through the
same metric exporter.

### 1. Install the OpenTelemetry SDK and exporters

Keep the [flag mock](docs/sdk-setup.md#start-the-local-mock) running and the four
`GFEATURE_*` variables exported. This example adds the Trace and Metric
exporters at startup, registers the providers globally, evaluates one flag,
and flushes telemetry on exit. It uses the SDK from this checkout and
OpenTelemetry Go 1.44.0.

From the repository root, create a temporary module for the example:

```bash
gfeature_repo="$(pwd)"
gfeature_example="$(mktemp -d)"
cd "$gfeature_example"
go mod init example.com/gfeature-telemetry
go mod edit -replace="github.com/GuanceCloud/gfeature-go=$gfeature_repo" \
  -require=github.com/GuanceCloud/gfeature-go@v0.0.0 \
  -require=go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp@v1.44.0 \
  -require=go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp@v1.44.0
```

### 2. Enable OpenTelemetry on your workspace DataKit

These steps use the default installation path on Linux and OTLP over HTTP
with Protobuf. If you need to install DataKit, open **Integrations → DataKit**
in the target Guance workspace, select your platform, and run the generated
installation command on the DataKit host. The command includes the settings
for that workspace. See [DataKit installation](https://docs.guance.com/datakit/datakit-install/).
For Kubernetes, use the collector configuration in the
[DataKit OpenTelemetry input guide](https://docs.guance.com/integrations/opentelemetry/).

1. On the DataKit host, enable the OpenTelemetry input. If an
   `opentelemetry.conf` already exists anywhere under `conf.d`, edit that file.
   Otherwise copy the sample:

   ```bash
   sudo cp /usr/local/datakit/conf.d/samples/opentelemetry.conf.sample \
     /usr/local/datakit/conf.d/opentelemetry.conf
   ```

2. Check that the existing input has these HTTP routes. Update the existing
   HTTP block in place.

   ```toml
   [[inputs.opentelemetry]]
     [inputs.opentelemetry.http]
       http_status_ok = 200
       trace_api = "/otel/v1/traces"
       metric_api = "/otel/v1/metrics"
   ```

3. Restart DataKit, then run the connectivity check **from the application
   host or container**:

   ```bash
   sudo datakit service restart   # on the DataKit host
   curl -fsS http://127.0.0.1:9529/v1/ping
   ```

   The loopback address assumes DataKit and the application share a network
   namespace. Otherwise use the private address reachable from the application
   for both this check and `OTEL_EXPORTER_OTLP_ENDPOINT`, and configure
   [DataKit's HTTP listener](https://docs.guance.com/datakit/datakit-conf/)
   accordingly. A successful ping confirms HTTP connectivity. The checks
   in [Verify in Guance](#verify-in-guance) confirm ingestion.

The local flag mock listens on port `8080`, and DataKit receives telemetry on
port `9529` by default. Keep the two settings separate:

| Setting | Local value | Purpose |
| --- | --- | --- |
| `GFEATURE_ENDPOINT` | `http://127.0.0.1:8080` | Read flag configuration from the mock. Use your configuration service or DataWay URL in production. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:9529/otel` | Send telemetry to DataKit. The HTTP exporters append `/v1/traces` and `/v1/metrics`. Per-signal endpoint overrides take the full path. |

DataKit uses its workspace configuration to forward the data. The
`GFEATURE_CLIENT_TOKEN` from the flag quickstart authenticates flag requests.

### 3. Initialize OpenTelemetry and register GFeature

Save this as `main.go` in the temporary module. The entry point creates the
OTLP Trace exporter and the Metric exporter with a periodic reader, then
registers both OpenTelemetry providers before creating GFeature.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
	"github.com/open-feature/go-sdk/openfeature"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func run(ctx context.Context) (err error) {
	traceExporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return fmt.Errorf("create OTLP trace exporter: %w", err)
	}
	res := resource.Default()
	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(traceExporter),
	)
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, tracerProvider.Shutdown(flushCtx))
	}()

	metricExporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return fmt.Errorf("create OTLP metric exporter: %w", err)
	}
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)),
	)
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, meterProvider.Shutdown(flushCtx))
	}()

	// Register both OpenTelemetry providers before constructing GFeature.
	otel.SetTracerProvider(tracerProvider)
	otel.SetMeterProvider(meterProvider)

	cfg, err := gfeature.LoadConfigFromEnv()
	if err != nil {
		return err
	}
	provider, err := gfeature.NewProvider(cfg)
	if err != nil {
		return err
	}
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		return err
	}
	defer openfeature.Shutdown()

	details, err := openfeature.NewDefaultClient().BooleanValueDetails(
		ctx, "demo.enabled", false,
		openfeature.NewEvaluationContext("user-42", map[string]any{"plan": "pro"}),
	)
	if err != nil {
		return err
	}
	fmt.Printf("%t / %s / %s\n", details.Value, details.Variant, details.Reason)
	return nil
}

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}
```

### 4. Run the program and send telemetry to DataKit

For the mock, export the `GFEATURE_*` variables from the
[repository quickstart](docs/sdk-setup.md#start-the-local-mock). For an existing
Guance flag environment use that environment's
[DataWay settings](docs/sdk-setup.md#connect-through-guance-dataway).
Run the program from the temporary module:

```bash
export OTEL_SERVICE_NAME=gfeature-go-demo
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:9529/otel
go mod tidy
go run .
```

The two Go exporter packages select OTLP/HTTP and read the endpoint from the
environment. The sample should print `true / on / TARGETING_MATCH`. Use the
service name `gfeature-go-demo` in the checks below. See the
[Guance OpenTelemetry Go SDK guide](https://docs.guance.com/opentelemetry/opentelemetry-sdk-go/)
for framework instrumentation and gRPC.

### Verify in Guance

1. Run the sample or send a request to the application that evaluates the flag.
   The sample prints `true / on / TARGETING_MATCH`.
2. In the workspace, open **APM → Traces**, select the last 15 minutes, and
   filter by the sample's service name `gfeature-go-demo`. Open the
   trace and find the `gfeature.evaluate` span. Inspect its attributes for
   `feature_flag.key=demo.enabled`, `feature_flag.result.variant=on`, and
   `feature_flag.result.reason=TARGETING_MATCH`.
3. In a **Metrics** chart, select measurement `otel_service` and field
   `gfeature.evaluations` with the default DataKit OTLP mapping. A running
   SDK exports metrics periodically. Wait a configured export interval, or
   use the flush behavior in the short-lived example. To compare variants,
   group the counter by the tags for `feature_flag.key` and
   `feature_flag.result.variant`. In the tag picker these can appear as
   `feature_flag_key` and `feature_flag_result_variant`.
   DataKit expands the [evaluation duration histogram](https://docs.guance.com/integrations/opentelemetry/)
   into fields such as `gfeature.evaluation.duration_bucket`,
   `gfeature.evaluation.duration_count`, and `gfeature.evaluation.duration_sum`.

#### Troubleshoot missing data

| What you see | What to check |
| --- | --- |
| The quickstart prints the fallback or cannot initialize | Check the flag mock, scope, token, and evaluation context first. A successful sample returns `true / on / TARGETING_MATCH`. |
| DataKit ping fails | From the application network, check the host, HTTP listener, and port. In a container, loopback refers to the container itself. |
| Ping works but the OTLP request gets HTTP 404 | Check the enabled DataKit input and `/otel/v1/traces` or `/otel/v1/metrics` path. A shared HTTP endpoint ends in `/otel`. |
| Export goes to an old address | Check `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` and `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`. Per-signal settings override the shared endpoint. |
| Trace arrives but metrics are missing | Check that your meter provider uses `sdkmetric.WithReader` with an OTLP metric exporter. Check the POST to `/otel/v1/metrics`. Let one export interval pass or flush before process exit. |
| Neither signal appears after successful evaluation | Check exporter logs for failures, ensure the OpenTelemetry SDK starts before GFeature, confirm GFeature telemetry is enabled, and verify the workspace, service name, and time range. For traces, also check the sampling settings. |

See the [DataKit OpenTelemetry guide](https://docs.guance.com/integrations/opentelemetry/)
for receiver diagnostics.

## Reuse existing OpenTelemetry

If your service already exports both signals, make sure its global
OpenTelemetry tracer and meter providers are initialized before you create
`GFeatureProvider`. Use the same GFeature registration and flag evaluation
code. The SDK records its signals through those globals and your existing
exporter sends them to Guance. For application-owned providers that are
not registered globally, pass those same instances through GFeature's
telemetry config:
`gfeature.TelemetryConfig{TracerProvider: tracerProvider, MeterProvider: meterProvider}`.
If your current configuration exports traces only, add a metric reader and
metric exporter before verifying counts.

To keep evaluation spans in the current request trace, evaluate the flag in
the active trace context. In Go, pass `r.Context()` from the instrumented HTTP
handler to the OpenFeature client.

## Local flag evaluation check

For a local flag-only smoke check, [start the local mock](docs/sdk-setup.md#start-the-local-mock) and export its four
`GFEATURE_*` variables in your application shell. Save the following as
`/tmp/gfeature-quickstart.go`. Run `go run /tmp/gfeature-quickstart.go` from the
repository root.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
	"github.com/open-feature/go-sdk/openfeature"
)

func main() {
	config, err := gfeature.LoadConfigFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	provider, err := gfeature.NewProvider(config)
	if err != nil {
		log.Fatal(err)
	}
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		log.Fatal(err)
	}
	defer openfeature.Shutdown()

	details, err := openfeature.NewDefaultClient().BooleanValueDetails(
		context.Background(), "demo.enabled", false,
		openfeature.NewEvaluationContext("user-42", map[string]any{"plan": "pro"}),
	)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%t / %s / %s\n", details.Value, details.Variant, details.Reason)
}
```

Expected output: `true / on / TARGETING_MATCH`.
