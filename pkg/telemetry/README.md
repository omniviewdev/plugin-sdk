# Telemetry kit

These packages hold the shared building blocks of Omniview's telemetry: the parts that the host and
the plugin SDK both need. `telemetry.go` in this directory (the plugin-side OpenTelemetry setup) is
separate and unchanged.

They need Go 1.27 (`runtime/trace.FlightRecorder` and `debug.SetCrashOutput`). Dependencies are the
standard library, OpenTelemetry Go and `gopkg.in/yaml.v3`.

| Package | What it is for |
|---|---|
| `registry` | Loads and validates the telemetry registry (attributes, spans, metrics, events, resource and forbidden keys), lists expired entries, and answers export-time policy questions (`Declared`, `Allowed`, `Uploadable`). `registry.StarterYAML` embeds the starter registry, `starter.yaml`. |
| `codegen` | Generates the outputs of a registry: Go constants, TypeScript constants, an Alloy allow-list and redaction processor, a JSON Schema for frontend spans, and the user-facing `CATALOG.md`. Golden tests live in `testdata/golden`; `testdata/example` is the output for the starter registry, kept current by a test. |
| `privacy` | `Scrubber` (paths, tokens, e-mail and IP addresses, cluster names and more), `Pseudonymizer` (HMAC-based `.ref` values), count and duration buckets, consent `Level` with `ResolveLevel` and the machine policy, and `PolicyExporter`, a span exporter that applies the registry and the consent level at export time. |
| `machineclass` | Detects CPU count, memory, OS version and low-power state on Linux, macOS and Windows, and derives `cpu_class`, `mem_class`, `perf_tier` and related resource attributes. |
| `spool` | A durable, bounded upload queue on disk: atomic writes, leases, exponential backoff, poison segments, and caps on bytes, files and age. |
| `crash` | Crash capture with `debug.SetCrashOutput` (in-process or through a re-exec monitor), and next-start `Collect`, which turns leftover sessions into scrubbed, fingerprinted reports with a user-facing `Preview`. |
| `errclass` | `Classify(err)` returns the bounded `{Outcome, ErrorType}` of an error (context, registered domain mappers, SDK error codes, gRPC status), and `GoType(err)` the innermost error's Go type as a local-class attribute. `telemetry.StartOp`, `End` and `RecordError` in this directory put them on spans with no error text. |
| `flight` | A `runtime/trace` flight recorder with rate-limited, capped snapshots, and a stall detector driven by a heartbeat. |

## telemetry-codegen

`cmd/telemetry-codegen` is the command-line front end to `codegen`. From the repository root:

```sh
# Write every output for a registry.
go run ./cmd/telemetry-codegen -registry pkg/telemetry/registry/starter.yaml -out <dir>

# CI: fail (exit 1) when the files in -out differ from what the registry generates.
go run ./cmd/telemetry-codegen -registry <registry.yaml> -out <dir> -check -strict -fail-expired

# Print the catalogue, or the expired entries.
go run ./cmd/telemetry-codegen -registry <registry.yaml> -catalog
go run ./cmd/telemetry-codegen -registry <registry.yaml> -expired
```

Other flags: `-go-package` (package name of the Go output), `-alloy-next` (the next component of
the generated Alloy processor) and `-now` (the date used for expiry checks).

Generated identifiers come from the key (`omniview.op.domain` becomes `AttrOpDomain`). When two
keys map to the same identifier, as `error.class` and the legacy `error_class` do, give one of them
an `ident:` in the registry (for example `ident: ErrorClassLegacy`); generation fails on a collision
otherwise.

Histograms list `buckets:`, or declare `aggregation: exponential` (contract v2 latency
histograms) and list none; the Go output names those in `ExponentialMetrics` so a meter provider
can give them an exponential view, and the policy metric exporter keeps exponential points only for
them. A string attribute whose values are span names declares `values_from: spans`: it counts as
bounded on metrics, and exporters drop a value that is not a declared span.

Exit codes: 0 on success; 1 on a validation error, a warning under `-strict`, an expired entry under
`-fail-expired`, or drift under `-check`; 2 on a usage or I/O error.

After changing `starter.yaml` or the generators, refresh the generated files:

```sh
go test ./pkg/telemetry/codegen -update
go run ./cmd/telemetry-codegen -registry pkg/telemetry/registry/starter.yaml \
  -out pkg/telemetry/codegen/testdata/example
```

## Profile phases and windows

`telemetry.Phase(ctx, telemetry.PhaseList, fn)` labels the CPU and allocation samples taken
while `fn` runs with `omniview.profile.phase=<phase>` and, inside a local root span,
`span_name=<root span name>`. These are the only pprof labels the host keeps. The label sets are
built once, so `Phase` does not allocate (`BenchmarkPhase`). It sets labels only while the
profiler runs.

The profiler follows the host's grant (`SetTelemetryConfig`):

