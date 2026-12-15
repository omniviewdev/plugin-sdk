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
| `LinkRelationController` or `LinkRelationMember`, any other text in `DerivedLink.Relation` or `ResourceType.Links`, a `DerivedLink` with no `Direction`, or `RelationshipExtractor.Method` as a free string | `LinkRelationOwns` (`owns`) and `LinkRelationMemberOf` (`member_of`), or another relationship of the closed [vocabulary](../resource-v2-api.md#relationships): a core type, or your own `<plugin>.<name>`. State `Direction` on every link: `EdgeIncoming` when the object that carries the link is the owned one or the member (a Pod's link to its controlling owner, a release's links to the objects it rendered), `EdgeOutgoing` or nothing when it is the origin, `EdgeSymmetric` for `same_resource` alone. Set `Method` to `MethodFieldPath`, `MethodLabelSelector` or `MethodLabelSelectorObject`. Check your descriptors with `ValidateRelationshipCatalog`. Rebuild on `v0.45.0`: the resource wire is `5`, and a host and a plugin built on different resource wires refuse each other's first call. |
