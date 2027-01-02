# Changelog

The contract changes of each release of the SDK, from the snapshots of its surfaces (pkg/contract/snapshots).
Written by hack/release.sh; do not edit a section by hand.

## v0.90.0 - 2027-01-02

### Contract changes

- `sdk/signals@1`: revision 8 → 9, 2 items added

## Notes for plugin authors: v0.90.0

Nothing has to change in a plugin.

- **A read of rows may select its sources.** `RowsRead.Selection` asks for the lines of one container or any other
  sources, as a live session can. A logs signal says that it takes one with `Descriptor.SelectsRows`; a provider that
  answers with `logs.Service.Query` only has to set it. A host sends a selection only to a signal that says so. (#391)
- **A log of several sources opens with an equal share of each.** The first sources took most of the first lines. The
  line that says that a source failed is in words now, such as `failed: access was denied`, and a test that compares it
  needs them. (#393)
- **Long lines cost less.** A line of 4 KB goes through a session in about 40% less time. (#392)
- **Text of logs is read by one package.** `pkg/text/scan` finds the format of a line (JSON, logfmt, klog, access logs),
  its level, time, message and fields, and the places to color. `pkg/text/query` parses and runs a search such as
  `level:error status:>=500`. No part of the SDK calls them yet. (#390, #394)

## v0.89.0 - 2026-12-31

### Contract changes

No contract changes.

## Notes for plugin authors: v0.89.0

Nothing has to change in a plugin. A visual pack with `line` or `missing` needs a host that is built with this version:
older hosts, and an older `ov`, refuse the pack (K010). Set `min_ide_version` to the first Omniview that has it.

- **Lines with a color.** `graph.types[].line` colors the lines that begin at a resource, with a tone and a label that
  says what the color means, for all of its lines or for some relationship types. (#388)
- **What is missing.** `graph.types[].missing` names, by a fact of the resource, what the resource leads to. A host that
  has listed those types and has no such line may draw a card for it. (#388)
- **Actions on a type with a key kind of your own.** They were refused by the client. They run now. (#388)

## v0.88.0 - 2026-12-31

### Contract changes

- `sdk/resource@5`: revision 26 → 29, 87 items added

## Notes for plugin authors: v0.88.0

Nothing has to change in a plugin. Both new parts need a host that announces them. Omniview 0.38.0 and earlier do not.

- **Creates that are followed.** `Registration.Create` with `CreateFacts` makes an object whose name the backend gives,
  whose work takes minutes, or whose answer can get lost. `Registration.ObserveRun` with `Lifecycle.Reached` lets the
  host look later what became of it, also after a restart. A type that declares `Create` gets its creates there and no
  longer through `Mutate`; updates and deletes stay. An older host still reaches `Create`, but is refused where it could
  not tell a person what happens. Declaring a create offers it to agents too, as before. See
  [creates that are followed](docs/resource-v2-api.md#creates-that-are-followed). (#385, #386)
- **A connection that now reaches another system.** Return `resourcev2.NewReplaced(name)` from `CreateClient` or
  `CheckConnection`, and follow the connection only when `resourcev2.AcceptedTarget(ctx)` is that name: it is the
  person's answer. Set `min_ide_version` to the first Omniview that hands answers on. See
  [taking the answer](docs/connections.md#say-that-a-connection-now-reaches-another-system-and-take-the-answer). (#383)

## v0.87.0 - 2026-12-30

### Contract changes

No contract changes.

## Notes for plugin authors: v0.87.0

The SDK is licensed under Apache-2.0 from this version on. No contract changes. Nothing has to change in a plugin.

- **License.** v0.87.0 is the first version under the Apache License, Version 2.0. v0.86.1 and earlier stay under the
  AGPL-3.0: the `LICENSE` file of each tag applies to it. A `NOTICE` that lists the SDK with its license needs the new
  one. (#382)
- **`ov plugin new`.** Both kinds of new plugin pin `@omniviewdev/kit`, `@omniviewdev/runtime` and
  `@omniviewdev/vite-plugin` at 0.38.0 and name `min_ide_version: 0.38.0`, so Omniview 0.37 refuses them. The UI
  template writes its tab with `defineOffer` in place of `defineViewOffer`. A plugin that exists already is not changed,
  but runtime 0.37.0 and later have no `defineViewOffer`: when you raise the runtime, write `defineOffer(point, { … })`,
  with `when` as in the template. (#375)
- **Views in TypeScript.** `docs/ov.md` says how a plugin with a `ui/` writes a view as `<name>.view.ts`, from which the
  build writes the YAML. (#377)
- **`NativeAuthorityHint`.** The docs say now what a host relies on: the `ID` is the same in the next process of the
  plugin and changes only with the system. Omniview may ask the person when it changes. Do not make an `ID` up for a
  process; leave the hint out where nothing native says one. (#381)

## v0.86.1 - 2026-12-27

### Contract changes

No contract changes.

## Notes for plugin authors: v0.86.1

No contract changes. `ov plugin pack`, `check` and `verify` treat the files that a check names differently. (#379)

- A package holds the `docs` page of each check and the `steps` file of each manual fix now. Before, `pack` left them
  out without a word.
- The paths start beside `plugin.yaml`, not beside the check pack. A named file that is not there, is over 64 KiB, is a
  link or not a regular file, or is empty or not UTF-8 is an error. Move the files, or correct their names.
- `verify` refuses an archive that an earlier `ov` packed without these files.
- More than 1 MiB of these files in one plugin is a warning: a host keeps no more.

## v0.86.0 - 2026-12-27

### Contract changes

No contract changes.

## Notes for plugin authors: v0.86.0

This release holds removals and one bug fix. No contract changes. Nothing has to change in a plugin unless it wrote one
of these names itself.

- `sdk.LegacyClientPluginContextInterceptor` is gone: it was deprecated, and `ClientPluginContextInterceptor(log)` is
  what it called. (#373)
- A provider that states the trait `bestEffortUpdates`, or a catalog capability with the operation `update`, is refused
  now. Both were accepted for old providers and granted nothing. A change to an object is `mutationUpdate`, and source
  updates are `sourceUpdates`. (#373)
- A crash report of a program built with Go 1.27 names the goroutine that crashed also where goroutines have pprof
  labels: before, a crash while profiling named another one. (#374)

## v0.85.0 - 2026-12-27

### Contract changes

- `sdk/manifest@1`: revision 5 → 6, 1 item added
- `sdk/resource@5`: revision 25 → 26, 6 items added

## Notes for plugin authors: v0.85.0

No surface major moved, and nothing has to change in a plugin. What is new in the contract is sent only to a host that
announces it, or is a manifest key.

### A shared sign-in

`types.Connection.UnpromptedSignIn` is an opaque key of the sign-in that a connection uses, stated only where a start
with it asks nobody: one value, so never one word without the other. It is sent only to a host that announced
`FeatureConnectionUnpromptedSignIn`. See [sign in once](docs/connections.md). (#364)

### What stands now, in the form of a planned action

`SchemaProperty.Path` is a JSON Pointer (RFC 6901) below the root of the chosen object's body: the host shows what stands
there in the field, and no code of the plugin runs. Only a string, number, integer or boolean parameter of an action with
`Accepts` has one, with no `Default` and not in `Required`; anywhere else the descriptor is refused. A host from before it
is sent the action without the paths. A pointer is one place. (#367, #370)

### Suggested actions

An export may name, in `exports.connections.actions`, its own actions that a fix of another plugin's check may suggest,
on a type it lends for `update`. Without the list no action is open. A list holds 1 to 100 action ids. Omniview 0.36
ignores the key; a host built with an earlier SDK after 0.36 refuses it as unknown. (#366)

### Checks of another plugin's types

A plugin of only checks may require another plugin's connections, to read (`catalog`, `get`, `enumerate`), with
`min_ide_version: 0.37.0` or later. `update` is refused. `check.not-run` now warns of a check of a type that `requires`
does not ask to `enumerate`. The host needs its own fix to take such a plugin. See [checks on a shared
type](docs/connections.md#checks-on-a-shared-type). (#369)

### Views

- `ov view check` and `ov plugin check` (rule `views.provider`) warn of a view whose `provider` is another plugin: the
  app draws a view only of a plugin's own types. A view file that is no YAML says what is wrong. (#365)
- A word of a later view format now costs the section that holds it, not the file: a host that reads with `Drawn` leaves
  that section out and draws the rest. For an author nothing changes: `check` and `pack` report every such word as an
  error. (#371)
- A plugin with views still fails `ov plugin check` against the runtime that `ov plugin new` pins, which does not know
  views. (#365)

## v0.84.0 - 2026-12-27

### Contract changes

- `sdk/capabilities@1`: revision 0 → 1, 1 item added
- `sdk/manifest@1`: revision 4 → 5, 2 items added

## Notes for plugin authors: v0.84.0

No surface major moved, and nothing has to change in a plugin. **For a host:** one that pins this release must also hold
the reader of view files (V6 PR 4). An app with the `views` capability and no reader takes such a plugin and draws
nothing of it.

### View files

A plugin may describe the detail view of a type in data: a `.yaml` file in the format `omniview.view/v1`, named under
`views.files` in `plugin.yaml`, with the new capability `views` (1 to 16 files; one view for a provider and type).

- `ov view check [file or folder]... [--object sample.yaml]` checks files, and with a sample shows what they would
  read. `ov view schema` writes the JSON schema, `schema/view/v1.json`. (#359)
- `ov plugin pack`, `verify` and `check` hold the files to the format and refuse a bad one (`K010`). `check` warns of a
  `.yaml` file under `views/` that the manifest does not name, and of a missing `min_ide_version`. (#360)
- No released app draws views. Omniview 0.36 installs such a plugin and shows nothing of it. A later app without this
  SDK refuses its manifest as incompatible.

### Also

- A finding of `verify` and `check` may have a `path`, a JSON Pointer into the file. A reader that holds the earlier
  report schema, which allows no other member, refuses a report that has one. (#360)
- A running plugin now leaves out and names a capability that its SDK does not know, as it does a key, instead of
  refusing its manifest. (#360)

## v0.83.0 - 2026-12-27

### Contract changes

- `sdk/activity@1`: revision 7 → 8, 3 items added
- `sdk/resource@5`: revision 24 → 25, 24 items added

## Notes for plugin authors: v0.83.0

No surface major moved, and nothing has to change in a plugin.

### Actions on what a person chose

A connection action with a `ConnectionOwner` may declare `Accepts`: the person chooses 1 to 64 objects of the owner's,
the plugin's `PlanAction` answers what it would change, the person says yes to that list, and the host writes exactly it.
The planner cannot write. Only a host that announces `FeatureActionPlan` is offered such an action; an older one never
runs it. See [planned actions](docs/resource-v2-api.md). (#357)

### A new plugin's test checks its words

The `entry.test.ts` that `ov plugin new` writes fails on a label or title of more than four words, or a tip of more than
three, and says where (`wordyLabels` of the runtime's testing entry). A plugin that exists can add the same call. (#355)

### A plugin run outside the app says why it ends

With no installed `plugin.yaml`, `NewPlugin` no longer panics with a stack: it says what is missing and where it is
looked for, and ends with status 1. A test that recovered that panic cannot any more. (#355)

### Also

- `ov plugin verify --host`: a folder whose `dist/contract` cannot be looked into is an error, never a pass. (#355)
- A custom `OutputSink` must not remove a source from inside the event of that source's start on the same goroutine:
  the update never returns. Do it from a new goroutine.

## v0.82.0 - 2026-12-27

### Contract changes

- `sdk/manifest@1`: revision 3 → 4, 3 items added

## Notes for plugin authors: v0.82.0

No surface major moved, and nothing has to change in a plugin.

### `ov plugin check` compares with a release of Omniview

- `--app <version|tag>` (repeatable), on `check` and `verify`, answers "does it run in that build?" from the contract in
  its `@omniviewdev/runtime` package, which `ov` gets with `npm pack`. An app older than `min_ide_version` is named
  (`app.too-old`). A build that nothing is known of (not published, no network, a release up to 0.36.0) is never a pass:
  exit status 5. (#348)
- **Changed:** without `--app`, the SDK items that a plugin uses are now compared with the installed runtime where its
  package lists them, so a plugin built with a newer item than that app has gets an error. (#348)

`ov plugin check --source-maps` packs the source maps of your build, for a plugin that publishes its source on purpose,
as `ov plugin pack --source-maps` does. (#352)

- `ov plugin verify --host <folder>` (and `pack`) now works without `--host-sdk` when the folder is an installed
  `@omniviewdev/runtime` package, which holds the app's index and the SDK's: no Go module cache and no connection. A
  folder that does not hold the SDK is never a verdict: exit status 5. (#353)

### `ov plugin check` names the mistakes that say nothing

A wrong type, plugin name, label or action id passed the type check and the build, and the offer never showed. New
rules (#349):

- `types.near`: two types, groups, plugin names or label keys one letter apart.
- `action.unknown`, `action.parameter`: an item with `fill`, against the actions that the backend declares. The backend
  must be built with this SDK to list them; an older binary shows `not compared: actions`.
- `offers.same-label`: two tabs, items, panels or columns at one point with one name, on types that overlap.
- `check.not-run`: a check of a type of a required plugin, which never runs.

### An export may lend further types for less

`exports.connections` takes `grants`, as a requirement does: an operation of one grant never reaches a type of another.
`operations` with `resource_types` may stand beside `grants` and are the first grant. Omniview 0.36.0 lends that first
block only; a preview build with SDK v0.81 refuses a manifest with `grants`, and an app without this manifest revision
refuses a packed plugin that uses them. In Go, `ConnectionExport.Operations` and `ResourceTypes` may be empty: read what
is lent with `Pairs`. (#350)

### Logs

- A log source that an options update disables is now always reported as removed, before the session ends. (#351)

## v0.81.1 - 2026-12-27

### Contract changes

No contract changes.

## Notes for plugin authors: v0.81.1

- A check's condition is tried first, and its bindings are read only when the verdict needs them: an object that the
  condition clears is no longer "not checked" because the login may not read what a binding lists.

## v0.81.0 - 2026-12-27

### Contract changes

- `sdk/resource@5`: revision 23 → 24, 3 items added

## Notes for plugin authors: v0.81.0

No surface major moved, and nothing has to change in a plugin.

### An object that is being deleted says so

- `TypePresentation.LeavingField` (`"leavingField"` in JSON) is where the time is at which an object was asked to go, such
  as `metadata.deletionTimestamp`. While a record has an RFC 3339 time there, Omniview says Deleting for its status, with
  since when, over its conditions and status field. Declare it for a type whose objects stay until something lets them
  go. An older Omniview is not sent it and says the status as before. See [type
  presentation](docs/resource-v2-api.md#type-presentation).

### Ceph records link across plugins

- New core link kinds `ceph.fsid`, `ceph.host`, `ceph.pool` and `ceph.rbd.image`, so that a Ceph plugin and another one,
  such as Proxmox VE, link a storage to its pool and a VM to its disk. An older Omniview is not sent them and loses only
  those links. A plugin that declares a kind of its own with one of these names is now refused. See [link
  keys](docs/resource-v2-api.md#link-keys).

### Manifest and icons

- A `requires.connections` requirement asks at most 1,000 pairs of an operation and a resource type, over all its
  grants.
- An SVG icon whose doctype has an internal subset is refused also where a quoted `>` hid it.

## v0.80.1 - 2026-12-27

### Contract changes

No contract changes.

## Notes for plugin authors: v0.80.1

- The state of a `PENDING` connection (`GetConnectionStatus`) may now say that it waits for a login: a plugin whose first
  start runs a login program sets `WaitsFor` there, so that Omniview can say so while the start still runs. See [say what
  a pending check waits for](docs/connections.md#say-what-a-pending-check-waits-for).

## v0.80.0 - 2026-12-27

### Contract changes

- `sdk/manifest@1`: revision 2 → 3, 3 items added

## Notes for plugin authors: v0.80.0

No surface major moved, and nothing has to change in a plugin.

### `ov plugin check`

- One run says all that is wrong with a plugin, one line each with the file, the line and what to do; `--quick` only reads
  files. See [check a plugin](docs/ov.md#check-a-plugin).

### `ov plugin new --kind resource`

- Writes a plugin with a Go backend: one connection, one type that the app lists, and a page. See [start a
  plugin](docs/ov.md#start-a-plugin).

### Access that differs from type to type: `grants`

- A `requires.connections` entry can hold `grants`, pairs of operations and types, so that asking to update one type no
  longer asks to update all. The two lists stay valid and are one grant. See [share connection
  access](docs/connections.md#share-connection-access).
- **Version gate:** `grants` needs an Omniview built on SDK v0.80.0 or later, and an older one refuses the plugin or
  ignores `grants` (0.36.0 does beside the two lists, and gives all of them), so never write both forms in one entry and
  set `min_ide_version`.
- Of an `optional` requirement, a pair that the owner does not export is now left out and the others are given; before,
  the whole requirement was refused.
- A host reads a requirement with `ConnectionRequirement.Pairs` or `Asks`, not from `Operations` and `ResourceTypes`.

## v0.79.0 - 2026-12-27

### Contract changes

No contract changes.

## Notes for plugin authors: v0.79.0

No surface changed, and nothing has to change in a plugin.

### `ov plugin new`

- `ov plugin new <id>` writes a plugin that is only UI, from `templates/ui`, and installs its packages. See [start a
  plugin](docs/ov.md#start-a-plugin).
- No release holds `ov` files yet, and `go install …@latest` cannot install it: build it from a clone, or hold it as a
  tool of the plugin. See [installing `ov`](docs/ov.md#install).

### `ov plugin verify` says which way a plugin does not fit

- The first line says whether the plugin needs a newer Omniview, is for an older one, or uses something that the host
  does not have, with the surface or item that decides it.
- **For readers of `omniview.verify-report/v1`:** the report has a new member, `fit`. It is optional in the schema, but a
  validator that holds the schema of an earlier release refuses a report that has it. Take the schema of this release.
- A host refuses a plugin on `fit` (`contract.Fit.Refuses`), not on the verdict.

## v0.78.0 - 2026-12-27

### Contract changes

- `sdk/resource@5`: revision 22 → 23, 3 items added

## v0.73.0 - 2026-12-25

### Contract changes

- `sdk/resource@5`: revision 14 → 15, 3 items added

## Notes for plugin authors: v0.73.0

No surface major moved, and nothing has to change in a plugin.

### Types whose delete takes more with it

- Set `ResourceType.DeletesContents` on a type that is a container of separate things that people put there: a namespace,
  a custom resource definition, a database. A host asks a person to type a word before it deletes one.
- Do not set it for the parts that an object made itself, such as the Pods of a Deployment, nor for a type whose delete is
  refused while it is full.
- An older host does not get it. False says that nothing was declared, never that a delete is safe.

## v0.72.1 - 2026-12-25

### Contract changes

No contract changes.

## Notes for plugin authors: v0.72.1

No surface changed, and nothing has to change in a plugin.

### A plugin that sometimes did not load

- A plugin that opens two callback connections at once, for activities and for credentials, could have them crossed. The
  host then answered `Unimplemented`, and the plugin did not load. A host built on this release binds one at a time, so
  plugins built on an older SDK load too.
- A plugin built on this release keeps its callback connections open when they are idle. Opened again, two of them could
  cross as well.

### For hosts

- A lifecycle bind returns only when the connection of the plugin has arrived. Give its context a deadline.

## v0.72.0 - 2026-12-25

### Contract changes

- `sdk/activity@1`: revision 1 → 5, 37 items added
- `sdk/resource@5`: revision 9 → 14, 44 items added

## Notes for plugin authors: v0.72.0

No surface major moved, and nothing has to change in a plugin. An older host gets what it knows; the SDK leaves out the
rest.

### How a run stands

- `ActivityPresentation.Run` says more than one progress bar: its phases, groups with counts, items such as the Pod that
  crashes or the row that was refused, and the end of a log. A reported task and the events of a streaming action can
  carry it. `docs/quickstart.md` has an example that imports a file.
- It is only shown, so a mistake in it never ends the work: a wrong part is left out and counted, and the plugin's log
  names the first mistake.
- The limits are 16 phases, 64 groups, 200 items, 50 lines of log and 64 KB. What failed is kept first. Do not put a
  secret into a reason or a message.

### Forms of actions

- `SchemaProperty.Title` is the label of a field, and `SchemaProperty.Default` what the action uses when the field is not
  sent. The SDK puts the default into the input before it calls the handler.
- `Descriptor.FormState` names a read that gives a form its current values and bounds.

### The system that a connection points at

- `types.Connection.Target` is an opaque name of the system. The same connection with another target is another system:
  the SDK retires its running client, on every host. Leave it empty when it is not known. It holds no secret.

### For hosts

- `Client.Announce` names the features that ask something of the host: `activityRun`, `actionFormHints` and
  `connectionTarget`. The SDK does not announce these for a host that only raises its version, and drops their members
  when they come unasked.

## v0.71.0 - 2026-12-25

### Contract changes

- `sdk/resource@5`: revision 8 → 9, 3 items added

## Notes for plugin authors: v0.71.0

No surface major moved, and nothing has to change in a plugin.

### Conditions without a status

- `ConditionsHint.WithoutStatus` is for a type whose conditions have no `status`, as those of Argo CD's `Application`. Set
  either it or `Status`: neither or both is refused.
- A host that does not announce the feature `conditionsWithoutStatus` gets such a type without its conditions; its
  columns and its status stay.

## v0.70.0 - 2026-12-25

### Contract changes

- `sdk/manifest@1`: revision 1 → 2, 1 item added
- `sdk/signals@1`: revision 5 → 7, 76 items added

## Notes for plugin authors: v0.70.0

No surface major moved, so no installed plugin and host have to move together. Rebuild a plugin on this release to get
what is fixed below: each of the fixes is in the plugin's own process.

### What can break a build

- The generated `signalspb.SignalsPluginClient` and `SignalsPluginServer` have a new method, `FindSources`. A type that
  implements one of them by hand needs it; a server that embeds `UnimplementedSignalsPluginServer` has it.
- `signals.Form`, `Datasource` and `TestResult` have new fields. A linter that asks for every field of a struct asks for
  them.

### A running stream outlives a change of the catalog

- The catalog revision admits a streaming action until its ready event has been sent, and not after it. Before, a catalog
  that changed while the action ran, also by the action itself, ended the stream, and the host recorded an unknown outcome
  for work that succeeded. Before ready, a changed catalog still answers `RESET_REQUIRED`. Finite actions are unchanged.
- `resourcev2.ActionStopRequested(ctx)` is true when the action's context ended because the host asked to stop it. It is
  false for the deadline, a closed connection and a host that went away, so work that must outlive a lost host can go on
  there. It is also false with a host that stops an action by ending the call. See `docs/resource-v2-api.md`.

### The oldest Omniview that a plugin runs on

- `plugin.yaml` takes `min_ide_version: 0.37.0`: three numbers and nothing else. Omniview 0.37 and newer refuse to install
  or start a plugin that needs a newer one. Omniview 0.36 and older ignore the key.
- **A plugin with a backend that names it must be built on this release or later.** The SDK of a plugin built on v0.69.0
  or earlier ends the process at a key that it does not know. `ov plugin pack` refuses such a package, and `ov plugin verify`
  fails it (`K009`).
- From this release on, a plugin's process leaves out a key of `plugin.yaml` that it does not know and names it in its log.
  A misspelled key no longer stops the plugin at start: `ov plugin pack` and the host still refuse it.

### Data sources

- A `signals.Form` can list products (`Types`), each with its fields, help, example, slots and icon, and a `Datasource` says
  which one it is of (`Type`). A form without types works as before.
- `signals.TestResult` can say which steps passed (`Checks`), show one number of the source (`Sample`) and offer values for a
  field (`Choices`).
- A step may say why it came out as it did: `TestCheck.Reason`, one of twelve (`signals.CheckReasons()`), such as
  `ReasonCertificateExpired` or `ReasonTooSlow`. The host writes the sentence. Say one only where the step and the issue do
  not already say it. For a test that sent no sign-in, answer the issue `unauthorized` with a `signedIn` step, and the SDK
  says `ReasonSignInWanted`. A host that does not know a reason shows the step without it.
- `signals.SourceFinder` is a new optional interface: what a connection already holds that looks like a data source.
- Leave `TriesSignIn` false: only a built-in of the host can use it.
- All of it is additive on the wire. An older host shows one form with every field, and needs no `min_ide_version`. See
  `docs/data-sources.md`.

## v0.69.0 - 2026-12-23

### Contract changes

No contract changes.

## Notes for plugin authors: v0.69.0

No surface major or revision moved: a plugin built on this release needs no newer host than one built on v0.68.0, and
nothing that built stops building.

### For hosts: what the params of a fix read

`eval.FixCall.Reads` (and `Program.FixReads(id)`) is `ParamReads{Known, Body [][]string, Facts, Bindings}`: the union
over the fix's params and rollback params. A host must refuse a fix whose param reads a secret-looking body field, also
when no evidence holds it: a param's value alone does not say where it came from.

- A body path means that value **and everything under it**; `*` is any element or member. So a host checks the segments
  and, with the body it holds, the names under the path.
- Reads are followed through `evidence.x`, the `each` variable and comprehension variables. Anything that uses a value
  without selecting a member of it reads it whole.
- A computed key into the body (`self.body.data[x]`) is told as `*`: any member. A fix without params is known to read
  nothing. How many elements a collection has is not told.
- `Known` is false for a name that the walk does not know, a computed key into something else that can hold body fields,
  an empty key or one with a NUL, more than 32 paths or a depth over 16. A host then holds the fix to read anything.
- From the syntax, at compile time: nothing is added to an evaluation.
- A binding's value is another object: the host decides from `Bindings` whether it accepts it.

A pack author writes nothing; a fix whose reads are not known gets an author-only issue.

### Fixed

- `ov plugin`: a file that is refused (`K010`) is told with the rule it breaks, in fixed words that quote nothing from
  the file, and no longer only "does not match its format".
- `typeselect/testdata/cases.json`, which other readers of the grammar are held to, has more rows. The Go behaviour is
  unchanged.

## v0.68.0 - 2026-12-23

### Contract changes

- `sdk/manifest@1`: revision 0 → 1, 1 item added
- `sdk/resource@5`: revision 7 → 8, 3 items added

## Notes for plugin authors: v0.68.0

No surface major moved, so no installed plugin and host have to move together.

### A plugin that uses `*` or `optional` needs a minimum host version

A host built on SDK v0.67.0 or earlier **refuses the whole plugin** whose `plugin.yaml` holds `*` or `optional`. Publish
such a release with a minimum host version, and say so to people who install it by hand. See `docs/connections.md`.

- An export may hold `*`: every type, for `catalog`, `get` and `enumerate`, never for `update`. A host lends it only when
  it says in code (`config.LendEveryType()`) that it holds back sensitive types, types hidden from agents and write-only
  values. No host does so yet: until one does, `*` lends nothing, and a requirement that needs it is refused.
- A requirement with `optional: true` is one the plugin runs without. A host that does not act on it yet still does not
  start the plugin without its owner.

### What can break a build

- `config.GrantConnections` takes `...config.GrantOption`: a call still builds, a use of the function as a value does not.

### New for authors

- `pkg/typeselect`: the one grammar of selectors of resource types, which checks, signals and visual rules now read.
- `Catalog.Unread`: the types that a provider could not read, so that a type missing from its list is not taken to be gone.
  Only a host that announces `catalogUnread` is sent it.

### Fixed

- An expected revision over the limit is answered `RESOURCE_LIMIT`.
- `ov plugin`: a program that ran and failed exits as a tool failure (5). A description that the reader would refuse is
  not written, and an archive whose writing fails at its end is not left behind.

## v0.67.0 - 2026-12-23

### Contract changes

- `sdk/resource@5`: revision 6 → 7, 4 items added

## Notes for plugin authors: v0.67.0

No surface major moved, so no installed plugin and host have to move together, and nothing that built stops building.

- `signals.Denied`: return it when the backend refuses a read to this credential (an HTTP 401 or 403), so that a person is
  told that access was denied. A gRPC `PermissionDenied` is now read as denied where it was read as an internal failure.
- `types.Connection.FormerIDs` with `Config.ConnectionFormerIDs`: list every id a connection ever had when a plugin changes
  how it makes ids, so that a host keeps what a person set for it, such as a block. Read `docs/connections.md` before
  setting it: one missed id can turn a blocked connection into an allowed one. Only a host that announces
  `connectionFormerIds` is sent them.
- A CEL check over a deep object, such as a condition on every container of a Pod, is no longer refused for memory: a value
  is counted to 64 levels and not 5.

## v0.66.0 - 2026-12-23

### Contract changes

- `sdk/resource@5`: revision 4 → 6, 10 items added

## Notes for plugin authors: v0.66.0

No surface major moved, so no installed plugin and host have to move together. The new traits are announced before they
are stated: a plugin that uses them requires no newer revision, and a host that predates them is not sent them.

### What can break a build

- `activity.Presentation` is gone: use `resourcev2.ActivityPresentation`, the type it was an alias of. The JSON is the
  same.

### New for authors

- `ov plugin pack`, `ov plugin verify` and `ov plugin describe`: pack a plugin with `contract.json`, which says what it
  uses, and check an archive without running it. See `docs/ov.md`.
- Previewed revisions: set `Preview.Revision` in `PreviewAction` and declare `Registration.PinsRevision`, and an approved
  run writes nothing when the object has moved. See `docs/resource-v2-api.md`.
- `types.Connection.SignIn`: how the configuration of a connection says it signs in. It holds no secret, and only a host
  that announces `connectionSignIn` is sent it.
- `pkg/check/eval` binds the params of a check's fix from the evaluation that judged its part.

## v0.65.0 - 2026-12-23

### Contract changes

- `sdk/resource@5`: revision 3 → 4, 3 items added
- `sdk/signals@1`: revision 3 → 5, 21 items added

## Notes for plugin authors: v0.65.0

No surface major moved, so no installed plugin and host have to move together. `docs/plugins/MIGRATING.md` has a row for
each change that asks something of an author.

### What can break a build or a test

- `pkg/diagnostics` serves schema 2 only: `LegacySchemaVersion`, `LegacyMaxMetrics`, `SchemaFor` and `Options.Schema` are
  gone. A host that asks for schema 1 (Omniview up to v0.36.0) loses the diagnostics read and nothing else.
- `signalstest` needs `Fixtures.Events` for a provider whose catalog says that an events signal streams.
- The SDK's signals server and `signalstest` refuse a catalog with a recipe that is not of a series or a numeric signal,
  or whose `ID` and `Unit` are not its descriptor's.

### New for authors

- `ResourceType.AgentValues`: whether AI agents may read the values of a type, apart from what history records. Say
  nothing and a host follows `History.Sensitive`, as before. A host is sent it only when it announces `agentValues`.
- Signals evaluators: `Catalog.Evaluators`, `QueryRequest.Datasource` and `Recipe.Unit`, and the dimensions and options
  of a logs signal. `pkg/signals/promql/recipe` fills a PromQL recipe for the subjects of a query.
- `pkg/check/eval`: `Check.Reads` says what a check reads.
- `pkg/contract`: the model that a writer of plugin facts fills.

## v0.64.0 - 2026-12-22

### Contract changes

No contract changes.

## Notes for plugin authors: v0.64.0

A plugin whose catalog changes while the app runs must call `Controller.CatalogChanged()`.

## v0.63.0 - 2026-12-22

### Contract changes

- `sdk/resource@5`: revision 2 → 3, 7 items added

## Notes for plugin authors: v0.63.0

The 7 items are `TypePresentation.StatusConditions`, its message and its feature. No surface major moved, the Go API
changes since v0.62.0 are additions, and the SDK's `go.mod` did not change.

Nothing an installed plugin sends or receives changes unless it declares the new member and the host announces the
`statusConditions` feature. A host that does not announce it gets the rest of the type presentation and takes the status
word from `StatusField`.

### New for authors

- `resourcev2.TypePresentation.StatusConditions`: the status word from a named condition of a record, at most 4. It needs
  `ConditionsField`; `ValidateProviderCatalog` refuses a declaration without it.
- `pkg/check/eval`: the evaluator of checks, one for a host and for a test harness.
- `pkg/check/checktest`: runs your check pack against its fixtures with that evaluator, in one call:
  `checktest.Run(t, packs, ".")`.
- `templates/checks`: a sample check pack, with fixtures and tests, to start from.
- `pkg/visuals`: the rule language, graph hints and validator of visual packs. `visuals.ValidateDeclared(meta, read)`
  checks every pack that your manifest declares.

### Before you test checks

Go does not inherit a dependency's `replace` line, so a plugin that evaluates checks adds the SDK's to its own `go.mod`.
`checktest.Run` refuses to run without it:

```
replace cel.dev/cel-go => github.com/omniviewdev/cel-go v0.33.2-0.20261028172556-d7bb038d8c7b
```

## v0.62.0 - 2026-12-22

### Contract changes

No contract changes.

## v0.61.0 - 2026-12-22

### Contract changes

- `sdk/signals@1`: revision 2 → 3, 1 item added
