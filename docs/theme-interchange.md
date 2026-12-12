# Import and export theme colors

The `ov-theme` and `omniview-dev theme` commands use the same offline converters. Export, VS Code import, and DTCG import with `--base` need Node.js on `PATH` to use the bundled kit compiler. They do not fetch themes or compiler assets. Use `--out <file>` to create a file instead of writing JSON to stdout. An existing file is never overwritten. Import reports go to stderr.

## Design Tokens (DTCG 2025.10)

```sh
ov-theme export --format dtcg --out void.tokens.json void
ov-theme import --format dtcg --out void.theme.json void.tokens.json
ov-theme lint void.theme.json
```

Export accepts a built-in ID, a family file, or a theme plugin folder. A family file or folder must pass strict lint. Use `--variant <id>` when the input contains more than one variant. Use `--variant <family>/<variant>` when variant IDs repeat across families. Only colors are exchanged: plugin-defined roles, syntax styles, shape and material presets are not exported.

The converter uses the [DTCG 2025.10 format](https://www.designtokens.org/TR/2025.10/format/) and [color module](https://www.designtokens.org/TR/2025.10/color/). It reads canonical [Omniview role names](theme-roles.md) directly under the `color` group. `$type` can be set on a token or inherited from a group. Whole-color references can use `{palette.name}` or a local `$ref` such as `#/palette/name/$value`. Group inheritance, component references and external references are not supported. Unsupported references used by an Omniview role fail conversion. Other entries in the `color` group are reported as unmapped.

```json
{
  "color": {
    "$type": "color",
    "hover-row": {
      "$value": {
        "colorSpace": "srgb",
        "components": [1, 1, 1],
        "alpha": 0.06274509803921569,
        "hex": "#FFFFFF"
      }
    }
  }
}
```

Only numeric sRGB components and alpha in `[0, 1]` are supported. The importer rounds to the nearest 8-bit channel, including alpha. The six-digit `hex` fallback does not override components or alpha. Export and re-import preserve every built-in channel exactly, including transparent overlays. Colors in other spaces and `none` components are not guessed from fallbacks.

Export includes `dev.omniview.theme` metadata under `$extensions` to carry identity, scheme and contrast mode. Pass `--base <builtin-id>` if the input lacks scheme metadata or if a partial palette needs to inherit missing roles. Override the family ID with `--id <id>`.

DTCG import checks the family schema without changing any imported color. Run `ov-theme lint` to check for missing roles and contrast errors before packaging. A lossless copy of any shipped built-in meets the same required contrast thresholds as a plugin; editing its colors may introduce new failures.

## VS Code

```sh
ov-theme import --format vscode --out aurora.theme.json aurora-color-theme.json
ov-theme lint aurora.theme.json
```

The importer accepts JSONC, including comments, trailing commas and a UTF-8 BOM. It reads [VS Code workbench color IDs](https://code.visualstudio.com/api/references/theme-color) from `colors`. Supported literals are `#RGB`, `#RGBA`, `#RRGGBB` and `#RRGGBBAA`. The importer expands short hex without changing any channel.

If the file has no `type`, specify `--base void`, `--base light`, `--base high-contrast-dark` or `--base high-contrast-light` based on the source extension's declared appearance. A declared type and an explicit base must agree. A high-contrast input keeps the high-contrast lint policy.

The converter tests mapped colors together using Omniview's strict compiler. If that fails, it tries smaller batches in color ID order. It keeps only colors that pass together in the final palette. It never rewrites a rejected source color or lowers a threshold.

The report names every unmapped color, TextMate rule, semantic token selector and other unsupported setting by JSON Pointer. An include or an external token file is listed but not opened. Supply a standalone theme to import colors from those files. Rejected mappings list the candidate role, hex and strict lint rule. Unmapped or rejected roles inherit the built-in palette. If no source color can be kept, import fails without writing a family.

### Workbench mapping

| VS Code color ID | Omniview role |
| --- | --- |
| `titleBar.activeBackground` | `bg-window` |
| `sideBar.background` | `bg-island` |
| `editor.background` | `bg-editor` |
| `input.background` | `bg-inline` |
| `menu.background` | `bg-popup` |
| `editorHoverWidget.background` | `bg-feedback` |
| `foreground` | `fg` |
| `descriptionForeground` | `fg-muted` |
| `disabledForeground` | `fg-disabled` |
| `editor.foreground` | `fg-editor` |
| `button.foreground` | `fg-over-accent` |
| `icon.foreground` | `icon` |
| `panel.border` | `border-subtle` |
| `menu.border` | `border-popup` |
| `input.border` | `border-control` |
| `button.background` | `accent` |
| `textLink.foreground` | `link` |
| `focusBorder` | `focus-ring` |
| `list.activeSelectionBackground` | `selection-active` |
| `list.inactiveSelectionBackground` | `selection-inactive` |
| `list.hoverBackground` | `hover-row` |
| `tab.activeBackground` | `tab-bg` |
| `tab.activeBorder` | `tab-border` |
| `tab.inactiveBackground` | `tab-inactive-bg` |
| `errorForeground` | `error-fg` |
| `inputValidation.infoBackground` | `info-bg` |
| `inputValidation.infoBorder` | `info-border` |
| `inputValidation.warningBackground` | `warning-bg` |
| `inputValidation.warningBorder` | `warning-border` |
| `inputValidation.errorBackground` | `error-bg` |
| `inputValidation.errorBorder` | `error-border` |
| `diffEditor.insertedTextBackground` | `diff-added-bg` |
| `diffEditor.removedTextBackground` | `diff-removed-bg` |
| `terminal.background` | `terminal-bg` |
| `terminal.foreground` | `terminal-fg` |
| `terminalCursor.foreground` | `terminal-cursor` |
| `terminalCursor.background` | `terminal-cursor-accent` |
| `terminal.selectionBackground` | `terminal-selection` |
| `terminal.inactiveSelectionBackground` | `terminal-selection-inactive` |
| `terminal.ansiBlack` | `ansi-black` |
| `terminal.ansiRed` | `ansi-red` |
| `terminal.ansiGreen` | `ansi-green` |
| `terminal.ansiYellow` | `ansi-yellow` |
| `terminal.ansiBlue` | `ansi-blue` |
| `terminal.ansiMagenta` | `ansi-magenta` |
| `terminal.ansiCyan` | `ansi-cyan` |
| `terminal.ansiWhite` | `ansi-white` |
| `terminal.ansiBrightBlack` | `ansi-bright-black` |
| `terminal.ansiBrightRed` | `ansi-bright-red` |
| `terminal.ansiBrightGreen` | `ansi-bright-green` |
| `terminal.ansiBrightYellow` | `ansi-bright-yellow` |
| `terminal.ansiBrightBlue` | `ansi-bright-blue` |
| `terminal.ansiBrightMagenta` | `ansi-bright-magenta` |
| `terminal.ansiBrightCyan` | `ansi-bright-cyan` |
| `terminal.ansiBrightWhite` | `ansi-bright-white` |

### Fixture attribution

The [test fixtures](../pkg/theme/cli/testdata/vscode) are built-in themes from Microsoft's open-source VS Code 1.96.4, commit `cd4ee3b1c348a13bafd8f9ad8060705f6d4b9cba`:

- [Monokai](https://github.com/microsoft/vscode/blob/cd4ee3b1c348a13bafd8f9ad8060705f6d4b9cba/extensions/theme-monokai/themes/monokai-color-theme.json), based on the original Monokai palette by Wimer Hazenberg.
- [Solarized Light](https://github.com/microsoft/vscode/blob/cd4ee3b1c348a13bafd8f9ad8060705f6d4b9cba/extensions/theme-solarized-light/themes/solarized-light-color-theme.json), based on [Solarized](https://github.com/altercation/solarized) by Ethan Schoonover.

The fixture directory includes the [MIT license and notices](../pkg/theme/cli/testdata/vscode/LICENSE.vscode), including the Colorsublime notice identified by the upstream components' manifests. Keep the source theme's license and attribution if you distribute a conversion.
