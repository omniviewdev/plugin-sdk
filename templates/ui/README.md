# Template UI

The plugin that `ov plugin new` writes: a plugin for [Omniview](https://github.com/omniviewdev/omniview) that is only UI, with one page that lists the plugin's own notes and a **Note** tab on each Kubernetes Deployment. It has no backend.

```sh
ov plugin new release-notes
cd release-notes/ui
pnpm test
pnpm run build
cd ..
```

Your plugin gets these files under your id and name, and a short README of its own. [Start a plugin](../../docs/ov.md#start-a-plugin) says what the command takes.

## What you need

- **Node** 22.12 or newer (`^22.12.0 || ^24.0.0 || >=26.0.0`). `pnpm install` stops on an older one and says so.
- **pnpm** (`npm install -g pnpm`). It takes the version that `ui/package.json` names.
- **`ov`**, the author tool: [Get `ov`](#get-ov).
- **Omniview with the new interface.** Today that is a build of the `feature-ui-next` channel. A stable release up to 0.36 does not draw these pages.

The three `@omniviewdev/*` packages are pinned to a **nightly** version, because no stable release of them holds what this template uses. They are released together: move all three to one version.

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

In the desktop app, with `node` and `pnpm` on its `PATH`:

1. Open the **Plugins** page.
2. Choose **Add a plugin** (the `+` button), then **Link a development folder…**.
3. Pick the folder that holds `plugin.yaml`, not `ui/`.
4. Confirm with **Link folder**.

Omniview runs `pnpm run dev` in `ui/`, and an edit shows without a reload.

## Check it

```sh
ov plugin check
```

In the plugin's folder, it says all that is wrong in one run, with file and line: the manifest, the typecheck, the tests, the build, the archive, the fit with the app build of your installed runtime, and what publishing needs. [Check a plugin](../../docs/ov.md#check-a-plugin) says more.

## Pack it

```sh
(cd ui && pnpm run build)
ov plugin pack --version 0.1.0            # writes dist/<id>.tar.gz
ov plugin verify dist/*.tar.gz
```

`verify` ends with `verdict: unverified`, and that is normal: it was given no host to compare the plugin with. An archive that breaks a rule, or is not a whole one, ends `verify` with status 1, and one that cannot be opened with 5; both say why.

[The `ov` command](../../docs/ov.md) says what an archive holds, and the [plugin author guides](../../docs/README.md) go on from here, for example to a backend in Go.

## Get `ov`

`ov` is the plugin author's tool. It has no download yet; [build it](../../docs/ov.md#install) from a clone of the SDK.
