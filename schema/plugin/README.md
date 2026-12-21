# Plugin manifest schema

`v1.json` checks the structure of a `plugin.yaml`: its keys, their nesting and the capability names. It is generated from the key table of `config.PluginMeta`, the same table the loader walks, so the two name the same keys.

Point an editor with YAML schema support at it. With the YAML language server, put a comment at the top of the manifest:

```yaml
# yaml-language-server: $schema=https://omniview.dev/schema/plugin/v1.json
id: acme-widgets
capabilities: [resource]
```

For offline use, associate a local copy of `v1.json` with `plugin.yaml` in the editor's settings. Do not add a `$schema` key to the manifest itself: `plugin.yaml` is strict, and `$schema` is not a key.

The schema marks an unknown key, an unknown capability name and the retired keys `theme`, `schema_version`, `sdk_protocol_version`, `dependencies` and `components`. The last two it accepts only with an empty value (`dependencies: []`, `components: {resource: []}`), because SDK v0.58.0 and earlier wrote them that way on every serialisation. It never refuses a manifest that `config.PluginMeta.Load` accepts. Every scalar accepts any YAML scalar that the loader turns into the field's type, and any key may be null.

A schema pass does not guarantee that the manifest loads. The schema does not carry the plugin id rule: `PluginMeta.Load` refuses an `id` that `ident.CheckPluginID` refuses, and the schema accepts any string there. `PluginMeta.Load` requires a single YAML document with a mapping at the root and unique string keys. It refuses anchors, aliases, merge keys (`<<`) and explicit tags other than the core tags the YAML parser would infer. An editor may resolve these features before checking the schema, so write values out directly.

The loader limits the tree to 65,536 nodes (including keys), 32 levels (root at level one) and 128 keys per mapping. It also checks pack and family paths, repeated capability names and the rules that tie one key to another.

## The corpus

`testdata/accept`, `testdata/reject` and `testdata/loader-only` are the one corpus of manifests. The schema tests read them, and so does `pkg/config/manifest_table_test.go`, which holds one row for every file: what `Load` says and, for a manifest that loads, `Validate`, `ValidatePublish`, `IsDataOnly`, `IsThemeBundle`, `HasBackendCapabilities` and `HasUICapabilities`. Add a file and its row together. The `kubernetes.yaml` and `aws.yaml` files are copies of those plugins' manifests at the commit named in each header; the plugin repositories keep their own manifest tests.

## Regenerate

`v1.json` is generated; do not edit it by hand. After you change a manifest type or the capability list:

```sh
go test ./schema/plugin -update
```

A test regenerates the schema in memory and fails when the file differs.
