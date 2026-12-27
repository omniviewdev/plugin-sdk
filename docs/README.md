# Build an Omniview plugin

Use the Go SDK to expose resources, terminals, logs, metrics, forwarding, and tools from your backend.

> [!IMPORTANT]
> These guides target SDK v0.45.0: resource RPC wire `5`, host callback broker `2`, and resource-aware utility wire `2` (the [wire table](capabilities.md#wire-and-contract-versions) lists every version and the Go constant that holds it). On resource wire `5`, negotiate optional action traits, including typed receipts on action streams.
>
> Declarative theme packs arrived in SDK v0.39.0. For plugin branding, rename `theme:` to `accent:` and `PluginMeta.Theme` to `PluginMeta.Accent`.

## Start here

**[Build your first resource plugin →](quickstart.md)**

Create a read-only notes plugin, run it locally, and see an exact-value resource read succeed, then link the same folder into Omniview. No Kubernetes cluster or credentials are needed, and the local smoke needs no running host.

**[Start a plugin that is only UI →](ov.md#start-a-plugin)**

`ov plugin new` writes a plugin with one page and one tab, built from the Omniview npm packages. No Go code.

**[Build your first theme plugin →](themes.md#quickstart)**

Scaffold, lint, and install a declarative theme. No plugin backend or UI code is needed.

## Choose your next task

| I want to… | Read |
| --- | --- |
| Set up a plugin folder, `plugin.yaml` and the Go entry | [Plugin layout and entry](plugins/layout.md) |
| Choose which SDK capabilities my plugin exposes | [Plugin anatomy and capabilities](capabilities.md) |
| Check which wire and contract versions a host and plugin must share | [Wire and contract versions](capabilities.md#wire-and-contract-versions) |
| Install `ov`, the author tool, and read its exit codes | [The `ov` command](ov.md) |
| Look up a theme color role and what it changes | [Theme color roles](theme-roles.md) |
| Add a resource type, point reads, or source pages | [Expose resources](resources.md) |
| Add work that only an agent runs | [Agent-only work](capabilities.md#agent-only-work) |
| Offer data sources that a person adds, and say what a test found | [Offer data sources](data-sources.md) |
| Open native clients and handle connection shutdown | [Manage connections](connections.md) |
| Read the graph the host keeps of my connections, and watch it change | [Read the host graph](host-graph.md) |
| Look up interfaces, request types, and return contracts | [Resource API reference](resource-v2-api.md) |
| Declare effects, scopes, schemas, and action events | [Resource action contracts](resource-v2-api.md#action-targets-and-schemas) |
| Report resources affected by a streaming action | [Typed receipts](resource-v2-api.md#affected-resource-receipts) |
| Negotiate prepared dispatch, cancellation, or receipt delivery | [Action feature negotiation](resource-v2-api.md#action-feature-negotiation) |
| Configure internal runtime logging | [Internal logging](internal-logging.md) |
| Offer a dry run that says what an action would change | [Action previews](resource-v2-api.md#action-previews) |
| Keep the answer of a read action current without polling | [Read actions that follow changes](resource-v2-api.md#read-actions-that-follow-changes) |

## Where your code runs

```mermaid
flowchart LR
    Host[Omniview host] <-->|go-plugin / gRPC| Plugin[Your plugin process]
    Plugin --> SDK[SDK capability adapters]
    SDK --> Code[Your handlers and resource provider]
    Code --> Backend[Your API, database, files, or runtime]
```

The SDK supplies the process boundary and capability contracts. Your provider translates native data and operations. The host supplies trusted authority, authorization, and application behavior.

“Native” means **your backend**, not Kubernetes. Resource types and scope dimensions are provider-defined.

## Working example

[`examples/resource-plugin`](../examples/resource-plugin) is a complete plugin plus a local smoke harness. Its Go entry sits in `pkg/`, which is where Omniview builds a linked plugin from (`go build -o <output> ./pkg`; to try it yourself, run `go build -o ./notes-plugin ./pkg` in the plugin folder):

```text
examples/resource-plugin/
├── plugin.yaml            # plugin metadata
└── pkg/
    ├── main.go            # smoke mode or SDK registration and serving
    ├── provider.go        # catalog and Get callback
    └── data/welcome.json  # immutable source document
```

The [quickstart](quickstart.md) walks through these files, their expected output and linking the plugin into Omniview. [Plugin layout and entry](plugins/layout.md) explains the folder rules. The [resource guide](resources.md) shows how to extend the provider without advertising unsupported operations.

## Deeper contracts and review status

Most authors should start with the guides above. Use these when working on host integration or reviewing the candidate API:

- [Advanced resource contracts](resource-v2-contracts.md): admission, mutable ownership, utility lifetimes, and transport bounds.
- [Credential capability](credentials-proposal.md): version 1 declarations, authenticated bind, live sources, issuer inputs and host integration requirements.
- [Provider-neutral conformance](provider-neutral-conformance.md): executable boundary coverage and its limits.
- [Specification and acceptance review](resource-v2-spec-review.md): current contract choices, historical review context, and dated verification receipts.
- [MCP integration landing plan](mcp-v2-integration-plan.md): source-linked SDK, host, and Kubernetes work catalog and evidence; not release approval.
- [Implementation review](resource-v2-code-review.md): historical findings and organization rationale.

These review records are not the plugin-writing tutorial. Known constraints are called out at the relevant guide or reference section.
