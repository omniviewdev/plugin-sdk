# telemetrylint

`go/analysis` linters that stop telemetry, privacy and hot-path performance problems from entering
Omniview's Go code (host, plugin SDK, plugins). They enforce the registry and naming rules of the
telemetry architecture contract (`plans/00-architecture-contract.md`: declared-not-discovered keys,
data classes, the registry format and metric conventions).

| Path | What |
|---|---|
| `pkg/telemetry/lint` | `lint.Analyzers()`: every analyzer below |
| `pkg/telemetry/lint/<analyzer>` | the analyzers, each usable on its own (`<analyzer>.Analyzer`) |
| `pkg/telemetry/lint/baseline` | baseline format and runner behind `telemetrylint -baseline` |
| `pkg/telemetry/lint/deadinstruments` | whole-program dead-instrument finder behind `cmd/deadinstruments` |
| `pkg/telemetry/lint/internal` | registry loader and sensitivity heuristic, type-based matchers, test helpers |
| `cmd/telemetrylint` | multichecker over every analyzer, plus baseline mode for CI |
| `cmd/deadinstruments` | exported instruments never recorded anywhere in the loaded packages |

## Rules

Every message starts with a **category** (`sensitive-key: ...`), which is also set as
`analysis.Diagnostic.Category`, so output can be counted, baselined and suppressed per category.
`_test.go` and generated files are skipped.

| Analyzer | Category | What it flags | Why |
|---|---|---|---|
| `telemetryattrs` | `variable-key` | `attribute.String(key, …)`, `attribute.Key(x)`, `attribute.KeyValue{Key: x}` with a non-constant key | A runtime key cannot be declared, allow-listed at export or linted. |
| | `undeclared-key` | constant key not in `telemetry/registry.yaml` (only when a registry is found) | Keys are declared, not discovered. |
| | `sensitive-key` | key whose name says it carries a raw identifier (`connection_id`, `namespace`, `resource.id`, `resource_key`, `pod.name`, `node`, `url.path`, `host`, `user`, `email`, `cluster`, `selector`, `repo`, ...) unless the registry declares it `class: local`, `pseudonymous` or a closed `enum` | Kube context, namespace and object names identify the user's infrastructure. |
| `spanctx` | `orphan-span` | span started from `context.Background()`/`TODO()` while a `context.Context` parameter is in scope (also through closures; any function returning `(context.Context, trace.Span)` is a span starter, so wrappers are covered) | A lost parent is a new root trace and breaks frontend → host → plugin traces. Pass `ctx`, or `context.WithoutCancel(ctx)` to outlive cancellation. |
| | `lost-correlation` | metric `Record`/`Add` or a context-aware log call given `context.Background()` while a ctx is in scope | No exemplar on the measurement, no `trace_id` on the log record. |
| | `unended-span` | span discarded (`ctx, _ := tracer.Start`), never ended nor handed off, or (no `defer End`) a `return` after the start not preceded by `End` in its block chain | Unended spans never export and hold memory. |
| | `root-span` (opt-in `-spanctx.roots`) | span from `context.Background()` in a function with no ctx | Informational: each call starts a new trace. |
| `logerr` | `raw-error` | at Warn/Error/Fatal: a raw `error`, `err.Error()`, `zap.Error(err)`, `log.Error(err)`, `slog.Any(k, err)`, `fmt.Sprintf("%v", err)` (not `%T`) in zap, hclog, slog, plugin-sdk `log`, or any `*Logger` facade | Warn+ logs are shipped upstream; error text embeds namespaces, names, URLs and paths. Log `error.type` and keep the raw error at Debug. Values wrapped in `Scrub/Classify/Sanitize/Redact*(...)` and keys declared `class: local` are allowed. |
| | `sensitive-log-key` | at Warn/Error: a key/value pair whose key looks sensitive (`connectionID`, `resource_id`, ...; camelCase is split) with a non-constant value | Same exposure through structured fields. |
| `metricunits` | `seconds-default-buckets` | histogram with `WithUnit("s"/"min"/"h")` and no `WithExplicitBucketBoundaries` | The SDK default buckets are sized for ms: every sample lands in the first bucket. |
| | `bucket-unit-mismatch` | unit `s` with a largest bucket ≥ 100, or `ms` with a largest bucket ≤ 10 | Buckets written for the other unit. |
| | `name-unit` | name ends in a unit (`_ms`, `_seconds`, `_bytes`, ...) that contradicts `WithUnit`, has no `WithUnit`, or repeats it | The unit belongs in `WithUnit`; Prometheus translation adds the suffix. |
| | `missing-unit` | histogram without `WithUnit`, or a `*duration/latency/rtt` histogram with a non-time unit | Buckets cannot be interpreted. |
| | `unit-conversion` | `h.Record(ctx, d.Seconds())` into an `ms` instrument, `float64(d)` (ns), ...; across packages through `InstrumentFact` | Unit drift at the recording site. |
| | `registry-mismatch`, `undeclared-metric`, `variable-name` | unit, instrument or buckets differ from the registry; name not declared; name not constant | Registry `metrics:` section. |
| | `dead-instrument` | unexported or local instrument never recorded in its package (observable: never referenced); exported ones: `cmd/deadinstruments` | Dead instruments cost series and mislead dashboards. |
| `hotpathalloc` | `logger-per-call` | `x.Named(..)`/`.With(..)` chained into the log call (`zap.S().Named("x").Debugw(...)`) | Named/With allocate (zap clones the core) before the level check, so disabled Debug still pays. |
| | `dynamic-span-name` | span name built at the call site by concatenation or `fmt.Sprintf`/`Sprintln`; names from variables, parameters or helper calls are not reported | Allocation per call and unbounded span names (span-metrics series per name; cannot be declared). Use a constant name plus an enum attribute such as `omniview.op.name`. |
| | `span-per-event` | span started inside an event loop (`range` over a channel, `for { select { case <-ch: } }`) | Span volume scales with watch traffic. |
| (all) | `directive` | `//telemetrylint:ignore` without a category and a reason | Suppressions must be explained. |

