# Theme family authoring schema

Start with the [theme authoring quickstart](../../docs/themes.md#quickstart) and [color role reference](../../docs/theme-roles.md).

`v1.json` checks the structure of a `*.theme.json` file. A family can point its editor at the schema with `$schema`:

```json
{
  "$schema": "https://omniview.dev/schema/theme/v1.json",
  "schema": "omniview.theme/v1",
  "contract": 3,
  "id": "arctic",
  "name": "Arctic",
  "palette": { "ice": "#81A1C1" },
  "variants": [
    {
      "id": "night",
      "name": "Night",
      "scheme": "dark",
      "extends": "variant:base",
      "colors": { "accent": "{palette.ice}" },
      "pluginColors": {
        "example-plugin": { "retrying": "{palette.ice}" }
      }
    },
    {
      "id": "base",
      "name": "Base",
      "scheme": "dark",
      "extends": "builtin:void",
      "colors": {}
    }
  ]
}
```

Use six- or eight-digit hex palette values. Roles accept literal hex or an exact `{palette.key}` reference. Family and variant IDs start with a lowercase letter and use only lowercase ASCII letters, digits, and hyphens. `extends` names a built-in or another variant in the same family. Forward references are allowed. All bases must match the variant's scheme. The variant's own colors override inherited values. Omit `colors` to inherit all colors from a base. To omit `extends`, supply every required color role, including derived roles. `shadow-color` may be omitted; it defaults to black without an inherited or explicit color. Theme files do not load CSS, scripts, or remote assets. For offline editor validation, associate a local copy of `v1.json` with the file instead of fetching the URL.

Optional `description` and `author` identify the family. An author URL must use HTTPS and is display-only. Set `contrast` to `high` to require higher contrast; absent `contrast` means `normal`. Override `syntaxStyle` by syntax role using `normal` or a combination of `bold`, `italic`, and `underline` in that order. A child inherits styles it does not override. It also inherits `presets.shape` and `material` unless it supplies them. Set `shape` to `default` or `material` to `any` to reset an inherited choice.

Use contract `3`. Older contracts are rejected. Use `data-purple` and `data-cyan`; `chart-purple` and `chart-teal` are not accepted.

Use optional `pluginColors` to override plugin-specific roles. The outer key names the plugin that declares the role, not the theme pack. The inner key names the role. Both keys must match `[a-z][a-z0-9-]{0,63}`. Values use the same literal hex or local palette-reference syntax as `colors`. A variant's value overrides only the matching plugin and role in its parent. Unspecified pairs inherit. These overrides do not change built-in colors, and Omniview uses them only where a plugin declares the matching role.

A schema pass does not guarantee admission. The host and registry reject duplicate JSON keys, duplicate variant IDs, missing references, sibling scheme mismatches, cycles, and chains longer than three edges, including the built-in edge. They enforce a combined limit of 2,048 declared entries per file: palette entries, built-in role overrides, and each plugin role override across all variants. An explicit child override counts; an inherited value does not. The host also limits the owner-qualified ID length. Each file must fit within 256 KiB.

## Package theme families

Declare one to 16 files in `themes.families`, with the `themes` capability:

```yaml
id: arctic
capabilities: [themes]
themes:
  families: [themes/arctic.theme.json]
```

Use flat, lowercase `themes/<name>.theme.json` paths. A plugin that declares only `themes` and/or `visuals` needs no executable or UI bundle. You can also ship theme families alongside a backend or UI. `accent.colors` is separate: it brands the plugin itself and does not change the window theme. Use `accent` in the manifest and `PluginMeta.Accent` in Go. The manifest key `theme` is rejected, even when `accent` is present.

## Declare plugin-owned colors

A plugin may declare roles for its UI in `plugin.yaml`, without shipping a theme family:

```yaml
id: example-plugin
capabilities: [ui]
roles:
  - id: retrying
    description: A retry is in progress
    refines: status-progress
    default:
      dark: "#81A1C1"
  - id: panel-outline
    derive: border-control
```

Both the plugin ID and each role ID start with a lowercase letter and contain up to 64 lowercase letters, digits, or hyphens. A role ID is local to its plugin and must be unique within it. `description` is optional. Declare exactly one of:

- `refines`: `status-healthy`, `status-running`, `status-progress`, `status-attention`, `status-error`, `status-stopped`, or `status-info`. The color may change; the status glyph and meaning stay the same.
- `derive`: any canonical built-in color role. Do not qualify the role with a plugin ID or point it at another plugin role.

Themes override `pluginColors["example-plugin"]["retrying"]`. If the current variant has no override, Omniview uses the role's `default.light` or `default.dark`, then the active theme's color for the base role. Either default may be omitted. Defaults take only six- or eight-digit hex literals, not references or CSS. A theme does not have to list any plugin roles. An override has no effect if the owner or role is not available.

In the UI, use `usePluginRole(owner, id)` from `@omniviewdev/kit`. Use its `color` for your own paint or `refinement` for status parts. Fall back to the ordinary kit color when the hook returns `undefined`.

## Validate from Go

Use `config.PluginMeta.Load` to read one YAML manifest and validate theme declarations. For metadata constructed in Go or decoded from JSON, call `PluginMeta.Validate`. Use `theme.DecodeFamily` for a reader or `theme.ParseFamily` for bytes you have already read. The SDK validates the contract and resolves inheritance within the family. Bundle readers must confine reads to the bundle root. Built-in palettes and contrast checks are separate from the Go decoder.
