# Expose a custom tool

[Docs home](README.md) · [Capabilities](capabilities.md) · [Resource guide](resources.md)

Use a custom tool for work that is not already a resource operation. The host builds resource tools from the route's catalog; do not wrap Get, enumeration, deletion, or resource logs in another plugin tool.

## Choose the right surface

| Your operation | Author it here |
| --- | --- |
| Read or enumerate resources | Resource catalog and optional provider operations |
| Create, update, or delete resources | Independent resource capabilities and `Mutator` |
| Run a shared action for a resource, connection, or plugin target | [Resource action descriptor and matching target](resource-v2-api.md#action-scopes-lanes-events-and-cancellation) |
| Read resource logs | Existing logs handler and source engine |
| Offer agent-only work outside the resource action catalog | Custom `tools.Tool` |

Register only capabilities the plugin implements. MCP publication and permission are host decisions, not consequences of registration.

## Use another plugin's connection

Set `Descriptor.ConnectionOwner` to the owner plugin ID and use `action.ScopeConnection`. Declare the required operations and resource types in the consumer manifest. The owner must export the same access. See [connection grants](connections.md#share-connection-access).

Inside the handler, call `hostconnections.FromContext(pc.Context)`. Use this client for catalog discovery, target resolution, schema documents, Get, Enumerate, and conditional Update. Update requires `Operation: "update"` and a nonempty expected revision.

The host supplies the selected route and a call-scoped delegation token. The SDK rejects missing tokens and missing callback bindings before the handler runs. The callback client rejects owner and route substitution before transport. The host enforces grants, target identity, call lifetime, and policy for every callback.

Get and Update reject a response with a different resource address or a different requested incarnation. Scope order does not change identity. A request without an incarnation permits the returned incarnation.

The callback does not transfer the owner's connection profile or native client. Do not put credentials in tool arguments or error messages. A callback binding lasts for one plugin process and closes at shutdown. Rebinding is not permitted.

Hosts dispense the standard `lifecycle.Plugin` to obtain a lifecycle client with the process broker. Call `ServeHostConnections(ctx, service)` to register and bind a bounded callback server. This helper requires host connections version 2 and returns an idempotent stop function. Call stop when the consumer process or its grants retire. The context limits binding only; it does not own the accepted server's lifetime. The host service must bind caller identity to that consumer process.

A binding error can occur after remote acceptance. Retire the consumer process after a binding error. Do not retry a binding with an uncertain result.

## Register a connection-free tool

This entrypoint assumes an installed `notes` manifest, as described in the [quickstart](quickstart.md#installation-and-launch-boundary). Add `tools` to that manifest's capabilities without removing its other capabilities.

```go
package main

import (
    "encoding/json"
    "log"

    "github.com/omniviewdev/plugin-sdk/pkg/action"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
    "github.com/omniviewdev/plugin-sdk/pkg/types"
    "github.com/omniviewdev/plugin-sdk/pkg/v1/tools"
)

func main() {
    plugin := sdk.NewPlugin(sdk.PluginOpts{ID: "notes"})
    closed := false

    err := tools.RegisterPlugin(plugin, tools.PluginOpts{
        Tools: []tools.Tool{{
            Descriptor: action.Descriptor{
                ID:          "version",
                Label:       "Plugin version",
                Description: "Return this plugin's implementation version.",
                Scope:       action.ScopePlugin,
                Effect:      action.EffectRead,
                ParamsSchema: (action.Schema{AdditionalProperties: &closed}).Ptr(),
                OutputSchema: (action.Schema{
                    Properties: map[string]action.SchemaProperty{
                        "version": {Type: action.SchemaString},
                    },
                    Required:             []string{"version"},
                    AdditionalProperties: &closed,
                }).Ptr(),
            },
            Handler: func(_ *types.PluginContext, _ json.RawMessage) (*tools.Result, error) {
                return tools.JSONResult(map[string]any{"version": "development"})
            },
        }},
    })
    if err != nil {
        log.Fatal(err)
    }
    plugin.Serve()
}
```

A plugin-scoped call has no connection. Supplying a route or selected connection metadata is an error; the SDK does not choose a default connection.

## Use an admitted native connection

Choose `action.ScopeConnection` only when the operation needs a configured native connection.

```mermaid
sequenceDiagram
    participant Agent as MCP caller
    participant Host as Host admission
    participant SDK as Tools manager
    participant Registry as Existing native registry
    participant Handler as Your handler
    Agent->>Host: Tool name and arguments
    Host->>Host: Authorize target and obtain required consent
    Host->>SDK: CallInput with explicit AccessRoute and expected descriptor digest
    SDK->>Registry: Lease configured generation
    Registry->>Handler: Admitted PluginContext
    Handler->>Registry: Borrow typed client with Controller.WithClient
    Handler-->>SDK: Result or error
    SDK->>SDK: Check cancellation and retirement
    SDK-->>Host: Accept result only while current
```

The host supplies `CallInput.Route`. Plugin authors do not reconstruct that route from user arguments or serialize their own protobuf request.

Inside the handler:

1. Use the admitted `PluginContext` and its cancellation context.
2. Borrow the client through the resource provider's existing typed `Controller.WithClient`.
3. Finish native work before returning. Do not retain the borrowed client or callback context for background work.
4. Return the native error or an object-valued result. The SDK owns final cancellation and retirement checks.

The configured registry replaces caller-supplied connection profile data. A missing, stopped, or retired connection fails before native handler work. A custom tool does not need a fabricated resource reference or catalog pin.

An accepted asynchronous utility session has a different lifetime. Use the existing session capability rather than starting an unowned goroutine in a tool callback.

## Define input and output honestly

Tools require an explicit object-root `ParamsSchema`; `OutputSchema`, if present, also has an object root. The no-argument form in the example accepts only `{}`. `StructuredContent`, when present, must be an object even if `OutputSchema` is absent. Use text content for genuinely text results.

Tools share `action.Schema` with [resource actions and native queries](resource-v2-api.md#action-scopes-lanes-events-and-cancellation). The bounded Draft 2020-12 subset supports descriptions, nested object properties and `required`, boolean `additionalProperties`, arrays with one optional `items` schema, string `enum` and `minLength`, and exact numeric bounds declared with `action.Number("…")`. References (including local ones), `format`, `default`, `uniqueItems`, and other unsupported assertions fail admission. JSON duplicates are rejected; no defaults or coercion change submitted values. Enforce any unsupported constraint explicitly in native validation before accepting the payload, or do not register the tool.

The SDK tool manager compiles parameter and output schemas once at registration with `action.CompileSchema`. It validates arguments before native admission, and successful results against any declared output schema. The [capability guide](capabilities.md#choose-capabilities) lists the resource limits. For custom admission code, `tools.ValidateDescriptor` checks the tool lane and wire limits without requiring a handler; `action.CompileSchema` returns a reusable validator with `ValidateJSON`. These diagnostics are for local use, not model-facing messages.

## Declare the effect; leave authorization to the host

Tools are unary and executable: use `action.EffectRead`, `action.EffectWrite`, or `action.EffectDestructive`; not `action.EffectOpenUI`. A destructive tool requires a confirmation title, message, and button label. `Idempotent` and `OpenWorld` are separate hints and default to false. A read effect neither authorizes execution nor waives consent. MCP custom tools remain subject to user policy. Hidden tools and tools with `Presentation.Agent` explicitly false cannot dispatch in the agent-only lane.

## Bound execution time

Set `Descriptor.DeadlineSeconds` to limit tool execution. Zero means 600 seconds. Omniview applies this deadline at admission after any required confirmation, and honors an earlier caller deadline. Observe the cancellation context from the admitted `PluginContext` for all native work. A deadline ends the wait; it does not prove that native work stopped.

## Return safe failures

Return context cancellation and deadline errors normally. They remain transport failures.

Classified `TIMEOUT` errors return a safe tool failure. Other reviewed codes are `EXECUTION_FAILED`, `UNAVAILABLE`, `PERMISSION_DENIED`, `GRANT_DENIED`, `CONNECTION_NOT_STARTED`, `OWNER_UNAVAILABLE`, `DELEGATION_NOT_ACTIVE`, `CONFLICT`, and `UNSUPPORTED`.

Failure results contain only the reviewed code and fixed public text. Raw diagnostics and structured failure content do not cross this boundary. Keep diagnostic causes in the local error wrapper.

A nil or malformed successful result after dispatch returns `OUTCOME_UNKNOWN`, not `EXECUTION_FAILED`. A result that fails its declared output schema is malformed. The SDK discards both text and structured output from such a result. An explicit execution failure still reports `EXECUTION_FAILED` or its reviewed code.

An unknown outcome does not prove that the tool ran or that its effects were rolled back. Use a read to check the current state when possible. Do not automatically retry writes.

## Migrate callers together

The Go registration package stays `pkg/v1/tools`; the RPC namespace is `omniview.sdk.tools.v3`, with numeric contract version `4`. `ListTools` returns `[]action.Descriptor`, encoded as strict descriptor JSON inside protobuf. The custom tools contract does not use the resource RPC or its streaming receipt negotiation.

When calling a tool, set `CallInput.Name` to its descriptor's `ID` and `CallInput.ExpectedDescriptorDigest` to the value from `action.DescriptorDigest` of the exact descriptor you admitted. A missing or stale digest fails before handler dispatch. Rediscover and review a changed descriptor instead of automatically retrying a write. The digest does not replace route admission, delegation, or authorization.

SDK v0.41.0 added `(*tools.PluginClient).CallToolWithDispatch`, which returns `(*tools.Result, bool, error)`. The SDK computes the dispatch flag locally: it is false if discovery or local validation rejects the call before the tool RPC, and true once the tool RPC starts. True does not prove the remote handler ran. If a reply is lost after dispatch, treat the native outcome as unknown. Do not replay the call.

SDK v0.42.0 adds `OUTCOME_UNKNOWN` to the safe result codes and bumps the numeric tools contract from `3` to `4`. Both peers must use contract `4` so an older peer cannot report an unknown outcome as a definite failure. Rebuild plugins with the matching SDK and host. The RPC namespace, protobuf messages, and `Provider.CallTool` interface are unchanged. There is no fallback to an older contract or metadata-only route.
