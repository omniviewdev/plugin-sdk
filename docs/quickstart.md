# Build a read-only resource plugin

> This quickstart targets SDK v0.45.0 and resource RPC wire `5`. See the [resource API reference](resource-v2-api.md) when upgrading.

[Docs home](README.md) → Quickstart → [Resource tasks](resources.md)

To change the window's colors without writing plugin code, use the [theme quickstart](themes.md#quickstart).

## Goal

Run a plugin provider that reads an immutable JSON note. Then build its real host-facing entrypoint and link the plugin into Omniview.

You will:

1. Discover the `notes` catalog through the `local` route.
2. Read `note/welcome` with a catalog revision pin.
3. Preserve an integer larger than JavaScript's exact integer range.
4. Build a binary that registers the provider and serves the SDK transport.
5. Link the plugin folder into Omniview and check that it is Dev-linked, provides Resources, and shows Build: Ready.

This example has no cloud service, Kubernetes dependency, client lifecycle, enumeration, writes, or watch stream. `native` means this provider's JSON representation.

### Report process-owned activity

Use `plugin.Activities()` to obtain an `activity.Reporter`. Call `BeginTask`,
`ReportTask`, and `FinishTask` for real work; use `PublishMessage`, `UpsertAlert`,
and `ResolveAlert` for independent observations. These methods return host-owned
records. Calls return an unavailable error until the host binds the reporting
service. Do not fabricate success when reporting fails.

The host calls `lifecycle.Client.ServeActivities(ctx, reporter)` once for each
plugin process and invokes the returned stop function when that process retires.
The context bounds negotiation, not task execution. This backchannel is separate
from delegated host connections and does not need a delegation token. The host
injects plugin identity and enforces ownership; payload identity is not authority.
Old SDKs return gRPC `Unimplemented` during activity negotiation.

`BeginTask` takes an `activity.BeginTaskRequest`: a `Spec` plus, optionally,
`Cancellation` and `OnCancel`. `Cancellation` says what Cancel does: `"stop"`
interrupts the work and what was done stays; `"detach"` stops following while the
native work goes on. Neither claims a rollback. With `Cancellation` you must pass
`OnCancel`, and `OnCancel` is refused without it. Without both, the host offers no
Cancel. When the person cancels, the SDK runs `OnCancel` once on its own
goroutine; it must return quickly. It does not finish the task: report the outcome
with `FinishTask` (state `"cancelled"` when the work stopped). `OnCancel` stays
registered until a `FinishTask` succeeds; after that, a cancel finds nothing.
Binding `Cancel(taskID)` reports whether the task was still running. `OnCancel` can
run while a `FinishTask` of the same task is in flight, or just after it returned.
A panic in `OnCancel` is recovered and logged.

`Cancellation`, `OnCancel` and `Data` need a host of v0.35 or later. An older host
refuses them ("Activity report rejected."), so the whole `BeginTask` fails, and a
plugin cannot tell the host's version beforehand: pass them only when the plugin
requires that host version.

`ReportTask` and `FinishTask` may carry `Data`, a typed `resourcev2.Value` (at most
`activity.MaxRecordDataBytes` encoded). The host keeps the latest data on the
record: a progress report's, then the result's.

The reply to a report is the host's record without the members only the host's
windows read: `finishedAt`, `action`, `data` and `task.cancelEffect`. A plugin does
not see them, and a reply that carries them would be refused by an SDK that
predates them.

### Say how a run stands

`ActivityPresentation.Run` is the work in detail, for the page of that one run: `Phases` in their
order, `Groups` with a count, `Items` with a state and a reason, and `Log`, the last lines. Every
part is optional and none knows a product. It is the same for a task you report and for the progress
of a streaming action. This task imports a file:

