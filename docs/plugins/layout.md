# Plugin layout and entry

[Docs home](../README.md) · [Quickstart](../quickstart.md) · [Capabilities](../capabilities.md)

This page covers the folder a plugin author keeps, the Go entry Omniview builds, and the rules the host applies to a plugin's package. What a plugin can register is in [Plugin anatomy and capabilities](../capabilities.md).

## The folder

```text
my-plugin/
├── plugin.yaml        # plugin metadata
├── go.mod             # the Go module the build uses
└── pkg/
    └── main.go        # the Go entry of a plugin that has a process
```

A plugin that is only data, such as a [theme pack](../themes.md), has no process and needs no `pkg/`. The runnable example is [`examples/resource-plugin`](../../examples/resource-plugin); its `go.mod` is the one of this repository, which a `go build` in the example folder finds above it.

## The Go entry is `./pkg`

Omniview builds a linked plugin by running `go build -o <its own output> ./pkg` in the plugin folder, and it refuses a folder without a `pkg/` directory before the first build ("Plugin pkg/ directory does not exist"). Keep `package main` in `pkg/`: its `main` calls `sdk.NewPlugin`, registers the capabilities, and calls `plugin.Serve()`. The [quickstart](../quickstart.md) shows each step on the example, and its last step links the folder into Omniview.

If a linked plugin does not start, open its **Development** card on the Plugins page and choose **Show build output**. To see the same error yourself, run `go build -o ./notes-plugin ./pkg` in the plugin folder (the `-o` is needed: the default output name `pkg` is the folder). Omniview finds `go` on its `PATH`, or at **Settings → Developer → Go Path**.

## `plugin.yaml`

```yaml
id: my-plugin          # must equal sdk.PluginOpts.ID
name: My Plugin
version: 0.1.0
description: One line that says what the plugin does.
capabilities:
  - resource
```

The `id` is the folder name Omniview installs the plugin under and the value of `sdk.PluginOpts.ID`. `sdk.NewPlugin` reads the installed manifest and panics when the two differ.

`capabilities` lists what the plugin provides. The SDK recognises these backend names: `resource`, `exec`, `networker`, `settings`, `log`, `log.v2`, `metric`, `tools` and `credential`. `ui` marks a plugin with a UI bundle, and `themes` and `visuals` mark data-only packs. See [capabilities](../capabilities.md) for the Go side of each one.

Other keys name the plugin on the Plugins page and in listings: `icon`, `icon_url`, `repository`, `website`, `category`, `license`, `author`, `maintainers` and `tags`. [`config.PluginMeta`](../../pkg/config/meta.go) lists every key the SDK reads.

### The plugin icon

`icon` names a glyph, drawn when the plugin has no image. `icon_url` is the path of an image **inside the plugin package**, relative to its root (`assets/icon.svg`). The host reads the file and shows it as the plugin's icon, whether the plugin is installed, linked, running or failed.

- The file is SVG, PNG, WebP or JPEG, at most 256 KiB. The host checks the type by the file's bytes, not by its name. A file that is too large, of another type, a link, or outside the package names no icon, and the plugin shows its `icon` glyph.
- A web address names no icon: the host loads nothing a manifest points at off the machine.
- A linked plugin is read from its source tree, so the file only has to exist there. Ship it at the same path in the package you publish.

### Telemetry

`telemetry` declares what the plugin records. The host drops anything from a plugin page that the block does not declare.

```yaml
telemetry:
  registry: telemetry/registry.yaml        # the backend's registry fragment, relative to the plugin root
  ui:
    spans:   [{name: logs.search, attributes: [{key: plugin.result_bucket, type: enum, values: ["0", "1", "2-10", "11+"]}]}]
    metrics: [{name: logs.render, instrument: histogram, unit: ms}]
    events:  [{name: watch.reset}]
```

- `registry` needs a backend capability. It is a `.yaml` or `.yml` path inside the package, with no `..`, leading `/` or `\`.
- `ui` needs the `ui` capability and a plugin `id` of lower-case letters, digits, `_` and `-` (no dot).
- `ui` names are relative. The host records them as `plugin.<id>.<name>` and takes the id from its loader, not from the page. A name is 1 to 6 dotted segments of `[a-z0-9_]`, starts with a letter, is at most 64 bytes, and does not start with `plugin.` or `omniview.`. Names are unique within spans, within metrics and within events.
- An attribute `key` starts with `plugin.`, followed by a name of the same grammar. Its `type` is `enum` (1 to 32 `values` of `[a-z0-9_.+-]`, starting with a letter or digit), `int` (with `min` and `max`, within ±(2^53-1)) or `bool`. There is no free string type.
- A metric's `instrument` is `counter` or `histogram`. `unit` is `1` (the default), `%`, `ms`, `s`, `By` or a `{annotation}` such as `{line}`. A histogram may give up to 20 increasing `bounds`; without them the host picks its own.
- At most 64 spans, 64 metrics and 64 events, each with at most 16 attributes. An unknown key anywhere in the block is an error, so a misspelled `attributes` does not silently drop a declaration.

`PluginMeta.Load`, `PluginMeta.Validate` and JSON decoding reject a manifest whose block breaks a rule, has the wrong shape, has an unknown key or is repeated. Every such error wraps `config.ErrInvalidTelemetry`, so a host can drop the block and still load the plugin.

## What the host reserves

An installed plugin lives in `<state root>/plugins/<id>/`, and the host owns three things in it:

- **`bin/plugin`** (`bin/plugin.exe` on Windows) is the executable. A dev build is written there too, from a private output folder, after each successful build.
- **`data/` and `store/`** hold runtime state. Never put either directory in a package: the host refuses a package that contains one ("plugin package contains reserved runtime directory"), including a name that differs only in case on a volume that ignores case. When a plugin is replaced by a new version, the host moves both directories into the new installation.

Uninstalling a plugin, or unlinking a linked one, removes the plugin's whole directory (the executable, assets, `data/` and `store/`). It also erases the credential-class values the plugin stored in the host's settings: settings its schema declares `Sensitive` or of type `Password`, and values for settings its schema no longer declares. Settings it declares as ordinary stay, so a plugin installed again under the same ID finds them. The source tree of a linked plugin is never removed.
