# Plugin manifest schema

`v1.json` checks the structure of a `plugin.yaml`: its keys, their nesting and the capability names. It is generated from the key table of `config.PluginMeta`, the same table the loader walks, so the two name the same keys.

Point an editor with YAML schema support at it. With the YAML language server, put a comment at the top of the manifest:

```yaml
# yaml-language-server: $schema=https://omniview.dev/schema/plugin/v1.json
id: acme-widgets
capabilities: [resource]
```

For offline use, associate a local copy of `v1.json` with `plugin.yaml` in the editor's settings. Do not add a `$schema` key to the manifest itself: `plugin.yaml` is strict, and `$schema` is not a key.

The schema marks an unknown key, an unknown capability name and the retired `theme` key. It never refuses a manifest that `config.PluginMeta.Load` accepts. Every scalar accepts any YAML scalar that the loader turns into the field's type, and any key may be null.

A schema pass does not guarantee that the manifest loads. The loader also checks the plugin id, the paths of packs and families, repeated capability names and the rules that tie one key to another. `PluginMeta.Load` is the authority.

## Regenerate

`v1.json` is generated; do not edit it by hand. After you change a manifest type or the capability list:

```sh
go test ./schema/plugin -update
```

A test regenerates the schema in memory and fails when the file differs.
