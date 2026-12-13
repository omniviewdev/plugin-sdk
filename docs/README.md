# Build an Omniview plugin

Use the Go SDK to expose resources, terminals, logs, metrics, forwarding, and tools from your backend.

> [!IMPORTANT]
> These guides target SDK v0.41.0: resource RPC wire `4`, custom tools contract `3`, host callback broker `2`, and resource-aware utility wire `2`. On resource wire `4`, negotiate optional action traits, including typed receipts on action streams.
>
> Declarative theme packs arrived in SDK v0.39.0. For plugin branding, rename `theme:` to `accent:` and `PluginMeta.Theme` to `PluginMeta.Accent`.

## Start here

**[Build your first resource plugin →](quickstart.md)**

Create a read-only notes plugin, run it locally, and see an exact-value resource read succeed. No Kubernetes cluster, credentials, or running host are needed for the local smoke.

**[Build your first theme plugin →](themes.md#quickstart)**

Scaffold, lint, and install a declarative theme. No plugin backend or UI code is needed.

## Choose your next task

| I want to… | Read |
| --- | --- |
| Choose which SDK capabilities my plugin exposes | [Plugin anatomy and capabilities](capabilities.md) |
| Look up a theme color role and what it changes | [Theme color roles](theme-roles.md) |
| Add a resource type, point reads, or source pages | [Expose resources](resources.md) |
| Add a schema-validated, non-resource tool | [Expose a custom tool](tools.md) |
| Open native clients and handle connection shutdown | [Manage connections](connections.md) |
| Look up interfaces, request types, and return contracts | [Resource API reference](resource-v2-api.md) |
| Declare effects, scopes, schemas, and action events | [Resource action contracts](resource-v2-api.md#action-targets-and-schemas) |
| Report resources affected by a streaming action | [Typed receipts](resource-v2-api.md#affected-resource-receipts) |
| Negotiate prepared dispatch, cancellation, or receipt delivery | [Action feature negotiation](resource-v2-api.md#action-feature-negotiation) |
| Configure internal runtime logging | [Internal logging](internal-logging.md) |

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

[`examples/resource-plugin`](../examples/resource-plugin) is a complete plugin entrypoint plus a local smoke harness:

```text
examples/resource-plugin/
├── main.go            # smoke mode or SDK registration and serving
├── provider.go        # catalog and Get callback
├── plugin.yaml        # plugin metadata
└── data/welcome.json  # immutable source document
```

The [quickstart](quickstart.md) walks through these files and their expected output. The [resource guide](resources.md) shows how to extend the provider without advertising unsupported operations.

## Deeper contracts and review status

Most authors should start with the guides above. Use these when working on host integration or reviewing the candidate API:

- [Advanced resource contracts](resource-v2-contracts.md): admission, mutable ownership, utility lifetimes, and transport bounds.
- [Credential capability](credentials-proposal.md): version 1 declarations, authenticated bind, live sources, issuer inputs and host integration requirements.
- [Provider-neutral conformance](provider-neutral-conformance.md): executable boundary coverage and its limits.
- [Specification and acceptance review](resource-v2-spec-review.md): current contract choices, historical review context, and dated verification receipts.
- [MCP integration landing plan](mcp-v2-integration-plan.md): source-linked SDK, host, and Kubernetes work catalog and evidence; not release approval.
- [Implementation review](resource-v2-code-review.md): historical findings and organization rationale.

These review records are not the plugin-writing tutorial. Known constraints are called out at the relevant guide or reference section.
