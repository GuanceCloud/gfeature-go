# GFeature Go Provider

Go 1.26+ OpenFeature Provider for GFeature. Stable releases start at `v0.3.0`. Once its GitHub tag is available,
fetch that version from your application's Go module. Go records the resolved version in `go.mod`.

```sh
go get github.com/GuanceCloud/gfeature-go/pkg/gfeature@v0.3.0
```

Use Git credentials with read access to the repository. For private access,
include `github.com/GuanceCloud/gfeature-go` in your existing `GOPRIVATE` setting.
To read a flag against the mock, follow the [local and remote examples](#local-and-remote-evaluation).
For Guance Metrics use the DataKit writer below. For traces or application-managed metrics use OpenTelemetry.

## Send metrics to the gfeature measurement

For both local snapshot and remote OFREP evaluation, set these variables before
starting the application. Use your DataKit HTTP writer and your application service name.

```sh
export GFEATURE_METRICS_EXPORTER=datakit
export GFEATURE_DATAKIT_METRICS_ENDPOINT='<YOUR_DATAKIT_BASE_URL>/v1/write/metric'
export OTEL_SERVICE_NAME='<YOUR_SERVICE_NAME>'
```

Set the four [flag connection variables](#local-and-remote-evaluation) for your flag service or the local mock. The example reads the Boolean flag `demo.enabled` and flushes metrics on shutdown.

From the SDK checkout containing `go.mod`, run the [Go example](cmd/read-flag/main.go).

```sh
GFEATURE_MODE=local_snapshot go run ./cmd/read-flag
GFEATURE_MODE=remote_ofrep go run ./cmd/read-flag
```

Group the evaluation count by `gfeature_mode` to see `local_snapshot` and `remote_ofrep` separately.

In Guance Metrics, select **gfeature** and sum **gfeature.evaluations** over the
time window. Filter on `service` and `gfeature_outcome=success`, then group by
`feature_flag_result_variant`. Each point contains the increment for that
interval. Duration fields use milliseconds and include cumulative buckets.

The SDK flushes about ten seconds after the first sample in a window and at
provider shutdown. Close the provider before exiting a short-lived process.

The default `otel` mode delegates metrics to your application's OpenTelemetry
provider. With DataKit's default OTLP mapping, select `otel_service` for that
mode and for data collected before switching. Traces use your application's
OpenTelemetry tracer in both modes. To roll back, set `GFEATURE_METRICS_EXPORTER=otel`
and switch the dashboard back at the same time.

## OpenTelemetry

**For the default OTel metrics path and for tracing, configure OpenTelemetry.** Install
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
and flushes telemetry on exit. It uses the SDK from this checkout. The
`go mod tidy` step below resolves the exporters imported by the example.

From the repository root, create a temporary module for the example:

```bash
gfeature_repo="$(pwd)"
gfeature_example="$(mktemp -d)"
cd "$gfeature_example"
go mod init example.com/gfeature-telemetry
go mod edit -replace="github.com/GuanceCloud/gfeature-go=$gfeature_repo"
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
| `GFEATURE_ENDPOINT` | Your local mock origin | Read flag configuration from the mock. Use your configuration service or DataWay URL in production. |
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

### OpenTelemetry fields

The instrumentation scope is `github.com/GuanceCloud/gfeature-go/pkg/gfeature`. GFeature attaches
`gfeature.project`, `gfeature.environment`, `gfeature.mode`, and
`feature_flag.provider.name` to its metrics and spans. Your application
sets the resource attribute `service.name`, for example via `OTEL_SERVICE_NAME`.

| Signal | OTLP metrics and type | OTLP span or span event | Additional metric attributes |
| --- | --- | --- | --- |
| Flag evaluation | `gfeature.evaluations` counter, `gfeature.evaluation.duration` histogram (ms) | `gfeature.evaluate` span | All flag evaluation attributes listed below |
| Snapshot refresh | `gfeature.snapshot.refreshes` counter, `gfeature.snapshot.refresh.duration` histogram (ms) | `gfeature.snapshot.refresh` span | `gfeature.outcome` |
| Center health check | `gfeature.center.health_checks` counter, `gfeature.center.health_check.duration` histogram (ms) | `gfeature.center.health_check` span | `gfeature.outcome` |
| SSE connection | `gfeature.sse.connections` counter | `gfeature.sse.connect` span | `gfeature.outcome` |
| SSE event | `gfeature.sse.events` counter | `gfeature.sse.event` event | `gfeature.sse.event_type` |
| OpenFeature hook | `gfeature.hook.invocations` counter | `gfeature.hook.<stage>` event | `gfeature.hook.stage`, `gfeature.flag_key` |
| `track()` | `gfeature.tracking.events` counter | `gfeature.track` event | `gfeature.tracking.name`, `gfeature.outcome` |

For A/B reporting, repeated evaluations by the same user each increment
`gfeature.evaluations`. Each `track` call that reaches the provider increments
`gfeature.tracking.events` by one with its tracking name and outcome. To count
payments by group or sum revenue, pass the evaluated variant and payment
value to your business analytics through the tracking handler.

**Flag evaluation attributes** are present on both evaluation metrics and
the `gfeature.evaluate` span when a resolution is recorded.

| OTLP attributes | Example value |
| --- | --- |
| `feature_flag.key`, `gfeature.flag_key` | `demo.enabled` |
| `feature_flag.result.variant` | `on`, or an empty string if no variant was returned |
| `feature_flag.result.reason`, `gfeature.reason` | `TARGETING_MATCH` |
| `gfeature.outcome` | `success` or `error` |
| `gfeature.error_code`, `error.type` | `FLAG_NOT_FOUND` on an applicable error, or an empty string on success |

The snapshot refresh, health check, and SSE connection spans include
`gfeature.outcome`. Failed operations also set the span error status and record
an exception.
The three span events attach to the active span when available and carry the
same attributes as their corresponding counters.

In Guance Metrics with the default OTel exporter, select `otel_service` and the `gfeature.evaluations` field.
For evaluation counts per flag and variant, group by the extracted tags
`feature_flag_key` and `feature_flag_result_variant` when they are available.
DataKit replaces dots with underscores in extracted attribute names. Histogram fields carry suffixes such as
`gfeature.evaluation.duration_count` and `gfeature.evaluation.duration_sum`.
See [DataKit tag and metric conversion](https://docs.guance.com/integrations/opentelemetry/).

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

<a id="local-flag-evaluation-check"></a>

## Local and remote evaluation

[Start the local mock](docs/sdk-setup.md#start-the-local-mock) and export its four
`GFEATURE_*` connection settings. For a published flag, set the following in your application
shell and substitute its Boolean flag key in the example.

```sh
export GFEATURE_ENDPOINT='<YOUR_DATAWAY_BASE_URL>'
export GFEATURE_CLIENT_TOKEN='<YOUR_WORKSPACE_CLIENT_TOKEN>'
export GFEATURE_PROJECT='<YOUR_WORKSPACE_UUID>'
export GFEATURE_ENVIRONMENT='<YOUR_ENVIRONMENT_KEY>'
```

Save this as `/tmp/gfeature-quickstart.go` and run it from your application's Go module.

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

**Local snapshot.** The provider downloads the snapshot and evaluates the rule in your process.

```sh
GFEATURE_MODE=local_snapshot go run /tmp/gfeature-quickstart.go
```

**Remote OFREP.** The provider sends the flag key and evaluation context to the endpoint for each read.

```sh
GFEATURE_MODE=remote_ofrep go run /tmp/gfeature-quickstart.go
```

With the bundled mock, both runs print `true / on / TARGETING_MATCH`.
