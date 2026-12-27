# Authoring decisions

Dec 14, 2026. The thirteen open questions of the agent-written plugins plan, with the answer each has today.

This page lives in plugin-sdk, in `docs/plugins/`, because the plan puts every new authoring page there, beside the templates ("Phased plan": "All new authoring pages (`docs/plugins/`) live in plugin-sdk"). Its cross-plan table makes W0 the owner of `docs/plugins/BASELINE.md` and `docs/plugins/decisions.md`, and omniview's `docs/` gets no `docs/plugins/` pages. The measured starting point is [BASELINE.md](BASELINE.md).

## How to read the status

| Status | Meaning |
| --- | --- |
| Decided | Joshua decided it on Dec 14. |
| Settled | Another plan settled it, and this plan follows. |
| Proposed | The plan's suggested answer. Joshua has not overruled it, so work uses it; it is still his call. Say so in the pull request. |

## Answers

| # | Question | Status | Answer | Blocks |
| --- | --- | --- | --- | --- |
| 1 | Relicense the runtime and the vite plugin now, so the UI kit can go on npm? | Decided | **Yes: Apache-2.0** for `@omniviewdev/runtime` and `@omniviewdev/vite-plugin`. This lets placements U0 publish `@omniviewdev/kit`. Without the kit on npm no plugin outside the omniview checkout can build a UI, so agent-written UI plugins cannot exist. | No |
| 2 | Where do author commands live: `ov` in the SDK, or `omniview-dev`? | Decided | **`ov` in the SDK.** It carries its templates and needs no host checkout. `omniview-dev` stays the contributor and development-instance tool. Linking decision D6 takes this answer. | No |
| 3 | Templates in the SDK repository, or a separate template repository? | Proposed | **The SDK repository, embedded in `ov`.** One release and no lag; the SDK's existing test job builds and tests the templates' Go code against every SDK change. | W4 |
| 4 | Who publishes the resource test harness: this plan or the compatibility plan? | Settled | **This plan**, as `pkg/resource/resourcetest`, because it is a test kit like `checktest`. The compatibility plan agrees, and its tier 3 runs it. | No |
| 5 | Keep `sdk_protocol_version` in `plugin.yaml` as an override of the compiled protocol version, or drop it? | Settled | **Drop it**, in compatibility K1. The compiled version is the truth; a manifest value can only make a plugin claim a protocol its code was not built for. | No |
| 6 | May any agent link a folder (`dev_link`)? | Proposed | **Not in this plan.** The permissions plan keeps linking confirmed by a person, with a review that names the folder (Z3, Z8). How much friction the development loop takes is permissions question 15. | No |
| 7 | Generate a `CLAUDE.md` beside `AGENTS.md`? | Proposed | **No.** One file. A person can point an agent that wants `CLAUDE.md` at `AGENTS.md`. Revisit if evals show a gap. | No |
| 8 | Include the publish workflow in a generated plugin by default? | Proposed | **Yes**, running only on a tag the author pushes, so nothing publishes by accident. | No |
| 9 | Default Go module path for `ov plugin new`? | Proposed | `--module` when given; else a parent `go.mod` or the git remote; else `omniview.local/<id>`, which builds and is never a public path. `ov plugin check` notes it before a pack for publishing. | No |
| 10 | Install the four skills into a person's own agent setup by default? | Proposed | **Offer it** through agent context AC7's `install.mjs`, off by default. The copy inside each generated plugin is the main path. | No |
| 11 | While the SDK replaces grpc with the omniviewdev fork, `go install .../cmd/ov@<version>` fails. How do authors get `ov`? | Proposed | **`ov` is a module of its own, `cmd/ov/go.mod`, without replace directives**, so that `go install` takes it: it uses nothing that needs the fork. Prebuilt binaries with checksums stay for people without Go. | W4 |
| 12 | Change the registry index record (still `theme:`, missing newer keys) now, with every reader in one change? | Proposed | **Yes.** Build the record from the SDK type and rename `theme` to `accent` together with the host, omniview-cli and registry-cli readers, with no second field. | W4 |
| 13 | Should W2's rename reach every host identifier that says Marketplace, not only the files and the plugins page key? | Decided | **Yes**, in the same pull request, so no file keeps the old word: `InstallMarketplaceRelease`, `MarketplaceRelease`, `AuthorizePrivateMarketplace`, `GetMarketplaceReleaseHistory`, the `GetMarketplaceTheme*` methods and their audit gate policy rows, and `registry.ErrMarketplaceChanged` (a host identifier in `backend/pkg/plugin/registry/registry.go`, not part of the registry module). About 40 host names in all: types, Wails methods, audit gate rows, errors, events, file names and test names, with no alias. | No |

## What follows from the answers

- **Question 1** is done: the two packages are Apache-2.0 and the kit is on npm. `templates/ui` installs the three from npm.
- **Questions 3, 11 and 12** are the three that still block a phase (W4). They are the plan's proposed answers; W4 builds on them unless Joshua overrules one.
- **Question 5** removes the `sdk_protocol_version` manifest key; templates must not copy it while it exists, and the migration note tells authors it is gone.
- **Question 13** is a rename with no alias. Old `ui/` uses the word only in its own labels, not in these bindings, and stays as it is.
