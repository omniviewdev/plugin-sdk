# Migrating plugin authoring

What moved or was removed in plugin authoring, and where it went. The code keeps no old path: change what you use.

| You used | Now use |
| --- | --- |
| `examples/resource-plugin/main.go`, `provider.go` and `data/` | The same files under `examples/resource-plugin/pkg/`. Run `go run ./examples/resource-plugin/pkg --smoke` and build it with the `go build -o` command in the [quickstart](../quickstart.md). |
| A Go entry anywhere but `./pkg`, such as `main.go` at the plugin root | `./pkg/main.go`. Omniview builds a linked plugin with `go build -o <output> ./pkg` and refuses a folder without `pkg/`. See [Plugin layout and entry](layout.md). |
| The Omniview repository's `docs/plugin-development.md` | Deleted. Start at the [quickstart](../quickstart.md). The Go-side material that still holds is in [Plugin layout and entry](layout.md) and, for exec shells, in [capabilities](../capabilities.md#shells-inside-a-resource). |
| A wire or contract version quoted in a guide | The [generated wire table](../capabilities.md#wire-and-contract-versions). It is built from the Go constants, and a test fails when they change without it. |
| The Kubernetes plugin's `MARKETPLACE.md` | `PUBLISHING.md`, in the same repository. |
| The Kubernetes plugin's `generators/` folder | Deleted. No build read it. |
