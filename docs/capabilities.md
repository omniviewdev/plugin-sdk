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
| Tools | [`tools.RegisterPlugin`](../pkg/v1/tools/plugin.go) | Unary non-resource tools with a shared [`action.Descriptor`](../pkg/action/descriptor.go) and typed schemas. |
| Credentials | [`credential.RegisterPlugin`](../pkg/credential/plugin.go) | Credential types, issuers, discovery and generation-bound consumer slots; protected operations require an authenticated host callback. |
| Settings | `sdk.NewPlugin` and `PluginOpts.Settings` | Registered automatically; exposes settings and validation. |
| Lifecycle | `plugin.Serve()` | Registered automatically; exposes plugin identity, protocol, and capabilities. |

The utility `RegisterPlugin` helpers above return errors; check them. `RegisterResourcePlugin` does not return an error and rejects nil arguments by panicking. Host support and UI integration are separate from registering a Go implementation.

The Go package paths `pkg/v1/exec` and `pkg/v1/logs` are independent of resource RPC wire `5`. Both utilities use `action.TargetBuilder`. For backend work without a resource type, use [connection- or plugin-scoped actions](resource-v2-api.md#action-scopes-lanes-events-and-cancellation). Use a custom tool for agent-only work that does not belong to the resource action catalog.

For `credential`, add the manifest capability and register at least one type, issuer or slot. The lifecycle service advertises only registered capabilities. The host installs the per-process `(*credential.Plugin).GRPCDialOption()` before dialing, negotiates version 1, pins declarations to the installed plugin ID, and binds its callback service over mutually verified TLS before protected calls. Consume an attached slot with `credential.SourceFor` inside `CreateClient` or `OnStart`; never put material in connection data as a fallback. See the [author API](credentials-proposal.md#author-experience) and [host requirements](credentials-proposal.md#host-integration).

A forwarder states where it listens. `ForwarderResult.LocalHost` is the host its listener is bound to: an IP address (an IPv6 address may carry a zone of letters, digits, `.`, `_` and `-`) or `localhost` in any case. A forwarder that opens its own listeners reads it from their addresses with `networker.LocalHostOf`, and one that hands listening to a library states the address it asked the library to bind. The session carries it as `local_host` (`PortForwardSession.LocalHost`, protobuf field 10). Empty means the forwarder did not say: the SDK never fills it in (the local port it picked says nothing about where the forwarder listens). A value that cannot be stated (not UTF-8, longer than 255 bytes, a zone of other bytes, anything that is not an IP address or `localhost`) is dropped, so the session states none; the log records its length and which of these it was, never the value. A host that predates the field ignores it, and a plugin that predates it sends none.

**Reading `local_host`.** A consumer takes the forward as reachable only from this computer if and only if the host is not empty and is `localhost` (ASCII, any case) or an IP address that is loopback once an IPv4-mapped IPv6 address is unmapped: `127.0.0.0/8`, `::1` or `::ffff:127.x.y.z` (parse it with its zone, which does not change the answer). Every other host is reachable from other computers: `0.0.0.0` and `::` (every interface), a LAN address, a link-local address. Empty is unknown and is never loopback.

Connection-scoped custom tools require `tools.CallInput.Route` with an explicit,
nonempty resource-v2 `AccessRoute.Connection`. The body route may select a
connection without metadata; selected connection metadata, when present, must
match. The SDK binds tools to the resource provider's sole native registry and
replaces caller profile data with the configured connection under a generation
lease. Unknown, unstarted, or retired connections fail closed; cancellation or
retirement prevents a late handler result from being accepted. Opaque tools do
not require or fabricate resource catalog pins. Plugin-scoped tools accept
neither a route nor selected connection metadata and need no registry.

Callers that previously supplied only connection metadata must migrate with the host: the SDK does not infer a missing body route. The handler still receives its admitted `PluginContext`; it does not construct a protobuf request or create a second client registry.

Custom tools use the `omniview.sdk.tools.v3` namespace and contract version `3`.
There is no legacy namespace or metadata-route fallback. Discovery provides
shared action descriptors; calls require the digest of the descriptor admitted
by the caller. Effects and MCP hints do not grant access.

The tool manager admits and compiles the required `ParamsSchema` and any
`OutputSchema` at registration. It validates arguments before native admission
and checks declared structured output before success. See the [tool guide](tools.md)
for the shared Draft 2020-12 subset, descriptor pins, and safe error contract.

Schema JSON and raw tool values are bounded to 1 MiB, 10,000 JSON nodes, and
depth 128. Schema declaration work (JSON nodes plus schema nodes) is bounded
to 10,000; that work multiplied by the square of the raw instance node count
must not exceed 1,000,000. Numbers remain exact, with a 4,096-character token
limit and exponent magnitude at most 4,096. `minLength` is a nonnegative
integer at most the platform's maximum `int`. Validation fails on budget
exhaustion, duplicate JSON keys, or unsupported constraints rather than skipping
assertions. References and coercion are not supported.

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
| `tools` | backend |
| `credential` | backend |
| `ui` | UI |
| `visuals` | data |
| `themes` | data |
| `checks` | data |
| `agent` | data |
| `signals` | backend |
<!-- capability-names:end -->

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

A host and a plugin each state these versions, and they change independently: a new resource wire does not change the process protocol, and the reverse. The table is generated from the Go constants by [`internal/docsgen`](../internal/docsgen), and a test in that package fails when a constant changes and this table does not. After changing a constant, run `DOCSGEN_UPDATE=1 GOWORK=off go test ./internal/docsgen` and commit this file with the change.

<!-- wire-table:start (generated by internal/docsgen from the Go constants; do not edit) -->
| Contract | Version | Go constant |
| --- | --- | --- |
| Resource RPC | `5` | `resourcev2.WireVersion` (`pkg/resource/v2`) |
| Custom tools contract | `3` | `tools.ContractVersion` (`pkg/v1/tools`) |
| Host callback broker | `2` | `hostconnections.Version` (`pkg/v1/hostconnections`) |
| Resource-aware exec sessions | `2` | `exec.ResourceSessionWireVersion` (`pkg/v1/exec`) |
| Resource-aware log sessions | `2` | `logs.ResourceSessionWireVersion` (`pkg/v1/logs`) |
| Resource-aware metrics | `2` | `metric.ResourceWireVersion` (`pkg/v1/metric`) |
| Resource-aware port forwards | `2` | `networker.ResourceWireVersion` (`pkg/v1/networker`) |
| Finite-resource metrics | `2` | `metric.FiniteWireVersion` (`pkg/v1/metric`) |
| Credential transport | `1` | `protocol.Version` (`pkg/credential/protocol`) |
| Activity reporting | `1` | `activity.Version` (`pkg/activity`) |
| Host graph reads | `1` | `hostgraph.Version` (`pkg/v1/hostgraph`) |
| Signal frame (`omniview.signals.frame`, type version major.minor) | `1.0` | `signals.CurrentVersion` (`pkg/signals`) |
| gRPC metadata header `omniview-protocol-version` | `2` | `rpcmeta.ProtocolVersion` (`internal/rpcmeta`) |
| go-plugin process protocol | `1` | `sdk.CurrentProtocolVersion` (`pkg/sdk`) |
| go-plugin handshake cookie key (its value is the plugin ID) | `OMNIVIEW` | `sdk.HandshakeConfig` (`pkg/sdk`) |
<!-- wire-table:end -->

A successful handshake does not establish that the resource, tools or utility versions match; rebuild the host and the plugin together when one of those changes.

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
    Plugin --> Tools[tools capability]
    Resource --> Catalog[Catalog: required]
    Resource --> Get[Get: optional]
    Resource --> Enumerate[Enumerate: optional]
    Resource --> Writes[Mutation and actions: optional]
```

You do not register a new go-plugin service for each resource type or mutation verb. The resource transport dispatches operations to the provider.

## Share connection ownership

When the resource provider supplies `ConnectionContextProvider`, SDK registration binds compatible utilities to that provider's connection registry. Do not create a second native-client registry just for logs, exec, metrics, or custom tools.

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
- [Expose a non-resource custom tool](tools.md).
- [Manage native clients](connections.md).
- [Look up the resource API surface](resource-v2-api.md).
