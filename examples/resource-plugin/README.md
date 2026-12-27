# Embedded Notes: a read-only provider

A resource provider with one type, `note`, and no client lifecycle. It reads one JSON document that is built into the program. It has no UI, so no window of Omniview lists the note. For a plugin that shows its data, start with the [quickstart](../../docs/quickstart.md).

| File | Read it for |
| --- | --- |
| [pkg/main.go](pkg/main.go) | The process entry, `Close`, and the pinned smoke read |
| [pkg/provider.go](pkg/provider.go) | A controller with no lifecycle, one Get capability, and the read of an embedded file |
| [pkg/data/welcome.json](pkg/data/welcome.json) | Strings, an integer above 2^53, a boolean, a list and null |
| [plugin.yaml](plugin.yaml) | The plugin id `notes` |

## Run it without a host

From the repository root:

```sh
GOWORK=off GOFLAGS= go run ./examples/resource-plugin/pkg --smoke
```

```text
catalog: provider=notes type=note representation=native get=true
record: authority=smoke-host id=welcome title=Welcome to resource plugins
sequence: kind=int64 value=9007199254740993
```

The integer keeps its exact value. `--smoke` calls the controller's `Catalog` and `Get` in the same process, with `smoke-host` standing in for the authority that a host issues. It does not test gRPC, installation or permission.

## Build the plugin

```sh
GOWORK=off GOFLAGS= go build -o ./examples/resource-plugin/notes-plugin ./examples/resource-plugin/pkg
./examples/resource-plugin/notes-plugin --smoke
```

The built program prints the same three lines. Without `--smoke` it is a plugin process that only a host can start.

## Link it into Omniview

In the desktop app: **Plugins**, **+**, **Link a development folder…**, pick `examples/resource-plugin`, and confirm with **Link folder**. **Embedded Notes** is then listed as **Dev-linked**, with **Resources** and **Build: Ready**.
