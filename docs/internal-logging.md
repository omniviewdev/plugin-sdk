# Internal Logging (`log`)

This SDK now has a dedicated internal plugin runtime logging API that is separate from `pkg/v1/logs` capability streaming.

## Why

- Context-required logging for automatic correlation across gRPC boundaries
- Structured logs for IDE filtering and operational diagnostics
- High-performance typed API with ergonomic sugar helpers
- Swappable backend model (default hclog-backed)
- Test-friendly sink pattern for asserting emitted logs

## Core API

```go
import logging "github.com/omniviewdev/plugin-sdk/log"

plugin := sdk.NewPlugin(sdk.PluginOpts{ID: "my-plugin"})

plugin.Log.Info(ctx, "connection started",
  logging.String("connection_id", connID),
)

plugin.Log.Infow(ctx, "resource synced",
  "resource_key", key,
  "count", count,
)
```

## Automatic Context Enrichment

When available in `context.Context`, the logger automatically adds:

- `request_id`
- `requester_id`
- `connection_id`
- `resource_key`
- `trace_id` / `span_id` (from gRPC metadata, including `traceparent`)

## Runtime Log Level

Use `plugin.SetLogLevel(...)` to update level dynamically:

```go
plugin.SetLogLevel(logging.LevelDebug)
```

### Initial level from the host (`OMNIVIEW_PLUGIN_LOG_LEVEL`)

`sdk.NewPlugin` reads `OMNIVIEW_PLUGIN_LOG_LEVEL` (`trace`, `debug`, `info`, `warn`, `error`, `fatal`; case-insensitive) and applies it before the runtime logging backend is built. The host sets it from its plugin log-ship level and only when log shipping is enabled, so a plugin restart is required to pick up a change.

- `PluginOpts.Debug = true` always wins and keeps Debug.
- An unset or empty variable keeps Info.
- An invalid value keeps Info and logs a Warn `invalid OMNIVIEW_PLUGIN_LOG_LEVEL` with the offending value (a level name, not a secret).

### Log line format (`OMNIVIEW_PLUGIN_LOG_FORMAT`)

The runtime backend writes hclog text lines by default. When the host sets `OMNIVIEW_PLUGIN_LOG_FORMAT=json` (case-insensitive), it writes one JSON object per line instead (`@level`, `@message`, `@module`, `@timestamp` plus the record fields), so go-plugin keeps the level of Warn and Error lines. A record logged with a context that holds a valid span carries `trace_id` and `span_id` hex fields, which the host can map to the OTel record trace and span ids. Any other value, or none, keeps the text format for hosts that parse text lines.

## Testing With Sink Assertions

Use the recording sink:

```go
sink := &logtest.RecordingSink{}
log := logging.New(logging.Config{
  Name:    "test",
  Level:   logging.NewLevelController(logging.LevelTrace),
  Backend: logging.NewSinkBackend(sink),
})

log.Info(ctx, "hello", logging.String("k", "v"))
records := sink.Records()
```

## Migration Notes

This is intentionally separate from plugin log-source capability (`pkg/v1/logs`):

- `log`: internal runtime logging by plugin/SDK code
- `pkg/v1/logs`: feature-capability for end-user log streaming from infrastructure resources

Recommended migration path:

- Replace `log.Printf(...)` with `plugin.Log.Debug/Info/Warn/Error(...)`
- Replace ad-hoc zap/hclog calls in plugin code with `plugin.Log`
- Always pass request context through to log calls