- `COHORT` keeps it on.
- `WINDOW` keeps it on until the grant's deadline, then stops it with no message from the host.
  With `mutex_block`, the SDK also samples mutex (fraction 10) and block (100 µs) events until the
  window ends. `span_id_labels` is ignored: span-ID labels are never set.
- `OFF` stops it. Before the first grant, `OMNIVIEW_TELEMETRY_PROFILING` decides.

Profile tags: `service_version` (`OMNIVIEW_PLUGIN_VERSION`), `omniview_host_version`
(`OMNIVIEW_HOST_VERSION`), `omniview_sdk_version` (from the build), `omniview_client_id`. A tag
with no value is left out. The host must set the two env variables to get those tags.

## Optional host telemetry

Declare the backend registry fragment under `telemetry.registry` in the plugin manifest.
A UI-only declaration does not opt a backend in. After `SetTelemetryConfig` the SDK advertises
`telemetry.ref.v1` and `telemetry.flight.v1` independently. The host must also link an SDK
with the matching lifecycle client methods. Older hosts and plugins keep the existing consent
and profiling behavior. No handshake version change is required.

| Host | Plugin | Behavior |
| --- | --- | --- |
| Legacy | Either | Existing settings and key-based refs only; no flight capture. |
| Updated | Legacy | Missing capability or `Unimplemented`: skip that extension. |
| Updated | Updated | Bind `ServeTelemetryRefs` only for `telemetry.ref.v1`. Use `GrantFlightV1` only for `telemetry.flight.v1`, with an absolute path and the window's exact deadline. |

Use `plugin.TelemetrySettings().Ref("connection", id)` outside hot loops. Without an in-memory
key, this uses a dedicated `BindHostServices` callback, independent of connection sharing.
Only the host holds the callback key. A ref is 16 lowercase hex characters, local only, and
stable across plugin reloads until host exit or consent turns off. The host accepts nonempty
IDs up to 1,024 bytes and 120 requests per plugin process per minute. Omit the attribute on
an empty result (unavailable, denied, invalid, over quota or timeout after 100 ms). Never
substitute the raw ID. The host stops the callback on unload and checks consent on each call.

Flight v1 is a separate grant on a profiling window, never implied by `WINDOW` alone. At
`local` or higher the SDK can record up to 30 seconds, using Go's 8 MiB flight buffer target.
On expiry it writes one local `plugin-window` trace in the host's flight directory (10 files,
100 MiB, seven days). The host's window scheduler limits trigger frequency. A newer config
without a matching grant, turning telemetry off or unloading discards the unfinished window.
A busy runtime recorder or an unwritable directory does not interrupt ordinary profiling.
Traces are not uploaded automatically.

## Health

`telemetry.Health()` tracks readiness (`STARTING`, `READY`, `DEGRADED`, `FAILING`) and a set of
reasons from a closed list (`auth_failed`, `endpoint_unreachable`, `sync_backlog`,
`queue_overflow`, `panic_recovered`, `quota_exceeded`, `dependency_missing`, `config_invalid`).
A reason has a scope, `plugin` or `connection`, and never an ID.

```go
telemetry.Health().Degrade(telemetry.HealthSyncBacklog, telemetry.HealthScopeConnection)
telemetry.Health().Recover(telemetry.HealthSyncBacklog, telemetry.HealthScopeConnection)
```

`Serve` marks the plugin ready after it registers the lifecycle service. `telemetry.Go` reports
`panic_recovered` when it recovers a panic. `Fail` makes readiness `FAILING`.

The `HealthCheck` RPC returns `status` (`SERVING` while the process answers, unchanged),
`readiness` and `reasons` (`code`, `scope`, `count`). The host must read `readiness` and set
`omniview.plugin.health{state}` from it. An old plugin sends `READINESS_UNSPECIFIED`: treat it as
`READY` while `status` is `SERVING`. An old host ignores the new fields.

## Tests

```sh
go test -race -count=1 ./pkg/telemetry/... ./cmd/telemetry-codegen/...
go test -run '^$' -fuzz FuzzScrubber -fuzztime 60s ./pkg/telemetry/privacy
go test -run '^$' -fuzz FuzzParse -fuzztime 60s ./pkg/telemetry/crash
```

The crash tests build `crash/internal/crashhelper` and crash it in several ways (a panic in a
goroutine, concurrent map writes, sync misuse, a nil dereference, an unclean exit, monitor mode).

## Known limitations

- For `fatal error:` crashes, Go prints the message to stderr before it switches to the crash
  output, so the crash file holds only the goroutine dump. `crash` infers the kind from the throw
  frame, and `Report.AttachStderrTail` can fill in the message from captured stderr.
- Crash liveness is checked by pid, so a reused pid delays a report until the next start.
- The spool takes no directory lock: one process per spool directory.
- macOS low-power state is not detected, and Windows 11 reports `os.version` 10.0.