## Registry

The `-registry` flag is shared by `telemetryattrs`, `logerr` and `metricunits`: set it once on any of
them (for example `-telemetryattrs.registry=...`). It defaults to `telemetry/registry.yaml`. A
relative path is searched in the working directory and then in every parent of the package
directory, so the default finds the repository root's registry. If no registry exists, registry
checks are skipped and only `variable-key`, `sensitive-key` and the registry-independent rules run,
so the linter can be adopted before the registry is written. The format is the contract's
(`version: 1`, `attributes`, `spans`, `metrics`, `events`); unknown `class` values are rejected.

`testdata/real-registry.yaml` is a starter registry generated from the attribute keys and metrics in
use across the host, the SDK and the Kubernetes plugin: raw identifiers are `class: local` with an
`expires` date and a migration note, per-install ids are `pseudonymous`, legacy dialect keys carry a
`note`.

## Running

```bash
go install ./cmd/telemetrylint ./cmd/deadinstruments

# all analyzers over a module (GOWORK=off checks the module as CI builds it)
GOWORK=off telemetrylint ./...
GOWORK=off telemetrylint -telemetryattrs.registry=telemetry/registry.yaml ./...

# as a vet tool
GOWORK=off go vet -vettool=$(which telemetrylint) ./...

# informational root-span report, JSON output
telemetrylint -spanctx.roots -json ./...

# exported instruments never recorded anywhere in the loaded packages (exit 3 if any)
deadinstruments ./...
```

Analyzer flags: `-telemetryattrs.registry` (shared registry path), `-logerr.skip-warn` (only
Error/Fatal), `-metricunits.undeclared=false` (no `undeclared-metric`), `-spanctx.roots`
(report `root-span`), `-spanctx.correlation=false` (no `lost-correlation`). Without `-baseline` the
command is a standard `multichecker`, so `-json`, `-c`, `-fix`, `-test` and `help` work as usual.

