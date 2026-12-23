# Changelog

The contract changes of each release of the SDK, from the snapshots of its surfaces (pkg/contract/snapshots).
Written by hack/release.sh; do not edit a section by hand.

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