```go
task, err := plugin.Activities().BeginTask(ctx, activity.BeginTaskRequest{Spec: activity.Spec{
	Presentation: resourcev2.ActivityPresentation{Title: "Import orders.csv"},
}})
// … and while it works:
_, err = plugin.Activities().ReportTask(ctx, activity.ReportTaskRequest{
	ID: task.ID,
	Presentation: resourcev2.ActivityPresentation{
		Title:    "Import orders.csv",
		Progress: &resourcev2.ActivityProgress{Kind: "units", Current: "4100", Total: "9000", Unit: "rows"},
		Run: &resourcev2.ActivityRun{
			Phases: []resourcev2.ActivityPhase{
				{ID: "read", Title: "Read", State: resourcev2.ActivityDone},
				{ID: "write", Title: "Write", State: resourcev2.ActivityRunning},
			},
			Groups: []resourcev2.ActivityGroup{
				{ID: "orders", Title: "orders", Kind: "Table", State: resourcev2.ActivityRunning, Done: 4098, Failed: 2, Total: 9000},
			},
			Items: []resourcev2.ActivityItem{
				{ID: "812", Group: "orders", Title: "Row 812", State: resourcev2.ActivityFailed, Reason: "Invalid date", Message: "2026-02-30 in column shipped"},
				{ID: "977", Group: "orders", Title: "Row 977", State: resourcev2.ActivityFailed, Reason: "Duplicate"},
			},
			Log: []string{"batch 41 written"},
		},
	},
})
```

- **States** are `waiting`, `running`, `blocked` (it cannot get further, and may or may not go on
  trying), `done`, `failed`, `unknown` (nobody knows whether it happened, such as a request that got
  no answer) and `skipped` (with the reason `Stopped` for what a person stopped before it ran). A host
  reads a state of a later SDK as `unknown`.
- `Phase` on a group is the ID of its phase, for work that comes twice, such as an upgrade and its
  rollback.
- **Send the whole run each time.** A report without `Run` leaves the last one as it was.
- **A run never costs the report or the work.** A part that is wrong (no ID, one of more than 512
  bytes or one that came before, a state that there is not) is left out and counted, a wrong time or
  resource is left out alone, and the SDK logs the first mistake once.
- **Too much is cut**: 16 phases, 64 groups, 200 items, 50 lines of 512 bytes, 64 KB of JSON, which
  is some 110 items with a resource and a message each. What failed, is unknown or is blocked is kept
  first, each group keeps an item, and the order stays. `MorePhases`, `MoreGroups` and `MoreItems`
  count what was left out. Set the counts of a group yourself: they are of all its items, and a
  `Total` of 0 says that it is not known.
- **Report a few times a second at most.** Each report replaces the last, and one can be 128 KB.
- `Resource` on a group or item is a resource of the activity's connection. The host opens it, and
  its log, so do not copy the log of a resource into `Log`.
- `Old` is for work that replaces things: `Old` on an item marks one that goes, `Old` on a group
  counts those still there.
- **Only a person sees it.** It is not given to agents, and no line of `Log` is stored. Send no
  secret all the same.
- A host says itself that it keeps runs. One that does not is sent the presentation without it. Keep `Title`,
  `Message` and `Progress` right on their own.

