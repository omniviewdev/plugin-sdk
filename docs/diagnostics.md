# Plugin diagnostics

`pkg/diagnostics` publishes a small, bounded set of in-plugin measurements to
the host. The host pulls them over the `PluginLifecycle.GetDiagnostics` RPC
about every two seconds and merges them into its own diagnostics collector
(Performance views, captures, comparison, `/metrics` and configured OTLP).
Plugins never push, never hold an endpoint or credential, and never choose their
own identity: the host labels every point with the plugin ID from its own record.

```go
calls, _ := diagnostics.Default().Counter("omniview.plugin.self.api.calls", "1")
calls.Add(1,
    diagnostics.Attr{Key: diagnostics.KeyOperation, Value: "list"},
    diagnostics.Attr{Key: diagnostics.KeyOutcome, Value: "ok"})
```

Register instruments once at start-up. Instruments are nil-safe, so a failed
registration (`ErrInvalidMetric`, `ErrTooManyMetrics`) never needs a guard.

## Local server writer evidence

Rebuilt plugins need [omniviewdev/grpc-go#3](https://github.com/omniviewdev/grpc-go/pull/3) with the
`HandleServerWriteFailure` stats hook in their own module. The SDK alone
cannot activate it. Older transports ignore the hook.

With local or higher telemetry consent and `OMNIVIEW_CRASH_DIR` set, the first
server writer I/O failure per process can save a private `writer-*.evidence`
JSON file there. Set `OMNIVIEW_FLIGHT_RECORDER=off` before launch to disable
it. The record includes a process-local connection ordinal, failure class,
time and function-only stacks. The callback runs on the reader after the
writer exits, not on the failed writer itself. The snapshot samples up to
32 goroutines and 16 frames each. Above 1,024 goroutines it keeps only
the callback stack. It contains no RPC data, addresses,
error strings, arguments or source paths. These files are not crash reports
and are not uploaded. Ten shared slots limit retention; new captures prune
files older than seven days. Abrupt exit can interrupt capture. A telemetry
generation change discards a pending capture.

## SDK measurements

The SDK uses four instruments in the same process registry:

| Metric | Kind | Attributes |
|---|---|---|
| `omniview.plugin.self.sdk.rejections` | counter | `operation`, `reason` |
| `omniview.plugin.self.sdk.streams` | gauge | `operation` |
| `omniview.plugin.self.sdk.connection.transitions` | counter | `phase`, `outcome` |
| `omniview.plugin.self.sdk.panics` | counter | `operation` |

These instruments share the metric budget with plugin instruments. A plugin
must use an SDK release that includes them and must be rebuilt to report them.

## Rules

| Rule | Limit |
|---|---|
| Metric names | `^omniview\.plugin\.self\.[a-z0-9_.]{1,72}$` |
| Metrics per plugin | 24 for a schema 1 host; 32 for a schema 2 host, up to 48 if the host grants more (`diag_metric_budget`) |
| Points (series) per metric | 16 |
| Attributes per point | 4 |
| Attribute keys | closed enum: operation, outcome, phase, state, reason, cache, queue, direction, event; schema 2 adds kind_class, verb_class, reason_class |
| Attribute values | `^[a-z][a-z0-9_]{0,31}$` |
| Histogram bounds | 1–16, finite, increasing (none for an exponential histogram) |
| Exponential histogram | at most 64 buckets per series; a wider range lowers the scale |
| Units | case-sensitive UCUM, up to 24 characters, for example `ms`, `By`, `{call}` |
| Reply size accepted by host | 64 KiB |

Violations are dropped, never clamped, and mark the reply `truncated`
(sticky until the process restarts). Use fixed vocabularies for values. Never
record resource names, namespaces, queries, error text or credentials.

An instrument with no observations is absent from the snapshot, not zero. A
plugin built with an SDK older than this one answers `Unimplemented`; hosts
show it as unavailable.

A series exists only after its first observation. Captures compare each series
between their first and last collection, so a counter series that first appears
mid-capture makes the capture incomplete (`counter reset or endpoint
unavailable`). First enumerate the fixed attribute combinations and ensure
their total fits the 16-series limit per instrument. Reduce label cardinality
before declaring a larger set; startup declarations consume the same budget as
later observations and excess declarations truncate the registry. Then declare
each permitted counter series with `Add(0, attrs...)` at start-up. Zero means
the event has not happened since the process started. Leave gauges alone: an
unobserved gauge has no value, and declaring one would invent a measurement.

## Schema 2

The host sends `max_schema_version: 2` to opt in. A host that sends nothing or
`1` gets the schema 1 payload, which it can parse as before.

| Feature | Schema 2 | Schema 1 host gets |
|---|---|---|
| Exemplar | `Histogram.RecordContext(ctx, v)` keeps the slowest observation made in a sampled span since the last pull (`DiagPoint.exemplar`: trace ID, span ID, value, time). The pull takes it. | none |
| Exponential histogram | `Registry.ExpHistogram(name, unit)`; the point carries `exp` (scale, zero count, offset, counts) | explicit bounds derived from the buckets (at most 16) |
| Build info | `build_info`: plugin, SDK and Go versions | none |
| Runtime slots | `omniview.plugin.self.runtime.goroutines`, `.heap` (`By`) and `.gc_pause` (`ms`) gauges, outside the budget; the prefix is reserved | none |
| Budget | metrics past the granted budget are left out, latest registered first, and mark the reply `truncated` | 24 |
| Class keys | `kind_class`, `verb_class`, `reason_class` | points that carry one are left out and mark the reply `truncated` |

The plugin lists `telemetry.exemplars` and `telemetry.exp_histogram` in its
`SetTelemetryConfig` acknowledgement.
