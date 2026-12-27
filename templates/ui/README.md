# Template UI

A plugin for [Omniview](https://github.com/omniviewdev/omniview) that is only UI: one page that lists the plugin's own notes, and a **Note** tab on each Kubernetes Deployment. It has no backend. Copy this folder, rename it, change it, and replace this file with your own: it goes into the archive you publish.

```sh
git clone --depth 1 https://github.com/omniviewdev/plugin-sdk
cp -R plugin-sdk/templates/ui my-plugin
cd my-plugin/ui
pnpm install
pnpm test
pnpm run build
```

## What you need

- **Node** 22.12 or newer (`^22.12.0 || ^24.0.0 || >=26.0.0`). `pnpm install` stops on an older one and says so.
- **pnpm** (`npm install -g pnpm`). It takes the version that `ui/package.json` names.
- **Omniview with the new interface.** Today that is a build of the `feature-ui-next` channel. A stable release up to 0.36 does not draw these pages.

The three `@omniviewdev/*` packages are pinned to a **nightly** version, because no stable release of them holds what this template uses. They are released together: move all three to one version.

## Rename it

| What | Where |
| --- | --- |
| The id, `template-ui`: lower-case letters, digits and hyphens | `id` in `plugin.yaml`, `definePlugin({ id })` in `ui/src/extension.ts`, `name` in `ui/package.json` |
| The name, `Template UI` | `name` in `plugin.yaml`; in `ui/src/entry.ts`: `plugin.name`, `sidebar.label` and `sidebar.title` |

`pnpm test` fails if the id in `extension.ts` is not the one in `plugin.yaml`.

## What is where

| File | What it holds |
| --- | --- |
| `ui/src/notes.ts` | The plugin's own type and its data |
| `ui/src/entry.ts` | The rail entry, the sidebar and the pages |
| `ui/src/page.tsx` | The page |
| `ui/src/extension.ts` | What the plugin adds to other plugins' pages: the tab |
| `ui/src/views.tsx` | What draws the tab: an export named as its offer is |

The tab needs the Kubernetes plugin; without it, the page works as before.

## Run it in Omniview

In the desktop app, with `node` and `pnpm` on its `PATH` and after `pnpm install`:

1. Open the **Plugins** page.
2. Choose **Add a plugin** (the `+` button), then **Link a development folder…**.
3. Pick the folder that holds `plugin.yaml`, not `ui/`.
4. Confirm with **Link folder**.

Omniview runs `pnpm run dev` in `ui/`, and an edit shows without a reload.

## Pack it

`ov` is the plugin author's tool. It has no download yet, and `go install …@latest` cannot install it, so build it from the clone. This needs [Go](https://go.dev/dl/), and `$(go env GOPATH)/bin` (or `GOBIN`, if you set it) on your `PATH`. From the folder that holds both `plugin-sdk` and `my-plugin`:

```sh
(cd plugin-sdk && GOWORK=off go install ./cmd/ov)  # puts ov in "$(go env GOPATH)/bin"
cd my-plugin
(cd ui && pnpm run build)
ov plugin pack --version 0.1.0            # writes dist/<id>.tar.gz
ov plugin verify dist/*.tar.gz
```

`verify` ends with `verdict: unverified`, and that is normal: it was given no host to compare the plugin with. A broken archive says `fail`.

[The `ov` command](https://github.com/omniviewdev/plugin-sdk/blob/main/docs/ov.md) says what an archive holds, and the [plugin author guides](https://github.com/omniviewdev/plugin-sdk/blob/main/docs/README.md) go on from here, for example to a backend in Go.
