# Author an Omniview theme plugin

A theme plugin can recolor the window, editor, terminal, charts, and other Omniview surfaces. A theme-only plugin ships `plugin.yaml` and one or more JSON family files. Omniview loads these files without starting a plugin backend or loading a plugin JavaScript bundle. The plugin needs no custom CSS or network assets.

## Quickstart

Download `ov-theme` from the [SDK v0.38.0 release](https://github.com/omniviewdev/plugin-sdk/releases/tag/v0.38.0). Pick `ov-theme_0.38.0_<goos>_<goarch>.tar.gz` for macOS (`darwin`) or Linux (`linux`), or `ov-theme_0.38.0_windows_<goarch>.zip` for Windows. Use `amd64` for x86-64 or `arm64` for ARM64, including Apple silicon. Verify the archive against `SHA256SUMS`, extract it, and put `ov-theme` (or `ov-theme.exe`) on `PATH`.

To install from source, run this in the SDK checkout with the Go version in [`go.mod`](../go.mod), then put Go's binary install directory on `PATH`:

```sh
GOWORK=off go install ./cmd/ov-theme
```

Put Node.js on `PATH` for author commands that compile themes: `new`, `lint`, `report`, `pack`, `preview`, `export`, VS Code import, and DTCG import with `--base`. The standalone CLI includes the compiler and does not require Omniview or a host source checkout. Only preview rendering needs Chromium or Chrome. Installing and using a finished theme in Omniview does not require Node.js or Chromium.

Development and `feature-ui-next` builds also provide `omniview-dev theme <command>`. Stable and nightly packaged builds of `omniview-dev` do not provide these commands.

In the directory where you want to create your plugin, scaffold a family and run strict lint:

```sh
ov-theme new my-theme --variants dark,light,hc-dark,hc-light
ov-theme lint my-theme
ov-theme report my-theme
```

Edit `my-theme/themes/my-theme.theme.json`. Read the [role reference](theme-roles.md) to find the paint you want to change. To reuse a color across roles, put a hex value in the family `palette`, then reference it as `{palette.key}` in the variant's `colors`. Run lint again after changing a palette value or override. Replace the placeholder `LICENSE` and set `license` in `plugin.yaml` before distributing your plugin.

Start from one built-in with `ov-theme new my-theme --from void` or `--from light`. To turn a linted family file into a plugin, use `ov-theme new my-theme --from colors.theme.json`. Matching scheme and contrast slots keep the source colors and shared palette references. Other slots start from the corresponding built-in; use `--variants` to choose a subset.

Build a local archive. The command writes `my-theme.tar.gz` in the current directory; use `--out` to change the path.

```sh
ov-theme pack my-theme
```

In the Omniview desktop app with theme pack support, open **Plugins → Add a plugin → Install from file…**. Select the archive and confirm the install. Then open **Settings → Appearance** and choose the theme under **Installed**. If you use **Follow System**, select a variant in both the dark and light pickers.

To install into a running development workspace instead, use:

```sh
omniview-dev plugin install-archive --workspace /path/to/workspace --path "$PWD/my-theme.tar.gz" --wait
```

## Pick a starting point

Both examples are theme-only plugin folders. Copy a folder, give the plugin and family your own IDs and names, and edit the colors. If you rename a family file, also change its path in `plugin.yaml`.

| Example | What it shows |
| --- | --- |
| [Icebound](../examples/themes/minimal) | One dark variant with a named palette and exactly ten role overrides. It inherits the remaining paint from `builtin:void`. |
| [Windward](../examples/themes/complete) | Four self-contained variants with all roles set: dark, light, high-contrast dark, and high-contrast light. No variant depends on an inherited palette. |

Icebound sets `fg-secondary` and `border-control` to bring its inherited palette into contrast compliance. Its other eight overrides reuse colors across editor syntax roles.

Lint and package both examples from the SDK checkout root:

```sh
ov-theme lint examples/themes/minimal
ov-theme pack examples/themes/minimal
ov-theme lint examples/themes/complete
ov-theme pack examples/themes/complete
```

## Define and validate a family

Declare the `themes` capability and list the family paths under `themes.families` in `plugin.yaml`. Use flat `themes/<name>.theme.json` paths. A family groups variants of one design; it uses `schema: "omniview.theme/v1"` and `contract: 3` for new themes.

- `scheme` is `dark` or `light`. Set `contrast: "high"` for a high-contrast variant.
- `extends` lets a variant inherit a built-in (`builtin:void`) or a sibling (`variant:dark`). The base must have the same scheme. Without `extends`, set every role that has no listed default, including derived roles.
- Use six- or eight-digit sRGB hex literals such as `#315C91` and `#315C9180`, or references to those literals in your family palette. Use the role names as written in the reference, without the CSS prefix.
- Use `syntaxStyle` for optional editor text styles and `presets.shape` for a named shape preset. Set `material: "opaque-only"` when a variant should not use translucent surfaces.
- Set `shadow-color` to change the ink of tooltip and popup shadows. Leave it out to use the inherited color or black. The kit controls shadow geometry.

See the [family schema guide](../schema/theme/README.md) for the schema, format limits, and optional plugin-owned roles.

`ov-theme lint [path]` accepts a theme-only plugin folder or a single family file; it defaults to the current directory. Lint the folder before sharing it so the command checks the manifest and every declared family using the same rules as `pack`. To lint a theme in a mixed plugin, pass the family file. Both commands ignore unlisted files; `pack` writes `plugin.yaml`, the declared families, and optional `README.md` and `LICENSE` files.

Lint resolves inheritance and checks accessibility on the resulting palettes. It reports errors and warnings with the file, variant, role, and rule when applicable. Lint exits with code `1` on validation errors; warnings do not fail lint. Add `--json` in CI for the [structured diagnostics](../schema/theme/lint/v1.json). Use `ov-theme report [path]` to see which values you set, inherit, or derive.

## Preview or convert a theme

Preview validates your theme with Node.js, then uses a local Chromium or Chrome installation to render PNGs. It does not download a browser or fetch assets. The CLI looks in common installation locations; set `--browser /path/to/chromium` if needed. Run this from the plugin's parent directory to write `previews/<family>_<variant>.png` for each variant:

```sh
ov-theme preview my-theme --out previews
```

Run `ov-theme preview --licenses` to read the bundled browser asset notices.

Keep these PNGs for your own previews and CI. The marketplace renders the same gallery from the archive's validated colors, so authors do not need to upload screenshots.

To start from a VS Code color theme or move palettes through Design Tokens (DTCG) files, see [theme import and export](theme-interchange.md). Lint the resulting folder before linking it.

## Live editing

Use a linked development folder to see edits without repacking. In a [development workspace](https://github.com/omniviewdev/omniview/blob/main/docs/development-workspaces.md), register and select the theme plugin's source first. Use the path of that selected checkout, not the original scaffold directory. If the same plugin is installed from an archive in this workspace, uninstall it before linking the checkout.

```sh
WORKSPACE=/path/to/workspace
THEME_SOURCE=/path/to/workspace/my-theme
omniview-dev plugin dev link --workspace "$WORKSPACE" --path "$THEME_SOURCE" --wait
```

Keep the workspace running and edit the linked family's JSON. Omniview reloads valid edits without a plugin build. Unlink when you finish:

```sh
omniview-dev plugin dev unlink my-theme --workspace "$WORKSPACE" --wait
```

## Refresh the role reference

The Omniview kit owns the role names, groups, derivations, descriptions, and example consumers. Do not edit [`theme-roles.md`](theme-roles.md) by hand. From the Omniview host checkout root, use its supported Node.js version and point the generator at your SDK checkout:

```sh
SDK_CHECKOUT=/path/to/plugin-sdk
node packages/kit/scripts/generateThemeRoleReference.ts "$SDK_CHECKOUT"
node packages/kit/scripts/generateThemeRoleReference.ts "$SDK_CHECKOUT" --check
```

`--check` compares the SDK page with the host source and exits nonzero if it is missing or stale. Check in the regenerated SDK page with a role change. Authoring, linting, and the examples do not require a host source checkout.
