# Plugin anatomy and capabilities

[Docs home](README.md) · [Quickstart](quickstart.md) · [Resource API](resource-v2-api.md)

A Go backend plugin is an executable with metadata and one or more registered capabilities. Register capabilities before calling `Serve`. This guide covers backend authoring; frontend bundles and UI-component loading belong to the host integration.

A [theme-only plugin](themes.md) is different: declare `themes` and list its JSON family files in `plugin.yaml`. It has no process, no `Serve` call, and no UI bundle. A host must support theme packs to install it.

## The three pieces

| Piece | What you write | SDK entrypoint |
| --- | --- | --- |
| Metadata | `plugin.yaml`: ID, version, name, and declared capabilities | `sdk.NewPlugin(sdk.PluginOpts{ID: "notes"})` reads the installed manifest. |
| Implementation | Resource provider or capability handlers | Register the implementations you actually support. |
| Process | A `main` function | `plugin.Serve()` starts the SDK's go-plugin/gRPC server. |

**Manifest ID and `PluginOpts.ID` must match.** The SDK reads the manifest from the selected state root's `plugins/<id>/plugin.yaml`, not an arbitrary working-directory file. The host owns installation and process launch; see [quickstart: installation and launch](quickstart.md#installation-and-launch-boundary).

## Choose capabilities

| Capability | Author entrypoint | What it adds |
| --- | --- | --- |
| Resources | [`sdk.RegisterResourcePlugin`](../pkg/sdk/plugin.go) | Catalog plus independently supported resource operations. |
| Exec | [`exec.RegisterPlugin`](../pkg/v1/exec/plugin.go) | Terminal/session handlers. |
| Logs | [`logs.RegisterPlugin`](../pkg/v1/logs/plugin.go) | Log handlers and source resolvers. Registered capability name is `log`. |
| Metrics | [`metric.RegisterPlugin`](../pkg/v1/metric/plugin.go) | Query, polling, and streaming handlers. |
| Signals | [`signalsplugin.RegisterPlugin`](../pkg/signals/plugin/plugin.go) | A [`signals.Provider`](../pkg/signals/provider.go): metrics, logs and events as frames. Registered capability name is `signals`. **Every host released before this SDK refuses a plugin that registers it:** a host on v0.58.0 or earlier refuses the manifest value (`unknown capability "signals"`), and a host refuses at start a plugin that reports a capability it does not know. Upgrade the host first; see [migrating plugin authoring](plugins/MIGRATING.md). |
| Forwarding | [`networker.RegisterPlugin`](../pkg/v1/networker/plugin.go) | Resource or static port-forward handlers. |
| Credentials | [`credential.RegisterPlugin`](../pkg/credential/plugin.go) | Credential types, issuers, discovery and generation-bound consumer slots; protected operations require an authenticated host callback. |
| Settings | `sdk.NewPlugin` and `PluginOpts.Settings` | Registered automatically; exposes settings and validation. |
| Lifecycle | `plugin.Serve()` | Registered automatically; exposes plugin identity, protocol, and capabilities. |

The utility `RegisterPlugin` helpers above return errors; check them. `RegisterResourcePlugin` does not return an error and rejects nil arguments by panicking. Host support and UI integration are separate from registering a Go implementation.