Resource action streams send
`action.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]`.
Emit `action.EventReady`, then optional progress and affected-resource receipts,
then exactly one terminal event (`EventComplete`, `EventError`, `EventCancelled`,
or `EventUnknown`). Return without closing the SDK's channel. Progress carries
`Data` (validated by `ProgressSchema`), `Activity`, or both. Completion may carry
`Data` validated by `OutputSchema`. Errors carry a registered code and a public
sentence in `Error.Message`. Presentation contains data only: plain text, typed
navigation or action intents, metrics, and progress. Never include callbacks or
executable URLs. Hiding a notification does not cancel work, and lost observation
does not mean work stopped. See [streaming actions and receipts](resource-v2-api.md#action-scopes-lanes-events-and-cancellation).

## Prerequisites

- A checkout of this repository.
- Go 1.27 or newer, matching [go.mod](../go.mod).
- A terminal at the repository root. Go may download dependencies on the first run.
- For the last step only: the Omniview desktop app.

No running Omniview host or installed manifest is needed for the smoke path.

## 1. Run the provider

From the repository root:

```sh
GOWORK=off GOFLAGS= go run ./examples/resource-plugin/pkg --smoke
```

The plugin's Go entry is the `pkg` folder because Omniview builds a linked plugin with `go build -o <output> ./pkg`. Expected output:

```text
catalog: provider=notes type=note representation=native get=true
record: authority=smoke-host id=welcome title=Welcome to resource plugins
sequence: kind=int64 value=9007199254740993
```

Checkpoint: the note was read from embedded JSON, not a fabricated client response. The integer retained its exact decimal value.

`--smoke` calls the actual controller's `Catalog` and pinned `Get` methods in-process. It does not test gRPC, host installation, or authorization. The harness explicitly stands in for the host with `smoke-host`; production code must use host-issued authority and grants. A catalog pin records an observation, not permission.

## 2. Find the moving parts

Repository tree:

```text
examples/resource-plugin/
├── plugin.yaml             # Host-readable plugin metadata
└── pkg/
    ├── main.go             # Plugin registration and smoke harness
    ├── provider.go         # Catalog and Get callbacks
    └── data/
        └── welcome.json    # Immutable resource body
```

| File | Read it for |
| --- | --- |
| [pkg/main.go](../examples/resource-plugin/pkg/main.go) | Process entrypoint, error handling, `Close`, and pinned smoke request |
| [pkg/provider.go](../examples/resource-plugin/pkg/provider.go) | Lifecycle-free controller, scoped capability, embedded file read |
| [plugin.yaml](../examples/resource-plugin/plugin.yaml) | Plugin ID `notes` and the resource capability |
| [pkg/data/welcome.json](../examples/resource-plugin/pkg/data/welcome.json) | JSON strings, integer, boolean, list, and null |

[Plugin layout and entry](plugins/layout.md) explains why the Go entry sits in `pkg/` and what else a plugin folder holds.

```mermaid
sequenceDiagram
    participant H as Smoke harness (host stand-in)
    participant C as SDK controller
    participant P as Provider callbacks
    participant F as Embedded JSON
    H->>C: Catalog(route=local)
    C->>P: catalog(ctx, request)
    P-->>C: notes / note / native / Get
    C-->>H: Catalog with SDK-managed revision
    Note over H: Pin returned revision and provide stand-in authority
    H->>C: Get(note/welcome, native)
    C->>P: getNote(ctx, nil, request)
    P->>F: fs.ReadFile(data/welcome.json)
    F-->>P: JSON bytes
    P-->>C: Record with unchanged reference
    C-->>H: Validated record
```

## 3. Understand catalog and dispatch

`pkg/provider.go` — contextual excerpt from [`newProvider`](../examples/resource-plugin/pkg/provider.go):

```go
func newProvider() (*resourcev2.Controller[struct{}], error) {
	return resourcev2.NewController(resourcev2.Config[struct{}]{
		Catalog: catalog,
		Registrations: []resourcev2.Registration[struct{}]{{
			Type: resourceTypeID,
			Get:  getNote,
		}},
	})
}
```

`Catalog` is required. `Get` needs both a callback and a positive catalog capability. The catalog declares one type, one representation, and an empty scope because notes have no scope dimensions.

The private constants are `pluginID = "notes"`, `resourceTypeID = "note"`, and `representationID = "native"`.

`pkg/provider.go` — contextual excerpt from [`catalog`](../examples/resource-plugin/pkg/provider.go):

```go
Capabilities: []resourcev2.Capability{{
	Operation: resourcev2.OperationGet,
	Scope:     resourcev2.QueryScope{},
}},
```

No `Lifecycle` is configured. The controller can dispatch these callbacks with a nil client. `local` is an explicit logical route, not a network connection or an authority. The callback rejects other route names. A real host still owns connection selection and admission.

The controller manages catalog epochs. The smoke harness pins the returned revision rather than constructing an epoch itself.

## 4. Follow the read

`pkg/provider.go` — contextual excerpt from [`getNote`](../examples/resource-plugin/pkg/provider.go):

```go
body, err := resourcev2.JSONToValue(data)
if err != nil {
	return resourcev2.Record{}, &resourcev2.ResourceOperationError{
		Code: "INTERNAL", Message: "The embedded note could not be decoded.", Err: err,
	}
}
```

`getNote` accepts only the fixed `welcome` ID, then reads `pkg/data/welcome.json` (embedded as `data/welcome.json`) with `fs.ReadFile`. It never turns arbitrary IDs into filesystem paths.

`JSONToValue` preserves supported scalar intent. Decoding through `map[string]any` first would turn numbers into `float64`. Native JSON strings stay strings, including timestamp-looking text.

The returned record copies `request.Reference` unchanged. Provider, host authority, type, scope, and ID identify the resource; `Route.Connection` only selects the access path.

The callback checks cancellation before work, after the file read, and after conversion. Embedded file reads are short synchronous reads; `fs.ReadFile` itself has no context parameter. Errors expose public-safe messages and retain raw causes in `Err`.

## 5. Build the host-facing binary

From the repository root:

```sh
GOWORK=off GOFLAGS= go build -o ./examples/resource-plugin/notes-plugin ./examples/resource-plugin/pkg
./examples/resource-plugin/notes-plugin --smoke
```

Checkpoint: the built binary prints the same three smoke lines.

`pkg/main.go` — contextual excerpt from [`run`](../examples/resource-plugin/pkg/main.go):

```go
plugin := sdk.NewPlugin(sdk.PluginOpts{ID: pluginID})
sdk.RegisterResourcePlugin(plugin, provider)
plugin.Serve()
```

Without `--smoke`, this is a host-launched plugin process, not a standalone HTTP server. The entrypoint closes the controller on return and joins any close error with the operation error. The SDK transport also supports provider retirement. This example has no external clients to release.

### Installation and launch boundary

The SDK does not supply a host installer or UI launcher in this repository. Use your host's plugin installation and launch workflow; the build command alone does not install the plugin. Step 6 links the folder into Omniview, which does the following for you.

Before launching the default entrypoint, the host must:

1. Install [plugin.yaml](../examples/resource-plugin/plugin.yaml) at `<selected-state-root>/plugins/notes/plugin.yaml`.
2. Launch the built executable through the SDK-compatible plugin transport.
3. Supply its selected state root and workspace context, then own connection admission, authority, and grants.

[`sdk.NewPlugin`](../pkg/sdk/plugin.go) reads this installed manifest, not the source-tree manifest or the executable's current directory. Its `id` must match `PluginOpts.ID`. Missing or mismatched metadata causes startup to panic.

[`state.ResolveRoot`](../pkg/state/root.go) uses absolute `OMNIVIEW_STATE_DIR` when supplied. Without workspace context it falls back to `$HOME/.omniview`. With `OMNIVIEW_WORKSPACE_FILE`, the host must supply a matching resolved state root. Do not guess a development profile path or copy files into a different host profile.

The SDK handshake uses the protocol version the SDK was built with, `1`. The
manifest does not name it: `plugin.yaml` has no `sdk_protocol_version` key. It is
independent of the `omniview-protocol-version: 2` gRPC metadata header and the
resource RPC wire version `5`.
Rebuild against a matching host; a successful SDK handshake does not establish
resource compatibility.

## 6. Link the example into Omniview

Linking points Omniview at the plugin's source folder. Omniview builds the folder itself, installs the manifest, starts the process, and rebuilds when you save a `.go` file under `pkg/`. This is why the entry is `pkg/main.go`: Omniview runs `go build -o <its own output> ./pkg` in the linked folder, and a folder without `pkg/` is refused before the first build.

Linking is a step a person takes in the app, because Omniview builds and runs code from the folder and asks you to confirm. You need the Omniview desktop app, and `go` on its `PATH` (or set in **Settings → Developer → Go Path**).

1. Open the **Plugins** page.
2. Choose **Add a plugin** (the `+` beside the refresh button), then **Link a development folder…**. Only the desktop app's own window offers it.
3. Pick `examples/resource-plugin` in your checkout: the folder that holds `plugin.yaml` and `pkg/`, not `pkg/` itself.
4. Confirm **Link Embedded Notes?** with **Link folder**. The plugin ID `notes` must not be installed already.

Checkpoint: the **Installed** list shows **Embedded Notes** with a **Dev-linked** chip. Its **Details** card gives the source as "Linked from a source folder" and says it provides **Resources**. Its **Development** card shows **Build: Ready**, with **Rebuild** and **Show build output** beside it. A failed build shows **Build: Failed**, and the output holds the compiler's error.

The quickstart ends here, and the notes are not visible in the app: Omniview draws only the pages a plugin contributes, and this example is a Go provider with no UI, so no window lists `note/welcome`. What you can verify in the app is the checkpoint above (**Dev-linked**, **Resources**, **Build: Ready**); you read the record itself in the smoke run of step 1.

A development build of Omniview offers the same link from a terminal (`omniview-dev plugin dev link --path <folder> --workspace <workspace> --wait`); see the [development CLI guide](https://github.com/omniviewdev/omniview/blob/main/docs/development-cli.md).

## Next

- [Plugin layout and entry](plugins/layout.md): the folder, `plugin.yaml` and the rules the host applies to both.
- [Resource tasks](resources.md): add operations and representations deliberately.
- [Connections](connections.md): introduce a real client lifecycle when your provider needs one.
- [Resource v2 API lookup](resource-v2-api.md): find request types and callback contracts.
