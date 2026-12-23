# Changelog

The contract changes of each release of the SDK, from the snapshots of its surfaces (pkg/contract/snapshots).
Written by hack/release.sh; do not edit a section by hand.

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
