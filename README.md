# GFeature Go Provider

Go 1.26+ OpenFeature Provider for GFeature. To add the published provider, run this command from your application's Go module.

```sh
go get github.com/GuanceCloud/gfeature-go/pkg/gfeature@v0.7.0
```

To read your published flag, follow the [local and remote examples](#local-and-remote-evaluation).

## Connect to DataWay

Replace each placeholder, including the angle brackets, with your own value. In the application shell, set the DataWay base URL, the workspace Client Token and the key of the environment where the flag is published.

```sh
export GFEATURE_ENDPOINT='<DATAWAY_URL>'
export GFEATURE_CLIENT_TOKEN='<CLIENT_TOKEN>'
export GFEATURE_ENVIRONMENT='<ENVIRONMENT_KEY>'
```

For your first read, copy the key of a published **Boolean** flag from Feature Flags and use the stable identifier of the user or subject you want to evaluate.

```sh
export FLAG_KEY='<FLAG_KEY>'
export TARGETING_KEY='<YOUR_TARGETING_KEY>'
```

The read program uses these last two values for the call. In your application, pass the current subject's ID at evaluation time. If a targeting rule uses other attributes, add the corresponding values from your application to the evaluation context.

For rules targeting an application version, pass the version as a string under the attribute key configured in Studio. [Application version targeting](docs/sdk-setup.md#target-users-by-application-version)

Choose the setup that matches your service:

- **New OTel exporter or Beacon agent.** Copy the [DataWay exporter settings](docs/sdk-setup.md#send-telemetry-to-guance) before startup. The commands reuse the URL and token above.
- **Existing metrics pipeline.** Keep a working DataWay OTLP configuration. If your application configures its own exporter or uses a Collector, pass its configured meter provider via `gfeature.TelemetryConfig.MeterProvider`.
- **Local DataKit.** Follow the [direct metrics setup](docs/sdk-setup.md#datakit-direct-writes).

## OpenTelemetry

Download the example with `git clone --branch v0.7.0 --depth 1 https://github.com/GuanceCloud/gfeature-go.git` and run `cd gfeature-go`. Run it after completing the [DataWay setup](#connect-to-dataway). It starts the OTel exporters and evaluates the Boolean flag selected by `FLAG_KEY` for `TARGETING_KEY`.

```sh
go run ./cmd/read-flag
```

### Verify in Guance

1. Check that the read completed without an evaluation error. Compare the returned value, variant and reason with the published rules for your subject. A successful Boolean result can be `false`.
2. In Metrics, select `otel_service` and inspect `gfeature.evaluations` and `gfeature.evaluation.duration_count`. For delta data, sum points by outcome across the selected interval. Use per-series increases for cumulative data.
3. In Logs, find `gfeature.evaluate` for the same service and flag. Match its trace and span IDs to the evaluation span in APM. Select an always-on sampler for this verification.

### OpenTelemetry fields

The instrumentation scope is `github.com/GuanceCloud/gfeature-go/pkg/gfeature`. GFeature attaches
`gfeature.project`, `gfeature.environment`, `gfeature.mode`, and
`feature_flag.provider.name` to its metrics and spans. Your application
sets the resource attribute `service.name`, for example via `OTEL_SERVICE_NAME`.

| Signal | OTLP metrics and type | Span, span event or log | Additional metric attributes |
| --- | --- | --- | --- |
| Flag evaluation | `gfeature.evaluations` counter, `gfeature.evaluation.duration` histogram (ms) | `gfeature.evaluate` span and correlated log | All flag evaluation attributes listed below |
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

SDK 0.6.0 adds result metadata to evaluation logs and spans. Metrics can be grouped by flag version and snapshot revision. [Metadata fields and additional metric dimensions](docs/sdk-setup.md#evaluation-metadata)

**Flag evaluation attributes** are present on both evaluation metrics and
the `gfeature.evaluate` span when a resolution is recorded.

| OTLP attributes | Meaning |
| --- | --- |
| `feature_flag.key`, `gfeature.flag_key` | The requested `<FLAG_KEY>` |
| `feature_flag.result.variant` | The returned variant key, or an empty string when unavailable |
| `feature_flag.result.reason`, `gfeature.reason` | The reason reported for this evaluation |
| `gfeature.outcome` | `success` or `error` |
| `gfeature.error_code`, `error.type` | `FLAG_NOT_FOUND` on an applicable error, or an empty string on success |

The snapshot refresh, health check, and SSE connection spans include
`gfeature.outcome`. Failed operations also set the span error status and record
an exception.
The three span events attach to the active span when available and carry the
same attributes as their corresponding counters.

The OTLP receiver stores `gfeature.evaluations` with its metric temporality.
Group by `feature_flag_key` and `feature_flag_result_variant` for evaluation counts.
Dotted attribute names become underscore-separated tags. Instrument names retain
their dots, as in `gfeature.evaluation.duration_count`.

## Reuse existing OpenTelemetry

If the service configures its metric reader in code, pass that provider in `gfeature.TelemetryConfig{TracerProvider: tracerProvider, MeterProvider: meterProvider}` when constructing the flag provider. Your application owns the exporters and shuts them down. When an agent supplies the documented DataWay OTLP settings, GFeature can use the initialized global providers.

To keep evaluation spans in the current request trace, evaluate the flag in
the active trace context. In Go, pass `r.Context()` from the instrumented HTTP
handler to the OpenFeature client.

<a id="local-flag-evaluation-check"></a>

## Local and remote evaluation

Use the [connection settings](#connect-to-dataway) and the same Flag Key and targeting key for both modes.

Run the example from the SDK checkout after setting the flag and telemetry configuration.

```sh
GFEATURE_MODE=local_snapshot go run ./cmd/read-flag
GFEATURE_MODE=remote_ofrep go run ./cmd/read-flag
```

A successful read prints the value, variant and reason for this subject. Both `true` and `false` are valid Boolean results.