The Go package paths `pkg/v1/exec` and `pkg/v1/logs` are independent of resource RPC wire `5`. Both utilities use `action.TargetBuilder`. For backend work without a resource type, use [connection- or plugin-scoped actions](resource-v2-api.md#action-scopes-lanes-events-and-cancellation). Use a connection or plugin action that opts in to agents for agent-only work that does not belong to the resource action catalog: see [agent-only work](#agent-only-work).

For `credential`, add the manifest capability and register at least one type, issuer or slot. The lifecycle service advertises only registered capabilities. The host installs the per-process `(*credential.Plugin).GRPCDialOption()` before dialing, negotiates version 1, pins declarations to the installed plugin ID, and binds its callback service over mutually verified TLS before protected calls. Consume an attached slot with `credential.SourceFor` inside `CreateClient` or `OnStart`; never put material in connection data as a fallback. See the [author API](credentials-proposal.md#author-experience) and [host requirements](credentials-proposal.md#host-integration).

A forwarder states where it listens. `ForwarderResult.LocalHost` is the host its listener is bound to: an IP address (an IPv6 address may carry a zone of letters, digits, `.`, `_` and `-`) or `localhost` in any case. A forwarder that opens its own listeners reads it from their addresses with `networker.LocalHostOf`, and one that hands listening to a library states the address it asked the library to bind. The session carries it as `local_host` (`PortForwardSession.LocalHost`, protobuf field 10). Empty means the forwarder did not say: the SDK never fills it in (the local port it picked says nothing about where the forwarder listens). A value that cannot be stated (not UTF-8, longer than 255 bytes, a zone of other bytes, anything that is not an IP address or `localhost`) is dropped, so the session states none; the log records its length and which of these it was, never the value. A host that predates the field ignores it, and a plugin that predates it sends none.

**Reading `local_host`.** A consumer takes the forward as reachable only from this computer if and only if the host is not empty and is `localhost` (ASCII, any case) or an IP address that is loopback once an IPv4-mapped IPv6 address is unmapped: `127.0.0.0/8`, `::1` or `::ffff:127.x.y.z` (parse it with its zone, which does not change the answer). Every other host is reachable from other computers: `0.0.0.0` and `::` (every interface), a LAN address, a link-local address. Empty is unknown and is never loopback.

A forwarder says when it lost its tunnel. One that looks for a lost tunnel by itself sends a `ForwarderUpdate` on `ForwarderResult.Updates`: `Reconnecting` while nothing is forwarded, and an empty one when the tunnel is back. The session stays `ACTIVE` and carries `reconnecting`. One that ends sends a `*networker.EndError` on `ErrCh`, and the `FAILED` session carries its `reason`; before `Ready`, or as the error of the forwarder, it refuses the start. A `Reason` is a code from a closed set (`networker.ReasonTargetDeleted` and the others), and never words of the plugin: what a login or a tunnel says can hold a sign-in code, a credential or an address. The error belongs in `EndError.Err`, of which the log of the plugin says the type and class; write its text there yourself, with what is secret taken out. No other call hands on the text of an error either: the host gets the code of the status. Leave the reason out where it is not known. A cause that has no code is a request for one.

**Reading `reconnecting` and `reason`.** Both are empty when the plugin predates them, which says nothing. A host that predates them refuses a field that it does not know, so the SDK sends both only to a client that announces them, as `networker.PluginClient` does on every call. `reconnecting` is only ever with `ACTIVE`, and a `reason` only while a session reconnects or with `FAILED`; what is awaited (`LOGIN_PENDING`, `TARGET_STARTING`) is no reason of an end. Word each code yourself. A code that you do not know, or none, says only that it reconnects or ended. A refused start says why too: `networker.PluginClient` returns an `*networker.EndError` with the `Reason` (`errors.As`), around the error with the class that it always had. It comes from a plugin on v0.76.0 or later that states one, and only to a host that announces `startRefusal`, as the client does on every call. Here an awaited start or login is a reason: it can be tried again in a while. `reconnecting` stays as long as the forwarder says nothing else: one that hangs says nothing, so it is no sign that something is still being tried.

## Agent-only work

A plugin has no custom-tool capability. Work that only an agent should do is a connection or plugin action that opts in to agents:

- Declare it in `Config.ConnectionActions` or `Config.PluginActions` (see [connection- or plugin-scoped actions](resource-v2-api.md#action-scopes-lanes-events-and-cancellation)), with a `ParamsSchema` and an `action.EffectRead`, `EffectWrite` or `EffectDestructive` effect.
- Set `Presentation.Agent` to `true`, and give the action a description: an agent reads it as the description of the tool. A connection or plugin action reaches agents only with an explicit `true`.
- A connection action that works on another plugin's connection names its `ConnectionOwner` (see [connection actions on another plugin's connection](resource-v2-api.md#connection-actions-on-another-plugins-connection)).
- Keywords and the limits on a label and a description are in [search metadata](resource-v2-api.md#search-metadata).

The host decides what an agent may run, and consent and policy still apply. The declaration is not permission. A plugin that lists `tools` in `capabilities` is refused as an unknown capability.

## Manifest capability names

The `capabilities` list of `plugin.yaml` takes only the names of [`pkg/types/capability`](../pkg/types/capability/capability.go). A name that is not on the list, or one written twice, fails `PluginMeta.Load` and names the offender. A plugin whose names are all data names ships declarations and runs nothing: `PluginMeta.IsDataOnly()`.

`plugin.yaml` is strict: a key that `PluginMeta` does not have fails `PluginMeta.Load` with the key's path and line, as in `plugin.yaml: line 12: unknown key "gadget" (at requires.gadget)`. The error never holds a value. The JSON form of `PluginMeta` stays lenient. [`schema/plugin/v1.json`](../schema/plugin/v1.json) is generated from the same key table, so an editor with YAML schema support marks the same typos; see [its README](../schema/plugin/README.md). The schema never refuses a manifest the loader accepts. The loader also checks values, paths and cross-field rules that the schema does not.

<!-- capability-names:start (checked against capability.Names() by internal/docsgen) -->
| Name | Kind |
| --- | --- |
| `resource` | backend |
| `exec` | backend |
| `networker` | backend |
| `log` | backend |
| `log.v2` | backend |
| `metric` | backend |
| `settings` | backend |
| `credential` | backend |
| `ui` | UI |
| `visuals` | data |
| `themes` | data |
| `checks` | data |
| `agent` | data |
| `views` | data |
| `signals` | backend |
<!-- capability-names:end -->

### The `views` capability

A plugin may ship view files: the Overview of a type, written as data ([Check a view](ov.md#check-a-view)). It declares the `views` capability and a `views:` key that lists the files:

```yaml
capabilities: [views]
views:
  files: [views/nodepool.yaml]
```

The capability and the key go together. Each path is relative, canonical and slash-separated and ends in `.yaml` or `.yml`; there are at most 16, and no two are the same after case folding. `ov plugin pack`, `verify` and `check` hold the files to their format (rule `K010`). The capability is a data capability, and a data-only plugin that declares it cannot also declare `requires.connections`.

Omniview 0.36 installs a plugin that declares `views` and shows nothing of them. A later app that does not know the name refuses the plugin, as an incompatible manifest. Omniview 0.37 is the first that reads view files, so `min_ide_version` must be `0.37.0` or higher (keep a higher one that the plugin has already): a marketplace listing goes by it. `ov plugin check` warns where it is missing, and where a file under `views/` is not named.

In a view of a type of your own plugin, leave `provider` out: `ov plugin pack --id` does not rewrite it.

### The `agent` capability

A plugin may ship guidance for agents as files in its bundle: instructions, prompts and skills. It declares the `agent` capability and an `agent:` key that lists them by explicit path under `agent/`:

```yaml
capabilities: [agent]
agent:
  instructions: agent/instructions.md   # optional
  prompts: [agent/prompts/explain_resource.prompt.md]
  skills: [agent/skills/crashloop]
```

The capability and the key go together: `PluginMeta.Load` refuses one without the other, and refuses a key that names none of the three members. The `agent` capability is a data capability, so a plugin whose capabilities are all data capabilities, `agent` included, is data-only. The plugin id must pass `ident.CheckPluginID`, because agent content is named `<plugin id>_<local name>`.

`PluginMeta.Load` checks the paths and not the files. Each path is relative, canonical and slash-separated, is under `agent/`, is at most 256 bytes, and has no glob character (`*?[]{}`), no `\` or `:` and no control character, and uses ASCII characters only. Instructions are a file named `instructions.md`. A prompt is a file named `<name>.prompt.md` directly in `agent/prompts/`, at most 32 of them. A skill is a folder directly in `agent/skills/`, at most 64 of them. No two paths are the same after case folding. [Agent packs](agent-packs.md) describes the files, the rules that `ov agent lint` checks, and `ov agent new`.

A host built on SDK v0.56.0 or later but before this key refuses a manifest that lists `agent`; an older reader ignores the key: see [migrating plugin authoring](plugins/MIGRATING.md). A data-only plugin that declares `agent` cannot also declare `requires.connections`, as with `themes` and `checks`.

## Wire and contract versions

A host and a plugin each state these versions, and they change independently: a new resource wire does not change the process protocol, and the reverse. The table is generated from [`pkg/contract`](../pkg/contract), the one table of the SDK's wire versions: one row for each surface, in its order, and a test in [`internal/docsgen`](../internal/docsgen) fails when a constant changes, or a surface is added or removed, and this table does not. A package that puts a version on a wire reads the constant from `pkg/contract`; where the file that declares an older constant is not edited with the table, the row says it is mirrored and a test in `pkg/contract` holds the two equal. After changing a constant, run `DOCSGEN_UPDATE=1 GOWORK=off go test ./internal/docsgen` and commit this file with the change.

<!-- wire-table:start (generated by internal/docsgen from the Go constants; do not edit) -->
| Surface | Contract | Version | Go constant |
| --- | --- | --- | --- |
| `sdk/handshake@1` | go-plugin process protocol | `1` | `contract.HandshakeProtocol` (`pkg/contract`), mirrored by `sdk.CurrentProtocolVersion` (`pkg/sdk`) |
| `sdk/rpcmeta@2` | gRPC metadata header `omniview-protocol-version` | `2` | `contract.RPCMetaProtocol` (`pkg/contract`) |
| `sdk/plugin-info@1` | Plugin identification (`GetInfo`) | `1` | `contract.PluginInfoMajor` (`pkg/contract`) |
| `sdk/resource@5` | Resource RPC | `5` | `contract.ResourceWire` (`pkg/contract`) |
| `sdk/hostconnections@2` | Host callback broker | `2` | `contract.HostConnectionsWire` (`pkg/contract`) |
| `sdk/exec-session@2` | Resource-aware exec sessions | `2` | `contract.ExecSessionWire` (`pkg/contract`) |
| `sdk/logs-session@2` | Resource-aware log sessions | `2` | `contract.LogsSessionWire` (`pkg/contract`) |
| `sdk/metric-session@2` | Resource-aware metrics | `2` | `contract.MetricSessionWire` (`pkg/contract`) |
| `sdk/networker-session@2` | Resource-aware port forwards | `2` | `contract.NetworkerSessionWire` (`pkg/contract`) |
| `sdk/metric-finite@2` | Finite-resource metrics | `2` | `contract.MetricFiniteWire` (`pkg/contract`) |
| `sdk/credential@1` | Credential transport | `1` | `contract.CredentialWire` (`pkg/contract`) |
| `sdk/activity@1` | Activity reporting | `1` | `contract.ActivityWire` (`pkg/contract`) |
| `sdk/diagnostics@2` | Plugin diagnostics payload schema | `2` | `contract.DiagnosticsSchema` (`pkg/contract`), mirrored by `diagnostics.SchemaVersion` (`pkg/diagnostics`) |
| `sdk/catalog-admission@1` | Catalog admission frame | `1` | `contract.CatalogAdmissionFrame` (`pkg/contract`) |
| `sdk/graph-queries@1` | Host graph reads | `1` | `contract.HostGraphWire` (`pkg/contract`) |
| `sdk/signals@1` | Signal frame (`omniview.signals.frame`, type version major.minor) | `1.0` | `contract.SignalsFrameMajor` (`pkg/contract`) |
| `sdk/link@2` | Link kinds and declarations | `2` | `contract.LinkMajor` (`pkg/contract`) |
| `sdk/theme@3` | Theme family contract | `3` | `contract.ThemeMajor` (`pkg/contract`) |
| `sdk/capabilities@1` | Manifest capability names | `1` | `contract.CapabilitiesMajor` (`pkg/contract`) |
| `sdk/manifest@1` | `plugin.yaml` | `1` | `contract.ManifestMajor` (`pkg/contract`) |
| `sdk/logs@1` | Log service, capability `log` | `1` | `contract.LogsV1Major` (`pkg/contract`) |
| `sdk/logs@2` | Log service, capability `log.v2` | `2` | `contract.LogsV2Major` (`pkg/contract`) |
| `sdk/settings@1` | Settings service | `1` | `contract.SettingsMajor` (`pkg/contract`) |
| - | go-plugin handshake cookie key (its value is the plugin ID) | `OMNIVIEW` | `sdk.HandshakeConfig` (`pkg/sdk`) |
<!-- wire-table:end -->

A successful handshake does not establish that the resource or utility versions match; rebuild the host and the plugin together when one of those changes.

## Exec sessions: how they end

These rules hold for sessions made by a `TTYHandler`, for a plugin built with an SDK that has them.

- **The end of the process.** A handler reports that its process is over by sending on `stopCh`. The
  manager then lets its reader take what the handler wrote to the terminal last, and only then closes
  the terminal and sends the Close signal: the output a process wrote before it ended comes before its
  Close signal, which is the last thing a session sends. The wait is bounded (500 ms on the manager's
  clock), so a consumer that does not take output cannot keep a session from ending; what was not read
  by then is lost. The terminals the SDK opens (`NewRealTerminalFactory`, the default) are waited for, and so
  is `exectest.FakeTerminal`, which a plugin tests with: both implement `exec.EndMarker`. A terminal from a
  custom `TerminalFactory` that does not is closed at once. A session ended by `CloseSession`, by
  `Manager.Close` or by the end of its stream is not waited for.
- **A session that ended before the host attached.** If a session ends by itself while no host is
  attached, its output is kept for the first `AttachSession` to it, which returns the output and
  the session as it was; no other call finds a session that has ended, and the output is gone after
  that attach. At most 32 sessions are kept, for one minute each, oldest first. A session that the host
  or the manager ended keeps nothing.
- **The end of a stream.** `Manager.Stream` serves the sessions with the stream opened last. When a stream
  ends, by its context or by the host closing its side of the RPC, the sessions it served are ended: their
  output can no longer be delivered. A stream that a newer one replaced ends nothing.
- **Output history.** Each session keeps the last `DefaultOutputBufferSize` bytes of its output in an
  `OutputBuffer`, a ring that allocates once and never again; `OutputBuffer.Total` counts every byte
  appended, kept or evicted.

## Shells inside a resource

A shell inside a resource (a container, a VM) starts with the handler's own command, so the provider chooses the shell. The host helps in two ways.

- **The shells to try.** The host sends the user's `terminal.remoteShells` setting (default `bash zsh ash sh`) in the session label `omniview.shells` of `exec.SessionOptions.Labels`: names or absolute paths separated by spaces. Try them in order and fall back to `sh`. Pass them to the remote shell as arguments, never as part of a script's text. A provider that ignores the label keeps its own command.
- **The shell that started.** As the very first output of the session, the command may report the shell it chose: `ESC ] 6973 ; omniview-shell ; shell=<name> ; path=<path> ; target=<resolved path> ; missing=<a,b> BEL` (written without the spaces). `shell` and `path` are required. `target` is the file that `path` resolves to when it is another file, and `missing` lists the shells tried before, which the resource does not have, separated by commas. Values use only letters, digits and `. _ + - / ,`, and a whole report takes at most 1,024 bytes. The host removes the report from the output and shows the shell on the terminal session's card. A report that is not at the start of the output stays output, which terminals ignore.

Only sessions the host streams read the report. A command planned for an external terminal should not print it.

## Native exec command planning

Exec handlers can optionally set `NativeCommandHandler` to plan a **fresh**
local process. This callback does not require `TTYHandler`. The separate
`exec.NativeCommandProvider` interface adds
`PlanNativeCommand(*types.PluginContext, exec.SessionOptions) (*exec.NativeCommand, error)`
without changing the existing `exec.Provider` interface. Discovery exposes
`SupportsNativeCommand`; metadata does not contain executable callbacks.
Missing callbacks and older plugins without the RPC return typed `UNSUPPORTED`.

`NativeCommand` contains `Executable string`, `Args []string`,
`Env map[string]string`, and `Cwd string`. Arguments are literal argv entries,
not a command-line string: never join, quote, or interpolate them through a
shell. Shell metacharacters remain literal. An empty executable, NUL in any
field, empty environment names, and `=` in environment names are rejected.
Empty arguments and empty environment values are valid. The existing resource-v2
metadata bounds also apply. Validation does not resolve executables or inspect
local paths.

Planning requires an explicit canonical resource `Reference` and `Route`, plus
matching selected connection metadata and the current admitted catalog revision.
The manager normalizes selectors, leases the sole started connection registry,
and checks catalog admission before and after the callback. Caller profile data
is replaced by the configured connection snapshot. The callback must revalidate
authoritative resource identity/incarnation; caller `ResourceData` is input, not
authorization. Unsupported authentication or identity checks must fail closed.

The gRPC planning client preserves caller deadlines and cancellation. When the
caller supplies no deadline, it applies a 30-second timeout; planning callbacks
must honor their request context.

Plans must not embed passwords, tokens, private keys, or other secrets in any
field, including argv and environment values. Only inherited local
authentication or reusable local credential references are supported. Validation
cannot detect secrets; enforcing this requirement is the provider's duty.

Planning never launches a process, allocates a PTY, or creates/modifies a session.
It does not transfer an existing PTY, remote working directory, shell history,
environment, or running process. The connection lease ends when planning returns.
Hosts must request a new plan immediately before a later launch, not cache plans
as authorization grants. Resource state can still change between planning and
launch. This SDK contract does not implement terminal application launch or UI.

## Register a resource provider

From [`pkg/main.go`](../examples/resource-plugin/pkg/main.go), after constructing the example's provider:

```go
plugin := sdk.NewPlugin(sdk.PluginOpts{ID: pluginID})
sdk.RegisterResourcePlugin(plugin, provider)
plugin.Serve()
```

This is a contextual excerpt: `pluginID` is `"notes"` and `provider` is the result of `newProvider` in the runnable example. `sdk.NewPlugin` also initializes settings and process logging. Do not print arbitrary output to stdout while serving: go-plugin uses it for its process protocol. The example prints its checkpoints only in `--smoke` mode.

## Resource operations are not separate plugin capabilities

Register **one** resource provider. Within its catalog, advertise only the resource operations each type and scope supports.

```mermaid
flowchart TD
    Plugin[Plugin process] --> Resource[resource capability]
    Plugin --> Logs[log capability]
    Resource --> Catalog[Catalog: required]
    Resource --> Get[Get: optional]
    Resource --> Enumerate[Enumerate: optional]
    Resource --> Writes[Mutation and actions: optional]
```

You do not register a new go-plugin service for each resource type or mutation verb. The resource transport dispatches operations to the provider.

## Share connection ownership

When the resource provider supplies `ConnectionContextProvider`, SDK registration binds compatible utilities to that provider's connection registry. Do not create a second native-client registry just for logs, exec, metrics, or agent actions.

Reference-bearing utility work requires its accepted catalog observation. Body-only or opaque utility work does not need a fabricated reference or catalog pin. An explicit route still requires the selected configured connection. Accepted sessions have utility-specific lifetimes; [manage connections](connections.md) before adding these integrations.

Resource logs use the existing session engine. An optional UUID correlates
acceptance with cleanup; it is not an authority token, readiness acknowledgement,
or idempotency key. Accepted native producers retain the shared generation lease
until they actually drain, independently of the creation RPC. See [resource
log-session ownership](resource-v2-api.md#resource-log-session-ownership).

Log sessions become ready when their initial source readers open, even if those
readers have no output yet. Readiness does not promise a first log line. Once all
producers finish, the session reports `CLOSED`; exhausted stream retries report
`ERROR`. A failed source leaves the session in `ERROR` even while healthy sources
finish; a later source opening does not announce readiness for a failed session.
Acquisition and read failures remain in local diagnostic logs.
`STREAM_ENDED` marks producer completion, including a finite read with zero lines.
Readiness remains observable if the caller pauses or resumes before a reader
opens; becoming ready does not override a paused session. The default output
channel retains bounded early output before the transport attaches. A slow or
unattached consumer applies backpressure, and session cancellation unblocks
output delivery rather than waiting for the transport to drain.

A handler that sets `logs.Handler.ReplayCount` lets a reader that asks for replay
markers with `logs.ParamReplayMarkers` be told where each source's replay ends
(`LogLine.Replay`, `StreamEventSourceCaughtUp`) and whether they will come at all
(`LogSession.ReplayMarkers`, known from the create reply). The handler's own stream is
delivered unchanged. See the README's "Replay markers" section for the contract.

A session can gain sources while it is alive: `UpdateSessionOptions` with
`enabled_sources` restarts every enabled source that is not running, including one
that ended on its own. A session is alive while its initial sources run and, after
that, while any other producer does: the watcher of dynamic sources, a source it
added, a source an update restarted. When the last has returned the session has
ended. `STREAM_ENDED` is sent and no source starts again: an update that would start
one is refused with a `CONFLICT` error and changes nothing, and so is one that lands
while the session is being closed. An update that starts no source (other options, a
selection that names none that is not running) is applied as ever, to an ended
session too. The refusal keeps its `CONFLICT` classification across the plugin
boundary.

## Next

- [Expose a resource type and implement Get](resources.md).
- [Expose agent-only work](#agent-only-work).
- [Manage native clients](connections.md).
- [Look up the resource API surface](resource-v2-api.md).