**Wails and cgo:** on Linux, packages that import Wails need gtk/webkitgtk headers for cgo and fail
to load. Type-check the host with `GOOS=windows CGO_ENABLED=0` (Wails is pure Go there) plus a host
pass for Linux-only files; darwin-only files need a macOS runner.

## Baseline (CI)

`-write-baseline FILE` records every current finding; `-baseline FILE` prints only findings that are
not in the baseline and exits 1 if there are any (2 on load or usage errors). Both take package
patterns (default `./...`), the analyzer flags above, `-tags` and `-root` (the directory paths are
written relative to; default the working directory).

```bash
# regenerate (after fixing findings; review the diff, never use it to accept new findings blindly)
GOWORK=off go run ./cmd/telemetrylint -write-baseline pkg/telemetry/lint/baseline/plugin-sdk.baseline ./...

# CI step: fails only on new findings
GOWORK=off go run ./cmd/telemetrylint -baseline pkg/telemetry/lint/baseline/plugin-sdk.baseline ./...
```

The file is plain text, one finding per line: `category<TAB>file<TAB>message`, sorted, with `#`
comments. Line and column are not part of the key and `line N` references inside messages are
normalised, so edits elsewhere in a file do not resurface known findings. Keys are counted: a second
copy of a known finding in the same file is new. When findings are fixed the check reports how many
baseline entries no longer match; shrink the file with `-write-baseline`. The analysis of the whole
SDK takes about 2 s (plus compiling the tool on a cold cache).

Packages that fail to load or type-check fail the run, since a partial run would silently drop
findings. The baseline is tied to the registry in effect: adding `telemetry/registry.yaml` turns on
`undeclared-*` and `registry-mismatch`, so regenerate the baseline in the same change.

## Suppressing a finding

```go
//telemetrylint:ignore variable-key keys validated against the diagnostics closed key enum
kvs = append(kvs, attribute.String(diagAttrName(attr.GetKey()), attr.GetValue()))
```

The directive covers its own line and the next; it takes a comma-separated list of categories (or
an analyzer name, or `all`) and **requires a reason**: a directive without one is reported. Never
ignore `sensitive-key`/`raw-error` on code that runs at Warn+ in production without a scrubbing step
in the same change.

## Adopting incrementally

1. **Report.** Run `telemetrylint ./...` and publish per-category counts.
2. **Baseline.** Commit a baseline and run `-baseline` in CI so only new findings fail.
3. **Enforce category by category** as each reaches zero: its lines leave the baseline and never
   come back.
4. **Registry.** Commit `telemetry/registry.yaml` (start from `testdata/real-registry.yaml`), which
   turns on `undeclared-key`/`undeclared-metric`. Legacy `class: local` entries carry an `expires`
   date; when it passes, delete the entry so remaining uses fail.

## Future work: golangci-lint module plugin

The analyzers can also run inside golangci-lint v2 as a module plugin (one linter named
`telemetrylint`, the category as the message prefix, so `exclusions.rules[].text: "^root-span:"`
disables one category). That needs a small separate module registering `lint.Analyzers()` with
`github.com/golangci/plugin-module-register`, a `.custom-gcl.yml` and `golangci-lint custom`; it is
not part of this package yet. Until then, use the CLI and its baseline.

## Tests

`go test ./pkg/telemetry/lint/...` runs `analysistest` over the GOPATH-style tree in `testdata/src`
(stubs of the otel attribute/trace/metric packages, zap, hclog and plugin-sdk `log`, plus one test
package per analyzer with `// want` expectations for every category, negative cases beside them, and
facts across packages), registry parsing and the sensitivity table, the baseline format, and a
baseline run over a temporary module.

## Known limits

- Heuristics are name- and shape-based: a sensitive value under an innocuous key (`"dir", id`) is
  not caught; the export-time allow-list in the telemetry pipeline remains the real control.
- `unended-span` does not model panics or `goto`, and only recognises `End` calls and hand-offs in
  the same function.
- `metricunits` sees options only when written inline (`opts...` slices are skipped);
  `dead-instrument` cannot tell that an instrument is recorded only on a path that never runs.
- `logerr` does not flag logging a recovered panic value (it is `any`, not `error`).
