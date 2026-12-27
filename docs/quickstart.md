# Build a read-only resource plugin

[Docs home](README.md) → Quickstart → [Resource tasks](resources.md)

To change the window's colors without writing plugin code, use the [theme quickstart](themes.md#quickstart).

## Goal

A plugin with a Go backend whose list is in the app after you link its folder: one connection, **Local**, with one type, **Note**.

You will:

1. Create the plugin with `ov plugin new`.
2. Read what its backend says and test it.
3. Check all of it with `ov plugin check`.
4. Link the folder into Omniview and open the list.

The notes are in the code: no cloud service, no cluster, no network.

## Prerequisites

- [`ov`](ov.md#install), the plugin author's tool.
- Go 1.27 or newer, matching [go.mod](../go.mod). Go downloads the SDK on the first run.
- Node 22.12 or newer and pnpm, for the plugin's UI.
- For the last step only: the Omniview desktop app with the new interface.

## 1. Create the plugin

```sh
ov plugin new notes --kind resource
cd notes
```

`ov` writes the folder, then runs `go mod tidy` in it and `pnpm install` in `ui/`. `--module github.com/you/notes` names the Go module; by default it is `omniview.local/notes`.

```text
notes/
├── plugin.yaml             # What the app reads: the id and the capabilities
├── go.mod                  # The SDK, and the two forks that the SDK builds with
├── pkg/
│   ├── main.go             # Starts the plugin
│   ├── provider.go         # The connection, the type and how it is read
│   └── provider_test.go    # Asks the provider as the app does
└── ui/
    └── src/
        ├── entry.ts        # The sidebar: an overview page and the list of notes
        └── page.tsx        # The overview page
```

[Plugin layout and entry](plugins/layout.md) explains why the Go entry sits in `pkg/` and what else a plugin folder holds.

## 2. Read the backend

`pkg/provider.go` makes one [`Controller`](resource-v2-api.md), the SDK's implementation of a resource provider. It checks every request against the catalog and calls your functions:

| Part | What it says |
| --- | --- |
| `connections` | The connections a person can open: **Local**, which connects when the plugin starts. |
| `catalog` | The type `note`, that it can be listed and read, the columns of its list, and `name`, which narrows a list to notes by their IDs. |
| `ResolveSchema` | What the body of a note holds. The app shows a column, or a value on the note's page, only for a field that the schema declares. |
| `listNotes` | One page of notes, and where the next one starts: all of them, or those whose IDs the request names. The page of one note reads it this way. |
| `getNote` | The one note a request names. |

Replace `notes`, and then `listNotes` and `getNote`, with what your plugin reads. Add a type to the catalog only with the operations you serve: see [resource tasks](resources.md).

```sh
go test ./...
```

The tests connect, read the catalog, list a page at a time, read one note both ways, and hold the columns to the schema. They do not test gRPC, installation or permission: a host does those.

The app's list needs no page code. `ui/src/entry.ts` opens it with one sidebar entry. Declare no `landing` beside it: the app sends every entry that names no connection to the landing.

```ts
{ id: 'notes', label: 'Notes', icon: 'list', page: 'omniview.schema', params: { type: 'note' } }
```

## 3. Check the plugin

```sh
ov plugin check
```

One run builds and tests the Go and the UI, packs the plugin and compares it with the app build of the installed runtime, and says all that is wrong with file and line. [Check a plugin](ov.md#check-a-plugin) says what each stage does. A new plugin has warnings only, about what publishing needs.

### Installation and launch boundary

The SDK does not supply a host installer or UI launcher in this repository. Use your host's plugin installation and launch workflow; the build command alone does not install the plugin. Step 4 links the folder into Omniview, which does the following for you.

Before launching the default entrypoint, the host must:

1. Install the plugin's `plugin.yaml` at `<selected-state-root>/plugins/notes/plugin.yaml`.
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

## 4. Link the plugin into Omniview

Linking points Omniview at the plugin's source folder. Omniview builds the folder itself, installs the manifest, starts the process, and rebuilds when you save a `.go` file under `pkg/`. This is why the entry is `pkg/main.go`: Omniview runs `go build -o <its own output> ./pkg` in the linked folder, and a folder without `pkg/` is refused before the first build. It runs `pnpm run dev` in `ui/`.

Linking is a step a person takes in the app, because Omniview builds and runs code from the folder and asks you to confirm. You need `go`, `node` and `pnpm` on the app's `PATH` (Go's path can also be set in **Settings → Developer → Go Path**).

1. Open the **Plugins** page.
2. Choose **Add a plugin** (the `+` beside the refresh button), then **Link a development folder…**. Only the desktop app's own window offers it.
3. Pick the folder that holds `plugin.yaml` and `pkg/`.
4. Confirm with **Link folder**. No plugin with the id `notes` may be installed already.
5. Open the plugin from the rail and choose **Notes** in its sidebar.

When something fails, a build error is under **Show build output** on the plugin's page, and what the running plugin writes to standard error is in `~/.omniview/logs/plugin.notes.log`.

A development build of Omniview offers the same link from a terminal (`omniview-dev plugin dev link --path <folder> --workspace <workspace> --wait`); see the [development CLI guide](https://github.com/omniviewdev/omniview/blob/main/docs/development-cli.md).

## Report process-owned activity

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

## Next

- [Plugin layout and entry](plugins/layout.md): the folder, `plugin.yaml` and the rules the host applies to both.
- [Resource tasks](resources.md): add operations and representations deliberately.
- [Connections](connections.md): introduce a real client lifecycle when your provider needs one.
- [Resource v2 API lookup](resource-v2-api.md): find request types and callback contracts.
- [`examples/resource-plugin`](../examples/resource-plugin/README.md): a provider with no client lifecycle that reads one embedded document, with a smoke run without a host.
