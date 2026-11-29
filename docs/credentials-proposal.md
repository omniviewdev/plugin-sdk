# Let plugins issue and consume credentials

**Status: accepted design for version 1; not yet implemented.**

[Documentation home](README.md) · [Capabilities](capabilities.md) · [Native connections](connections.md) · [Resource contracts](resource-v2-contracts.md)

## Status and scope

Add one backend capability, `credential`. A plugin can define a credential type, issue credentials, consume credentials, or combine those roles. The host owns selection, grants, storage, the lease cache and interaction with the user. The provider still owns its native client and talks to its own backend.

The baseline below is SDK **v0.24.0**. The Go and wire sketches describe version 1 of `credential`, not APIs available in that release. The design leaves existing resource messages, `types.Connection` and the `CreateClient` signature unchanged. It does not make a credential store a resource API, grant access between all installed plugins, or expose secrets to the frontend.

## Problem

A secrets-manager plugin can know how to issue short-lived cloud keys. A cloud plugin can know how to exchange those keys for a registry login or a cluster token. The consumer needs the *result* of an authorized exchange, not the issuer's native client, profile, or upstream keys.

The [managed client hooks][hooks], [connection callback][hostops] and [registered capability vocabulary][capnames] have no such exchange. A plugin must use authentication mechanisms it can reach itself. There is no SDK-wide owner of refresh, expiry, interactive sign-in or revocation. A masked [setting][setting] is not a credential the user can enter in the app once and bind to a compatible slot. Users should not have to put provider-specific files on disk for that purpose.

## What exists today

| Boundary in v0.24.0 | What an integrator can rely on |
| --- | --- |
| Profiles and native clients | [`Controller.LoadConnections`][load] loads configured inventory, not clients. [`NewController`][controller] requires a catalog and, for managed clients, load/create/destroy hooks. [`Lifecycle.CreateClient`][hooks] takes `(context.Context, types.Connection)` and returns `(*T, error)`. [`StartConnection`][start] joins or creates a generation; [`WithConnection`][withconn] borrows a started one. That native-client lease is not an authentication credential. |
| Readiness and health | [`GetConnectionStatus`][readiness] reports registry readiness without a probe. [`CheckConnection`][health] can call a native check; without the hook, `CONNECTED` still means registered, not authenticated at the target. |
| Public and private profile data | [`types.Connection`][connection] marks `Data` as UI-visible and its unexported `sensitiveData` as `json:"-"`. [`GetSensitiveData` / `SetSensitiveData`][privatemap] access the private map. [`NewConnection`][newconn] defaults zero expiry to [24 hours][expirydefault]; [`IsAuthed`][isauthed] tests positive `ExpiryTime` and the local clock against `LastRefresh + ExpiryTime`. It does not ask the issuer or target. |
| Overlay | [`Client.ApplyConnectionOverlay`][overlaywire] explicitly puts a non-nil private map in a request-only `sensitiveData` member; [`ancillaryServer.applyOverlay`][overlayread] restores it. [`Controller.ApplyConnectionOverlay`][overlay] distinguishes omission (may inherit matching native credentials) from an explicit empty map (clear). Hosts must not persist source-owned private values. Version 1 does not use this path for credential delivery. |
| Reconfiguration | [`SameConnectionClientConfig`][sameconfig] compares ID, UID, `Data` and private data, not labels, display fields or refresh bookkeeping. [`stageInventory`][stage] marks changed routes and cancels clients; [`applyInventory`][applyinventory] drains before publishing. A host-only credential binding is not an input to this comparison. |
| Settings | [`Setting.Sensitive`, `validationResult` and `GetValue`][setting] hide a sensitive value from that getter and replace validator feedback. They do **not** seal the value: [`provider.GetSettingValue`][settingvalue] reads `Value`, and [`ToProtoSetting`][settingwire] encodes value and default along with sensitivity metadata. This is a preference API, not a protected cross-plugin store. |
| Installation vs. registration | [`PluginMeta.Load` / `HasBackendCapabilities`][manifest] decode manifest strings and recognize a fixed set of backend names. [`ParseCapability`][capnames] returns false for unknown names; [`PluginMeta.Validate`][manifestvalidation] checks connection declarations, not arbitrary capability names. [`sdk.NewPlugin`][newplugin] reads the installed manifest, checks its ID and installs settings. [`tools.RegisterPlugin`][toolreg] constructs a manager and installs its transport via [`Plugin.RegisterCapability`][register]. Registration is before `Serve`, not authorization. |
| Process discovery | [`Plugin.Serve`, `effectiveProtocolVersion` and `registerLifecycle`][serve] install lifecycle and serve one go-plugin `VersionedPlugins` set. The effective process protocol defaults to [`CurrentProtocolVersion = 1`][processversion]. Lifecycle snapshots the sorted registered keys **before** adding itself. [`Server.GetCapabilities` / `GetInfo`][getinfo] report that snapshot and protocol information, not grants or feature ranges. |
| Existing callbacks | [`hostconnections.Service` / `Binding.Context`][hostops] bind delegated resource operations to an owner, route and invocation token. [`RegisterServer`][hcserver] admits the request before dispatch. This is not a secret/material callback. [`ActivityBinding` / `ActivityReporter`][activityproto] are a separate bind and a process-scoped reporting service; [`activity.Binding`][activitybind] does not use connection grants. See [both broker paths](#bind-and-negotiate). |
| Authority-bearing wire | [`strictRoot`][strictroot] selects the resource, tools, host-connections and specific utility roots; *not every protobuf in the SDK is strict*. [`strictCodec.Unmarshal`][codec] checks selected bytes before generated decoding. [`wireMessage.admitField`][strictfields] refuses unknown fields and duplicate singular/oneof selections. [`admitResourceContractVersion`][exact] refuses missing or unequal resource versions; [`Client.call`][resourceclient] also checks the reply. [`WireVersion`][wireversion] is 3. [`ValidateFeatures`][features] rejects unknown resource traits. |
| Errors | [`ResourceOperationError`, `NewError`, `ErrorCode` and `IsErrorCode`][domainerror] separate reviewed codes and public text from the local `Err`. `NewError` does **not** redact its argument. [`wireStatus` / `domainError`][statuscodec] use a fixed status text with a domain-qualified `ErrorInfo` reason for classified errors. Provider errors may carry a reviewed class's `Message` as an English `LocalizedMessage` (valid UTF-8, ≤2,048 bytes); title, suggestions and native cause do not cross. [`ResourceRPCError`][strictroot] is classification-only. None of the three credential codes below exists in that vocabulary. |
| Acquisition | [`ConnectionAcquisitionTimeoutSetting`][timeout] defaults to **60 seconds**; registering it permits 1–300 whole seconds. [`startClient`][startctx] and [`acquire`][acquire] give `CreateClient` and optional `OnStart` one shared acquisition deadline. A successful generation outlives that deadline; a stream opened on the wire during acquisition does not shed its copied deadline ([`acquisitionContext`][acqctx]). |
| Channel identity | [`Server.BindHostServices`][hcbind] and [`activityBindingServer.Bind`][actserver] check the version, broker and binding, not gRPC peer auth information. There is an important exception elsewhere: [`relatedUnary`][peercheck] reads `peer.FromContext(ctx)`, requires `credentials.TLSInfo` and a nonempty verified chain before decoding an owner request. Neither existing callback bind conveys that fact to plugin authors. |

## Model and terms

| Term | Meaning | Example |
| --- | --- | --- |
| **Type** | Schema with a namespaced, versioned ID. Fields declare `secret`, `required`, `format` and `multiline`. A type may extend one other exact type. | `core.bearer/v1`, `aws.sigv4/v1` |
| **Credential** | A stored or issuable instance: host reference, type, identity label, optional privilege tier, provenance and target claims. Only its issuer or the host's protected store holds persistent material. An issuable instance need not have any material yet. | “Release robot for registry.example.test” |
| **Lease** | The live material a consumer may use, with an envelope describing how and for how long it may be used. Not a connection, or proof that the target will accept it. | A registry username/password expiring at 14:30 UTC |
| **Issuer** | A plugin function producing leases of **one** type from zero or more named input credentials. A protected static store is an issuer with no TTL. | Cloud keys → registry login |
| **Slot** | A named consumer requirement with accepted exact type IDs. It names a purpose, not a credential or an issuing plugin. | `registry`: accepts `core.basic/v1` |
| **Binding** | Host record `(consumer plugin, connection, slot) → credential reference`. Only the host changes it after authorization. | `(images, production, registry) → release-robot` |

Register any nonempty combination of three optional parts under the same capability:

- **Types:** declare the schema and `Validate`. Optional `Import` consumes foreign material and returns credential drafts plus connection drafts. Optional `Describe` derives allowlisted identity and target claims. Neither grants access. The host validates the base schema before a subtype; a subtype cannot weaken an inherited secret or required field. Reject cycles, conflicting definitions and impersonation of another type owner.
- **Issuers:** declare `Produces`, named `Requires` inputs, revocation class (`ttl-bound`, `explicit`, `verified`) and supported interaction kinds. `Discover` is a bounded pull for candidate metadata, never material; v1 has no discovery watch. `Issue` returns an issued lease or `Pending`; `Renew`, `Revoke` and `Observe` depend on supported behavior. Do not advertise renewable or verified revocation without the corresponding implementation. The host resolves issuer inputs and rejects dependency cycles before issuing.
- **Slots:** declare the names and types consumers actually support. The host may match an explicitly verified subtype to an accepted base; pass only the projection authorized for that slot. A schema or a matching claim is not permission to acquire, disclose or use material.

These seven types are the **closed canonical set for v1**. The SDK fixes their field names and formats when `pkg/credential` ships; plugins define other types only in their own namespace. All material travels on the protected channel, including the nonsecret fields in these schemas.

| Canonical type | Material fields and formats |
| --- | --- |
| `core.bearer/v1` | `token`: secret bearer text; do not assume it is a JWT. |
| `core.basic/v1` | `username`: text; `password`: secret text. |
| `core.x509/v1` | `certificate_chain`: leaf-first PEM certificate chain; `private_key`: matching secret PEM key. |
| `core.ssh-key/v1` | `private_key`: secret OpenSSH private key. |
| `core.ssh-cert/v1` | `certificate`: OpenSSH user certificate; `private_key`: matching secret OpenSSH key. |
| `core.oauth-token-set/v1` | `access_token` and optional `refresh_token`: secret token text; `token_type`: OAuth token type. Never automatically project this type to `core.bearer/v1`. |
| `core.opaque/v1` | `value`: secret bytes. A slot must accept this type explicitly; it is not a wildcard. |

A privilege tier, if declared, is an ordinal on the issuer's own named scale. The host may display it and order candidates from the same issuer on the same scale, never compare tiers across issuers or use them for authorization.

A lease envelope distinguishes **expires at a timestamp**, **unknown until rejected**, and **static**. No timestamp sentinel stands for the other two. It carries optional `renew_after`, `renewable`, maximum TTL where applicable, issuer identity, an opaque lease handle, revision, revocation class and `parent_leases`: the handles of all direct input leases, empty for a root. A timestamp is an upper bound for serving material; it does not prove validity until then. Renew-after is a scheduling hint, not a promise of renewal. Reject results outside the authorized TTL or target rather than changing what the issuer claims happened.

## Author experience

These Go sketches show the accepted design, not runnable examples for v0.24.0. Each is an independent registration function. The plugin entrypoint supplies its real catalog, profile loader or native service, checks the returned error and serves only after all registrations succeed, as in [`tools.RegisterPlugin`][toolreg] and [`sdk.RegisterResourcePlugin`][resourceplugin]. The small Go interfaces below describe a provider's native dependencies; the SDK does not implement those providers.

### Consume one slot in a managed HTTP client

Keep the source, not the token. `SourceFor` gives access only to the named slot for the admitted generation. `Get` during construction makes a missing binding or required interaction visible to the start caller. The transport gets the current lease for each request; it never puts it in the profile.

```go
package consumer

import (
    "context"
    "net/http"

    "github.com/omniviewdev/plugin-sdk/pkg/credential"
    "github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
    resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
    "github.com/omniviewdev/plugin-sdk/pkg/types"
)

func Register(p *sdk.Plugin, load func(context.Context) ([]types.Connection, error),
    catalog func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error),
) (*resourcev2.Controller[http.Client], error) {
    opts := credential.PluginOpts{Slots: []credential.Slot{{
        Name: "api", Accepts: []string{"core.bearer/v1"},
    }}}
    if err := credential.RegisterPlugin(p, opts); err != nil {
        return nil, err
    }
    cfg := resourcev2.Config[http.Client]{Catalog: catalog, Lifecycle: &resourcev2.Lifecycle[http.Client]{
        LoadConnections: load,
        CreateClient: func(ctx context.Context, _ types.Connection) (*http.Client, error) {
            source, err := credential.SourceFor(ctx, "api")
            if err != nil { return nil, err }
            if _, err := source.Get(ctx); err != nil { return nil, err }
            transport := credentialhttp.NewBearerTransport(source, "https://api.example.test")
            return &http.Client{Transport: transport}, nil
        },
        DestroyClient: func(_ context.Context, client *http.Client) error {
            client.CloseIdleConnections()
            return nil
        },
    }}
    c, err := resourcev2.NewController(cfg)
    if err != nil { return nil, err }
    sdk.RegisterResourcePlugin(p, c)
    return c, nil
}
```

The entrypoint owns `c.Close()`. The HTTP adapter owns its underlying transport, implements `CloseIdleConnections` and attaches credentials only to the admitted HTTPS origin. It is the only adapter in the SDK core module and needs only the standard library beyond the credential API. The host owns refresh. Long-lived clients can watch for replacements after startup; cancel the watch on retirement, not at the start RPC's deadline.

The source has three operations:

| Operation | Contract |
| --- | --- |
| `Get(ctx) (Lease, error)` | Return the current authorized lease from the host's single cache; do not retain a second token snapshot in the adapter. |
| `Invalidate(ctx, lease, reason) error` | Report **which revision** the target rejected and a closed reason, not a response body. Coalesce concurrent rejections into at most one refresh. A late rejection must not evict its replacement. |
| `Watch(ctx) (ReplacementStream, error)` | Notify the consumer of replacements. The notification contains a revision/status, never material. The stream's **first** notification is the current revision at subscription time, so a replacement made between an earlier `Get` and the subscription is not missed: compare it with the revision in hand and call `Get` if it differs. Call `Get` for each later replacement; also do so after a missed update. Cancel or close the stream on retirement. |

An adapter may retry an operation once, only if safe to replay. Call `Invalidate` with the exact lease used, only on evidence that the target rejected **that credential**. An authorization denial or a network failure is not that evidence.

| Adapter | Hook that reports rejection to `Invalidate` |
| --- | --- |
| HTTP `RoundTripper` (core) | Inspect the authenticated request's response for rejection, such as an `invalid_token` challenge from the admitted origin. |
| client-go `WrapTransport` | Wrap the API request/response and report an authentication rejection after sending the lease, not a Kubernetes authorization denial. |
| Cloud SDK, e.g. `aws.CredentialsProvider` | Associate the signed request with its lease and inspect the service error in response middleware for expired or invalid credentials. Retrieval alone cannot see that response. |
| Registry helper | Pair the helper with the registry client's challenge/response handler. Report a rejected login or authenticated request, not the initial anonymous challenge. |
| `ssh.AuthMethod` | Pair the method with the client's handshake result. Report a verified server's rejection of the attempted credential, not a dial or host-key verification failure. |

The last four adapters live in the consuming plugin first. Move one to a shared module only when two plugins need the same adapter. The core [`go.mod`][deps] already requires go-plugin, gRPC/protobuf and OpenTelemetry; it does not list client-go, a cloud SDK, a registry client or `golang.org/x/crypto` for SSH. Version 1 adds none of those dependencies.

### Derive a registry login without interaction

The registry issuer gets one named input, not the user's credential inventory. In the sketches `OneCandidate` builds a metadata-only `Discover` for a fixed target. `Issued` builds the issuer's result; the host records actual input dependencies and stamps the consumer envelope. `ProviderError` retains cancellations and maps native failure to a reviewed code, without carrying native text.

```go
package registryissuer

import (
    "context"
    "time"

    "github.com/omniviewdev/plugin-sdk/pkg/credential"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

// Registry is configured for this registry, not an endpoint supplied by a caller.
type Registry interface {
    Login(context.Context, credential.Material) (user, password []byte, expires time.Time, err error)
}

func Register(p *sdk.Plugin, registry Registry) error {
    issuer := credential.Issuer{
        ID: "registry-login", Produces: "core.basic/v1", Revocation: credential.TTLBound,
        Requires: []credential.Slot{{Name: "cloud", Accepts: []string{"aws.sigv4/v1"}}},
        Discover: credential.OneCandidate("release", "registry.example.test"),
        Issue: func(ctx context.Context, req credential.IssueRequest) (credential.IssueResult, error) {
            cloud, err := req.Input(ctx, "cloud")
            if err != nil { return nil, err }
            user, password, expires, err := registry.Login(ctx, cloud.Material)
            if err != nil { return nil, credential.ProviderError(err) }
            return credential.Issued(credential.Basic(user, password), credential.Until(expires)), nil
        },
    }
    return credential.RegisterPlugin(p, credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
}
```

The consumer receives only the registry login. This issuer has no `Renew`; a new exchange is **re-issue**, not extension of the original grant.

### Request a device-code sign-in

Only the user-facing code and verification URI go to the host's trusted sign-in surface. The IdP's device polling code is issuer-private. `Prompt` acknowledges presentation, not completion of sign-in. Return a continuation rather than waiting in the start call.

```go
package deviceissuer

import (
    "context"
    "time"

    "github.com/omniviewdev/plugin-sdk/pkg/credential"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

type Challenge struct {
    VerificationURI, UserCode string
    DeviceCode []byte
    Interval time.Duration
}
type IdP interface {
    Begin(context.Context, string) (Challenge, error)
    Poll(context.Context, []byte) (token []byte, expires time.Time, waiting bool, next time.Duration, err error)
}

func Register(p *sdk.Plugin, idp IdP) error {
    issue := func(ctx context.Context, req credential.IssueRequest) (credential.IssueResult, error) {
        handle := req.PendingHandle
        if len(handle) == 0 {
            if req.Silent { return nil, credential.ErrInteractionRequired }
            c, err := idp.Begin(ctx, req.OperationID)
            if err != nil { return nil, credential.ProviderError(err) }
            _, err = req.Prompt(ctx, credential.DeviceCode{VerificationURI: c.VerificationURI, UserCode: c.UserCode})
            if err != nil { return nil, err }
            return credential.Pending{Handle: c.DeviceCode, RetryAfter: c.Interval}, nil
        }
        token, expires, waiting, next, err := idp.Poll(ctx, handle)
        if err != nil { return nil, credential.ProviderError(err) }
        if waiting { return credential.Pending{Handle: handle, RetryAfter: next}, nil }
        return credential.Issued(credential.Bearer(token), credential.Until(expires)), nil
    }
    return credential.RegisterPlugin(p, credential.PluginOpts{Issuers: []credential.Issuer{{
        ID: "device", Produces: "core.bearer/v1", Revocation: credential.TTLBound,
        Interaction: []credential.PromptKind{credential.KindDeviceCode},
        Discover: credential.OneCandidate("account", "api.example.test"), Issue: issue,
    }}})
}
```

### Resume an approval without holding an RPC open

The external service owns the approval. The host seals its opaque ticket, schedules the next call and returns it to the same issuer. Neither a plugin restart nor resuming the call should submit another approval. Use the host operation ID as the upstream idempotency key.

```go
package approvalissuer

import (
    "context"
    "time"

    "github.com/omniviewdev/plugin-sdk/pkg/credential"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

type Approver interface {
    Submit(ctx context.Context, operationID string) (ticket []byte, next time.Duration, err error)
    Check(context.Context, []byte) (token []byte, expires time.Time, approved bool, next time.Duration, err error)
}

func Register(p *sdk.Plugin, approver Approver) error {
    issue := func(ctx context.Context, req credential.IssueRequest) (credential.IssueResult, error) {
        if len(req.PendingHandle) == 0 {
            if req.Silent { return nil, credential.ErrInteractionRequired }
            ticket, next, err := approver.Submit(ctx, req.OperationID)
            if err != nil { return nil, credential.ProviderError(err) }
            return credential.Pending{Handle: ticket, RetryAfter: next}, nil
        }
        token, expires, approved, next, err := approver.Check(ctx, req.PendingHandle)
        if err != nil { return nil, credential.ProviderError(err) } // Includes denial or an expired ticket.
        if !approved { return credential.Pending{Handle: req.PendingHandle, RetryAfter: next}, nil }
        return credential.Issued(credential.Bearer(token), credential.Until(expires)), nil
    }
    return credential.RegisterPlugin(p, credential.PluginOpts{Issuers: []credential.Issuer{{
        ID: "approved-access", Produces: "core.bearer/v1", Revocation: credential.TTLBound,
        Interaction: []credential.PromptKind{credential.KindApprovalPending},
        Discover: credential.OneCandidate("approved-session", "api.example.test"), Issue: issue,
    }}})
}
```

### Import a type and propose a connection

This importer accepts one pasted `.netrc` stanza for a known registry. It refuses other hosts and formats. The base supplies required `username` and secret `password` fields; the subtype adds a fixed target. A draft key is local to one import. Only the host stores material, previews safe draft metadata and applies the binding after confirmation.

```go
package registrytype

import (
    "bytes"
    "context"

    "github.com/omniviewdev/plugin-sdk/pkg/credential"
    "github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

const typeID = "registry.robot-basic/v1"
const host = "registry.example.test"

func validate(_ context.Context, m credential.Material) error {
    if string(m["registry"]) != host || !bytes.HasPrefix(m["username"], []byte("robot-")) ||
        len(m["username"]) <= len("robot-") || len(m["password"]) == 0 {
        return credential.ErrInvalidMaterial
    }
    return nil
}

func importStanza(ctx context.Context, req credential.ImportRequest) (credential.ImportResult, error) {
    f := bytes.Fields(req.Document)
    if len(f) != 6 || string(f[0]) != "machine" || string(f[1]) != host ||
        string(f[2]) != "login" || string(f[4]) != "password" {
        return credential.ImportResult{}, credential.ErrInvalidMaterial
    }
    m := credential.Basic(f[3], f[5])
    m["registry"] = []byte(host)
    if err := validate(ctx, m); err != nil { return credential.ImportResult{}, err }
    return credential.ImportResult{
        Credentials: []credential.CredentialDraft{{Key: "robot", Type: typeID, Label: "Registry robot", Material: m}},
        Connections: []credential.ConnectionDraft{{Plugin: "images", Label: "Release registry",
            Endpoint: "https://" + host, Slots: map[string]string{"registry": "robot"}}},
    }, nil
}

func Register(p *sdk.Plugin) error {
    return credential.RegisterPlugin(p, credential.PluginOpts{Types: []credential.Type{{
        ID: typeID, Extends: "core.basic/v1", Validate: validate, Import: importStanza,
        Fields: []credential.Field{{Name: "registry", Required: true, Format: "hostname"}},
    }}})
}
```

A Kubernetes importer could similarly split an inline kubeconfig into credential drafts and cluster connection drafts. Importing must not execute a helper, resolve an external secret path, start a connection or infer consent. Reject unsupported forms instead. Material returned to the trusted host by `Import` must never appear in the preview sent to UI code.

## Wire

### Bind and negotiate

There are two useful precedents, with different versions:

1. **Host connections:** the host dispenses [`lifecycle.Plugin`; its `GRPCClient` retains the broker][lifecycleplugin]. [`GetInfo`][getinfo] advertises [`hostconnections.Version = 2`][hostops]. [`Client.ServeHostConnections`][hcclient] allocates `NextId`, runs `AcceptAndServe`, registers the bounded callback server, waits for readiness and calls [`PluginLifecycle.BindHostServices`][lifecycleproto]. The helper sends its exact version and checks the echoed version; it does not itself call `GetInfo`. The [plugin handler][hcbind] rejects a wrong version, zero broker ID, unavailable broker or rebind; it dials the ID, installs the connection once and echoes the version. [Versions 1 and 3 are rejected][hctest].
2. **Activity:** [`lifecycle.Plugin.GRPCServer`][lifecycleplugin] also registers a *separate service* from the [activity package][activityproto]. [`Client.ServeActivities` / `activityBindingServer.Bind`][actserver] use a new broker ID, a host server, a plugin dial and an exact echoed [`activity.Version = 1`][activitybind]. Activity does not add an activity field to `BindHostServicesRequest`. Both helpers return an idempotent stop function. The call context bounds binding, not the accepted server's lifetime; retire the process after an uncertain bind. [`Plugin.Serve`][serve] closes the plugin-side bindings at shutdown.

Version 1 uses this sequence for `credential`:

1. Register `credential.RegisterPlugin(p, PluginOpts{…})` before `Serve`. It installs one go-plugin transport named `credential`, an immutable declaration inventory and a process-local credential binding shared with the SDK's hook adapters. On the host, supply the matching client transport in the go-plugin set. As in [`tools.Plugin.GRPCServer` / `GRPCClient`][toolreg], one side registers the service and the other constructs its client. Add `credential` to the [SDK capability parser/backend list][capnames] and [manifest backend detection][manifest]. An issuer-only plugin need not register resources.
2. The host checks the lifecycle capability snapshot for `credential`. Only if advertised does it dispense the matching transport and send the **metadata-only** `Negotiate`: exact credential version `1` and host-supported features. The plugin returns the same version and its features. Negotiate `credential.material.v1` and the relevant roles/operations, including callback and prompt support, before use in either direction. Do not append a trait to the existing [closed resource feature list][features].
3. Install the new package's `CredentialBinding` beside lifecycle, as with activity. After bilateral advertisement, `ServeCredentials` starts a **separate** bounded host callback server using `NextId`/`AcceptAndServe`. Call `Bind(version, broker_id, channel_authenticated)` and check the exact echoed version. Bind once per process; close at retirement; retire on ambiguous acceptance. Do not reuse the activity or host-connections broker ID, grant or binding.
4. The host sets `channel_authenticated` true only for mutually authenticated TLS with the intended plugin. Before accepting material, the SDK credential server independently reads `peer.FromContext(ctx)` and requires `credentials.TLSInfo` with a nonempty verified chain **before decoding**, as [`relatedUnary`][peercheck] does. Require both the positive bind indication and the verified peer; if either is absent or fails, exchange no material. This includes type/import calls and the brokered callback path.
5. The host sends source references for admitted connection/slot bindings on the credential service, not in resource requests. The SDK snapshots these into the local generation context when constructing a client. This requires explicit integration: [`startSlotLocked`][generation] creates a child of the controller context and copies a `Session`, not arbitrary start-RPC context values; [`startClient`][startctx] constructs the hook context. Installing a value only in an incoming gRPC interceptor would not work.
6. Now a plugin may call the bound host service with an opaque scoped source, or the host may call a declared type or issuer operation. Discovery and binding are not permission to issue, disclose or prompt. Recheck authorization and binding revision at delivery, including after an upstream call.

### Version 1 package and contracts

`proto/v1/credential/{credential,binding,host}.proto` share `omniview.sdk.credential.v1`; Go authors use `pkg/credential`, not generated messages. The following sketches form one package. `version` must equal 1 on each outer frame in either direction, including stream replies. Protocol version, type version and lease revision are independent. Feature negotiation admits behavior; it never relaxes byte-level admission.

```proto
syntax = "proto3";
package omniview.sdk.credential.v1;
option go_package = "github.com/omniviewdev/plugin-sdk/proto/v1/credential;credentialpb";
import "google/protobuf/duration.proto";
import "google/protobuf/empty.proto";
import "google/protobuf/timestamp.proto";

// Host -> plugin. AttachSources is SDK plumbing, not a plugin author callback.
service CredentialPlugin {
  rpc Negotiate(Features) returns (Features);
  rpc Declarations(Version) returns (Inventory);
  rpc AttachSources(SourceSet) returns (Version);
  rpc Validate(TypedMaterial) returns (Version);
  rpc Describe(TypedMaterial) returns (Description);
  rpc Import(ImportRequest) returns (ImportDrafts);
  rpc Discover(DiscoveryRequest) returns (Candidates);
  rpc Issue(IssueRequest) returns (IssueResult);
  rpc Renew(LeaseOperation) returns (IssueResult);
  rpc Revoke(LeaseOperation) returns (Observation);
  rpc Observe(LeaseOperation) returns (Observation);
}
// Host -> plugin, served beside lifecycle; plugin dials the offered broker ID.
service CredentialBinding { rpc Bind(BindRequest) returns (Version); }
// Plugin -> host, on the brokered backchannel. Only the host resolves refs.
service CredentialHost {
  rpc Get(SourceRequest) returns (LeaseReply);
  rpc Invalidate(Rejection) returns (Version);
  rpc Watch(SourceRequest) returns (stream Replacement);
  rpc Prompt(PromptRequest) returns (PromptReply);
}
message Version { uint32 version = 1; }
message Features { uint32 version = 1; repeated string features = 2; }
message BindRequest { uint32 version = 1; uint32 broker_id = 2; optional bool channel_authenticated = 3; }
message Slot { string name = 1; repeated string accepts = 2; }
message Field { string name = 1; bool secret = 2; bool required = 3; string format = 4; bool multiline = 5; }
message Type { string id = 1; optional string extends = 2; repeated Field fields = 3; bool imports = 4; bool describes = 5; }
message Issuer {
  string id = 1; string produces = 2; repeated Slot requires = 3; string revocation_class = 4;
  repeated string interaction_kinds = 5; bool renews = 6; bool revokes = 7; bool observes = 8;
}
message Inventory { uint32 version = 1; repeated Type types = 2; repeated Issuer issuers = 3; repeated Slot slots = 4; }
message Claim { string kind = 1; string value = 2; }
message PrivilegeTier { string scale = 1; uint32 ordinal = 2; }
message Metadata {
  string type_id = 1; string identity_label = 2; PrivilegeTier privilege_tier = 3;
  string provenance = 4; repeated Claim target_claims = 5;
}
message Material { map<string, bytes> fields = 1; }
message TypedMaterial { uint32 version = 1; string type_id = 2; Material material = 3; }
message Description { uint32 version = 1; Metadata metadata = 2; }
message ImportRequest { uint32 version = 1; string type_id = 2; bytes document = 3; }
message CredentialDraft { string local_key = 1; Metadata metadata = 2; Material material = 3; }
message ConnectionDraft { string plugin = 1; string label = 2; string endpoint = 3; map<string,string> slot_draft_keys = 4; }
message ImportDrafts { uint32 version = 1; repeated CredentialDraft credentials = 2; repeated ConnectionDraft connections = 3; }
message DiscoveryRequest { uint32 version = 1; string issuer_id = 2; }
message Candidate { string issuer_key = 1; Metadata metadata = 2; }
message Candidates { uint32 version = 1; repeated Candidate candidates = 2; }
```

```proto
message Source { string slot = 1; bytes source_ref = 2; }
message SourceSet { uint32 version = 1; string connection_id = 2; uint64 binding_revision = 3; repeated Source slots = 4; }
message SourceRequest { uint32 version = 1; bytes source_ref = 2; }
message Rejection { uint32 version = 1; bytes source_ref = 2; bytes lease_handle = 3; uint64 revision = 4; string reason = 5; }
message IssueRequest {
  uint32 version = 1; string issuer_id = 2; string candidate_key = 3; string operation_id = 4;
  repeated Source inputs = 5; bool silent = 6; bytes pending_handle = 7; repeated Claim target = 8;
  google.protobuf.Duration max_ttl = 9; bytes protected_prompt_answer = 10;
}
message Expiry {
  oneof kind {
    google.protobuf.Timestamp expires_at = 1;
    google.protobuf.Empty unknown_until_rejected = 2;
    google.protobuf.Empty static_expiry = 3;
  }
}
message Issued {
  Material material = 1; Expiry expiry = 2; google.protobuf.Timestamp renew_after = 3;
  bool renewable = 4; bytes issuer_private_state = 5; google.protobuf.Duration max_ttl = 6;
}
message Pending { bytes handle = 1; google.protobuf.Duration retry_after = 2; }
message IssueResult { uint32 version = 1; oneof outcome { Issued issued = 2; Pending pending = 3; } }
message LeaseOperation {
  uint32 version = 1; string issuer_id = 2; bytes lease_handle = 3; uint64 revision = 4;
  bytes issuer_private_state = 5; string operation_id = 6; bool silent = 7; bytes pending_handle = 8;
  repeated Source inputs = 9; google.protobuf.Duration max_ttl = 10; bytes protected_prompt_answer = 11;
}
message Observation { uint32 version = 1; string outcome = 2; google.protobuf.Timestamp observed_at = 3; }
message IssuerRef { string plugin = 1; string issuer = 2; }
message Principal { string kind = 1; string id = 2; }
message HolderBinding { string method = 1; bytes public_key_thumbprint = 2; }
message Envelope {
  string type_id = 1; IssuerRef issuer = 2; bytes lease_handle = 3; uint64 revision = 4;
  Expiry expiry = 5; google.protobuf.Timestamp renew_after = 6; bool renewable = 7;
  google.protobuf.Duration max_ttl = 8; string revocation_class = 9; repeated bytes parent_leases = 10;
  optional string grant_id = 11; repeated Principal principal_chain = 12; optional string tenant = 13;
  string delivery_mode = 14; repeated string scope = 15; HolderBinding holder_binding = 16;
}
message LeaseReply { uint32 version = 1; Envelope envelope = 2; Material material = 3; }
message Replacement { uint32 version = 1; uint64 revision = 2; string status = 3; }
message DeviceCode { string verification_uri = 1; string user_code = 2; }
message OpenURL { string authorization_uri = 1; string loopback_session = 2; }
message Form { repeated Field fields = 1; }
message ApprovalPending {}
message PromptRequest {
  uint32 version = 1; string operation_id = 2;
  oneof kind { DeviceCode device_code = 3; OpenURL open_url = 4; Form form_mfa = 5; ApprovalPending approval_pending = 6; }
}
message PromptReply { uint32 version = 1; string disposition = 2; }
// Typed gRPC status detail; never carry material, free text, native errors or handles here.
message CredentialFailure { string code = 1; string slot = 2; IssuerRef suggested_issuer = 3; }
```

- `SourceSet` replaces the authorized slot set for one connection revision. Issue each `source_ref` for one authenticated process, connection, slot, binding revision and allowed target/grant. Reject a stale set, revoked reference, wrong caller or substitute lease. Never let a plugin select a credential by guessing its ID. For issuer inputs the host provides equivalent, operation-scoped source refs. A source ref is not issuer-private state.
- Register strict admission for **this new package**, on both servers and clients. Validate frame size, nesting, counts, field types, uniqueness, required presence, exact version and supported variants before native dispatch or use of returned bytes. Bound per-field material, imports, lists, pending work and watch queues. A generated protobuf decoder alone is not this policy (compare [`strictRoot`][strictroot] and [`decodeResource`][codec]).
- `delivery_mode` is an open enum with explicit `material` required in v1. Reserve `injected` and `identity`; do not deliver or reinterpret any unsupported mode. Define the envelope slots for `grant_id`, `principal_chain`, `tenant`, `scope` and holder binding **from the first descriptor**. Keep unused fields absent; negotiate their meaning before setting them. A protobuf `reserved` tag cannot later be used for a field, and silently dropping an unknown authority field is unsafe.
- Reserve the shape of `ACCESS_REQUIRED` with an optional suggested issuer now. A suggestion is a selectable, host-verified option, not a grant or permission to escalate. Reserve a later local helper surface for kubeconfig `exec`, AWS `credential_process` and registry credential helpers. It would authenticate the local caller, scope requests to authorized leases and inherit expiry/revocation. No external endpoint or unattended export is part of v1; do not embed material in those configuration files.

## Lifecycle and state machine

```mermaid
stateDiagram-v2
    [*] --> Unbound
    Unbound --> Issuing: authorized binding requested
    Issuing --> Active: lease accepted
    Issuing --> NeedsInteraction: user action required
    Issuing --> PendingApproval: approval submitted
    NeedsInteraction --> Issuing: authorized sign-in or challenge resume
    PendingApproval --> Issuing: resume with handle after RetryAfter
    Active --> Refreshing: renew-after or target rejection
    Refreshing --> Active: renewed or re-issued
    Refreshing --> NeedsInteraction: silent refresh cannot proceed
    Active --> Expired: no longer eligible to serve
    Refreshing --> Expired: no eligible lease remains
    Expired --> Issuing: authorized reacquisition
    Active --> Revoking: revoke requested
    Revoking --> Revoked: issuer meets the declared assurance
    Revoking --> RevokeUnverified: remote result unknown
    RevokeUnverified --> Revoked: subsequent issuer confirmation
```

- **Cache and identity.** Keep one host cache; scope entries to their authorization, credential, target and binding generation. Coalesce concurrent `Get`, timers and invalidations. Renew-in-place preserves the upstream grant/lease identity with a new revision. Re-issue creates a new lease and handle; supersede the old delivery. Neither changes the connection epoch while the binding is unchanged. A different binding **does** change client configuration identity, even A→B→A. It need not rename the user's connection ID.
- **Changing the binding.** A binding change is a host configuration change for that connection. Fence the old binding, invalidate its source references and retire/drain the native generation through the host's existing configuration-change path. Publish the new binding and issue fresh references before the next admitted start; the SDK attaches them to that generation as described in [Bind and negotiate](#bind-and-negotiate). Do not change [`SameConnectionClientConfig`][sameconfig] or rely on reapplying an identical overlay: [`StopConnection`][stop] can retire an unchanged profile. Use real provider readiness when deciding whether to restart.
- **Interaction.** `req.Prompt(ctx, …)` uses a host-owned surface for device code, HTTPS open-URL with a host-bound loopback response, form/MFA, or pending approval. Bind every challenge and response to an authorized issue/renew operation and issuer. In silent mode return typed `ErrInteractionRequired`; never open a browser, prompt on stdin or start a hidden sign-in. For a person or external approval, return `Pending{Handle, RetryAfter}`; the host seals the handle and calls the issuer again after the hint or user action. Bound attempts and total pending lifetime; cancellation, denial and timeout do not authorize issuance.
- **No blocked starts.** Propagate the earlier caller/acquisition deadline through `Get`, prompt submission and upstream calls. Return a typed status promptly for a pending start; do not keep `CreateClient` waiting for a person. Retain the pending operation separately from the failed/native start; resume only with fresh authorization. A user action may trigger a new start. Do not introduce `NeedsInteraction` or `PendingApproval` as `ConnectionStatusCode` readiness phases (compare [`GetConnectionStatus`][readiness]).
- **Stateless issuers.** The issuer may call an upstream service that holds state. It must not require a plugin-memory session map. The host seals opaque private issue/renew/pending state, bound to issuer, credential, operation and generation. Return it *only* to that issuer for resume, `Renew`, `Revoke` or `Observe`. Do not send it in the consumer envelope; replace it atomically on success. A host restart must not make a stale pending handle current again.
- **Observe reality.** A consumer's `Invalidate` reports actual target rejection. `Observe` reports the issuer's current upstream observation, including unknown/unavailable. Neither a binding row, a cached lease, an open watch, a nominal TTL nor a saved readiness flag proves remote liveness. Use native connection checks for connection health. An expired/denied/revoking lease must stop being served even when remote revocation cannot be proved.

Expose these states as **credential status codes** associated with the binding. For example, the UI can show `PENDING_APPROVAL` without receiving the ticket; `REVOKE_UNVERIFIED` must not look like confirmed revocation. The three actionable error codes below tell the user how to proceed. None is a new native connection readiness phase.

| Revocation class | Host action | What may be asserted |
| --- | --- | --- |
| `ttl-bound` | Stop delivery immediately. Honor a finite upstream expiry when present; a pasted static secret has `static` expiry and no deadline. | No remote kill switch. For a static secret the UI must say: “Deleting this credential here does not revoke it at the service.” Neither deletion nor a timer confirms upstream revocation. |
| `explicit` | Call `Revoke` with the issuer's private state and stop descendants from acquiring through it. | Record an acknowledged upstream revocation as such. A timeout or ambiguous reply is `RevokeUnverified`. |
| `verified` | Call `Revoke` and obtain an authoritative issuer `Observe` result. | `Revoked` requires confirmed invalidation. Otherwise retain `RevokeUnverified`; never restore delivery on uncertainty. |

## Security requirements

1. **Separate storage from presentation.** Store long-lived material and sealed issuer state only in the host's protected store or with its issuer. Plaintext may reach the authorized issuer, type handler or consuming adapter only for its job. Never persist live material in connection data (public **or private**), settings, drafts for display, consumer-managed files or a second consumer cache. Limit its in-memory lifetime; revocation cannot recall bytes already disclosed to a process.
2. **No secret egress to UI or observability.** No material, handles, provider responses, form answers or raw error text in UI return values, logs, error strings, events, traces, metrics, debug dumps or activity reports. Treat import documents as secret even before parsing. Use a trusted write-only host entry/prompt path for pasted input and MFA. Only the designated sign-in surface may render the short user-facing challenge; the device polling secret is never a display code. UI code gets safe metadata, status codes and host-authored text, never a read-back API for secrets.
3. **Admit errors, not sentences.** Only the credential service carries `CREDENTIAL_REQUIRED` (no eligible binding), `REAUTHENTICATION_REQUIRED` (sign-in required) or `ACCESS_REQUIRED` (grant/approval required). Use domain-qualified `ErrorInfo` and bounded, typed `CredentialFailure`; preserve cancellation and deadlines. Unknown details cannot grant access or supply instructions. Do not put provider prose in a status or its details.
   If `SourceFor` or `Get` fails during `CreateClient`, map the first two codes to resource `UNAUTHORIZED` and the third to `FORBIDDEN`. Both are [reviewed resource codes][domainerror]; [`wireStatus`][statuscodec] maps them to gRPC `Unauthenticated` and `PermissionDenied`, respectively. The host correlates the resource failure with the precise credential-plane status for the same binding and start. No new resource error code, status detail or readiness phase is needed.
4. **Bind to an authenticated principal.** Require mutually authenticated TLS on the primary and brokered channels with the intended peer/process. The host's bind indication and the credential server's own [peer TLS check][peercheck] are both required; neither can stand in for the other. Do not derive identity from caller-supplied plugin IDs, manifest strings, loopback location, diagnostic metadata or a broker ID alone. Do not downgrade to plaintext.
5. **Authorize each use.** Check consumer process, slot, binding revision, type, target, policy/grant, parent dependencies, maximum TTL and interaction mode. Fence a result after upstream calls and at every watch delivery. Reject untrusted claim values or labels in UI metadata and do not copy material into either. A privilege tier is not an authorization input. Do not let an issuer select arbitrary inputs or a consumer use parent handles to retrieve upstream material.
6. **Callbacks must be reentrant.** A host may be inside a plugin RPC when the same plugin calls `Get`. Its callback handler must need **no lock held by the host across that outbound call**. This includes connection load, profile save, watch refresh and start, and a plugin that is both issuer and consumer. Snapshot authorized state under a short lock, release before plugin calls, then fence before publishing. Do not require an already-started native client to authorize its own bootstrap. Discovery without a selected profile must not silently pick one ([`Controller.LoadConnections`][load]).
7. **Bound interaction and invalidate honestly.** Require explicit interactive intent and trusted, constrained destinations. Validate HTTPS origins and loopback state/redirects; never open arbitrary plugin URLs or run pasted commands. Stop serving on revocation or target rejection; an `Observe` failure is unknown, not success. Keep all parent dependencies for invalidation and reauthorization. Cache state never proves that the external connection or lease is live.

## Compatibility and rollout order

| Peers | Required outcome |
| --- | --- |
| New host, old plugin | No `credential` advertisement: do not dispense, negotiate, bind or call. Existing native authentication remains available; do not manufacture slots from the profile. A missing optional RPC can be `UNIMPLEMENTED` (compare [`UnimplementedPluginLifecycleServer.BindHostServices`][unimplemented]); it is not a version negotiation strategy. |
| Old host, new plugin | Without negotiation a required slot fails locally with `CREDENTIAL_REQUIRED`; a native start returns only resource `UNAUTHORIZED`. Never fall back to files, settings or a private overlay. An old parser may ignore the name in a mixed manifest ([`PluginMeta`][manifest], [`Validate`][manifestvalidation]); v1 does not promise install-time refusal. |
| Both support `credential`, exact versions differ | Fail the capability explicitly before material, type import, callback use or prompting. No range negotiation, stripping unknown fields or probing older message shapes. |
| Both support the same version | Enable only mutually advertised features, independently per process and role. A successful handshake is not an access decision. Unrelated capabilities are unchanged. |

1. **Host first.** Release host support for the `credential` capability name, exact negotiation and bind, protected storage, policy, cache, interaction, safe statuses, configuration fencing and teardown. To old plugins this is an unused optional capability. The host may link a new SDK before any plugin requires it.
2. **Then participating plugins.** Rebuild opt-in plugins and add only `credential` to the manifest's capability list. There is no new manifest block: the peers negotiate roles and required slots fail closed at runtime. Keep old native-only plugins working; migration is user-authorized import, bind and confirmation, not copying secrets into an overlay.
3. **Later, separately breaking.** Only after old users and plugins can migrate, consider removing `Connection` private data and its [accessors][privatemap]/[constructor options][connopts], `LastRefresh`, `ExpiryTime`, `IsAuthed` and the private overlay path ([`Connection`][connection], [`IsAuthed`][isauthed], [overlay transport][overlaywire]). Audit non-credential private configuration first. Version 1 neither removes these APIs nor changes resource wire 3 to carry credentials.

## Implementation slices

Each slice is one reviewed pull request, in this order. Do not tag a release until slice 4 is in.

1. Add the proto package, generated code, strict admission, and version and feature negotiation.
2. Add the `pkg/credential` author API and the plugin-side server for types and issuers.
3. Bind the host callback, add `Source` and `SourceFor`, and attach source references per generation in the resource controller.
4. Ship the standard-library HTTP adapter and the public `credentialtest` harness.
5. Implement the host outside this repository.

## Testing

Ship a public `credentialtest` harness: a fake host using the real admission/cache contracts, a fake clock and scripted prompts, issuer outcomes and target rejections. Mount a provider or consumer, bind named slots, advance time, inspect only safe status and assert the exact number of issue/renew/revoke calls. A plugin author should not need gRPC, a keychain, a browser or sleep-based tests. Precedents are [`exectest.Mount` / `WithClock`][exectest], [`timeutil.NewFakeClock` / `Advance`][clock] and [`settingstest.StubProvider`][settingstest]; these test exec, timing and settings respectively, not credential exchange.

| Exercise | Assert |
| --- | --- |
| Cold start, ten concurrent gets, timer and rejection | One issue/refresh for an admitted key; stale rejection does not rotate the replacement. Reject expired results, no unsafe replay, no native client rebuild on renewal. |
| A→B→A rebind, retire during issue or watch | Late results and old source refs cannot obtain the new binding's material. A slot mismatch or revocation of **any** input in `parent_leases` fails closed. |
| Silent, device, approval and cancellation | No UI in silent mode. The start returns before its deadline. Resume once with sealed state after process restart; denial, stale tickets and prompt failure never become success. |
| TTL-bound, explicit and verified revocation | Stop local delivery immediately. Static deletion warns that service access may remain. A timer, unknown observation, offline issuer or lost receipt cannot confirm remote revocation. |
| Load/save/watch/start reentry | Serve `Get` while the host is waiting on each outbound path, including same-plugin issuance. Bounded completion, no self-deadlock, no implicit native start. |
| Secret canaries and hostile peers | Inspect captured UI responses, errors/status details, logs/events/spans, persisted profiles and draft previews. No input, lease bytes, prompt answers or handles escape. A true bind with no verified peer, or a verified peer with a false bind, delivers nothing. Reject wrong principals, oversized frames, unknown tags and mismatched versions on requests **and replies**. |
| Old/new peer pairs and start failures | No bind without prior advertisement or fallback through private data. A resource start returns only `UNAUTHORIZED` or `FORBIDDEN` for the three credential failures; only the credential plane distinguishes the precise reason. Test real broker lifetime and retirement after an uncertain bind separately from in-process author tests. |

## Alternatives considered

| Alternative | Why not |
| --- | --- |
| Put material in the connection overlay | The [current overlay][overlaywire] is configuration, not a live source. Rotation would alter [client configuration identity][sameconfig], recreate clients and leave more copies of the secret. |
| Let every plugin implement refresh | Each cache would decide independently when to prompt, retry and discard stale material. A registry rejection could reissue cloud keys repeatedly; no one could stop all deliveries on revoke. |
| Put every provider into the host | The host would need every cloud, registry and secrets-manager protocol. Types and issuers let providers supply their own exchanges while keeping trust decisions in one place. |
| Negotiate version ranges | An older reader cannot know whether an unknown authority field narrows scope or changes the recipient. [Strict admission][strictfields] and [exact version checks][exact] already reject that assumption. Negotiate exact contracts plus features, not “close enough”. |

## Decisions for version 1 and what stays open

- **Canonical types:** The [seven core schemas](#model-and-terms) are the closed v1 set; the shipping SDK fixes their fields and formats. No automatic OAuth token-set projection to bearer.
- **Privilege tier:** An issuer may declare an ordinal in its own named scale. Use it for display and for ordering candidates within that issuer and scale, never for authorization.
- **Discovery:** `Discover` is a bounded pull, with no discovery watch. `Source.Watch` is for replacements of an authorized lease.
- **Manifest and refusal:** Add only the `credential` capability name, no new manifest block. Release the host first, negotiate at runtime and fail an unnegotiated required slot with `CREDENTIAL_REQUIRED`.
- **Strict wire:** This capability adds a package and defines the reserved envelope fields in its first descriptor; SDK-wide [strict-wire evolution][strictfields] is outside v1.
- **Authenticated bind:** The host sets `channel_authenticated` true only for mutually authenticated TLS; the credential server also verifies the gRPC peer's TLS chain as in [`relatedUnary`][peercheck]. Either check failing means no material.
- **Binding changes:** The host retires that connection's generation through its configuration-change path and supplies fresh source refs before the next admitted start. The SDK attaches them per generation at [construction][generation], without changing profile equality.
- **Native start errors:** For `SourceFor` or `Get` failures in `CreateClient`, return existing resource `UNAUTHORIZED` for credential/reauthentication required and `FORBIDDEN` for access required ([allowlist][domainerror], [codec][statuscodec]). The host correlates that error with the binding's precise credential-service status; v1 adds no resource code or detail.
- **Revocation and parentage:** A pasted static secret is `ttl-bound` with `static` expiry; the UI must distinguish local deletion from revocation at the service. `parent_leases` records every direct input so the host can fence all dependencies.
- **Adapters:** Only the standard-library HTTP adapter ships in the core module. The [client-specific rejection hooks](#consume-one-slot-in-a-managed-http-client) live in consuming plugins first, in a shared module only when two plugins need the same adapter; [`go.mod`][deps] need not gain client-go, cloud SDK, registry or SSH dependencies.

### Still open

- Install-time refusal for older hosts belongs to the SDK's separate manifest-versioning work. Version 1 relies on [release order and runtime refusal](#compatibility-and-rollout-order).
- The SDK-wide rule for evolving strict authority-bearing messages remains open. An older [strict reader][strictfields] rejects a newly sent unknown field even when protobuf calls it optional.

[hooks]: ../pkg/resource/v2/provider_options.go#L77-L141
[load]: ../pkg/resource/v2/controller_inventory.go#L12-L40
[controller]: ../pkg/resource/v2/controller.go#L77-L93
[start]: ../pkg/resource/v2/controller_lifecycle.go#L235-L317
[withconn]: ../pkg/resource/v2/controller_lifecycle.go#L90-L132
[readiness]: ../pkg/resource/v2/controller_lifecycle.go#L431-L477
[health]: ../pkg/resource/v2/controller_lifecycle.go#L480-L521
[connection]: ../pkg/types/connection.go#L75-L135
[privatemap]: ../pkg/types/connection.go#L137-L156
[connopts]: ../pkg/types/connection.go#L184-L216
[expirydefault]: ../pkg/types/connection.go#L12-L15
[newconn]: ../pkg/types/connection.go#L218-L270
[isauthed]: ../pkg/types/connection.go#L179-L182
[overlaywire]: ../pkg/resource/v2/plugin/connection_overlay.go#L17-L59
[overlayread]: ../pkg/resource/v2/plugin/ancillary_connections.go#L46-L74
[overlay]: ../pkg/resource/v2/controller_inventory.go#L136-L165
[sameconfig]: ../pkg/resource/v2/connection_copy.go#L20-L32
[stage]: ../pkg/resource/v2/controller_inventory.go#L266-L302
[applyinventory]: ../pkg/resource/v2/controller_inventory.go#L167-L232
[setting]: ../settings/setting.go#L12-L145
[settingvalue]: ../settings/provider.go#L350-L376
[settingwire]: ../pkg/v1/settings/utils.go#L124-L163
[manifest]: ../pkg/config/meta.go#L22-L120
[manifestvalidation]: ../pkg/config/connections.go#L70-L96
[capnames]: ../pkg/types/capability.go#L9-L71
[newplugin]: ../pkg/sdk/plugin.go#L72-L160
[toolreg]: ../pkg/v1/tools/plugin.go#L54-L90
[register]: ../pkg/sdk/plugin.go#L164-L203
[serve]: ../pkg/sdk/plugin.go#L242-L325
[processversion]: ../pkg/sdk/plugin.go#L31-L34
[getinfo]: ../pkg/v1/lifecycle/server.go#L44-L59
[hostops]: ../pkg/v1/hostconnections/hostconnections.go#L17-L119
[hcserver]: ../pkg/v1/hostconnections/server.go#L18-L53
[activityproto]: ../proto/v1/activity/activity.proto#L1-L9
[activitybind]: ../pkg/activity/transport.go#L21-L61
[strictroot]: ../pkg/resource/v2/plugin/transport.go#L28-L43
[codec]: ../pkg/resource/v2/plugin/codec.go#L31-L113
[strictfields]: ../pkg/resource/v2/plugin/wire.go#L81-L188
[exact]: ../pkg/resource/v2/plugin/wire_contract.go#L9-L49
[resourceclient]: ../pkg/resource/v2/plugin/client.go#L24-L56
[wireversion]: ../pkg/resource/v2/domain.go#L12-L13
[features]: ../pkg/resource/v2/features.go#L45-L97
[domainerror]: ../pkg/resource/v2/errors.go#L14-L105
[statuscodec]: ../pkg/resource/v2/plugin/codec.go#L115-L258
[timeout]: ../pkg/resource/v2/acquisition_timeout.go#L11-L50
[startctx]: ../pkg/resource/v2/controller_lifecycle.go#L194-L232
[acquire]: ../pkg/resource/v2/controller_acquisition.go#L220-L245
[acqctx]: ../pkg/resource/v2/controller_acquisition.go#L33-L52
[hcbind]: ../pkg/v1/lifecycle/server.go#L97-L120
[actserver]: ../pkg/v1/lifecycle/activity.go#L20-L104
[peercheck]: ../pkg/resource/v2/plugin/related_read.go#L74-L95
[resourceplugin]: ../pkg/sdk/plugin.go#L333-L345
[lifecycleplugin]: ../pkg/v1/lifecycle/plugin.go#L23-L41
[hcclient]: ../pkg/v1/lifecycle/client.go#L73-L147
[lifecycleproto]: ../proto/v1/lifecycle/lifecycle.proto#L11-L51
[hctest]: ../pkg/v1/lifecycle/hostconnections_test.go#L13-L25
[generation]: ../pkg/resource/v2/controller_lifecycle.go#L320-L342
[stop]: ../pkg/resource/v2/controller_lifecycle.go#L393-L429
[unimplemented]: ../proto/v1/lifecycle/lifecycle_grpc.pb.go#L149-L154
[exectest]: ../pkg/v1/exec/exectest/harness.go#L17-L95
[clock]: ../pkg/utils/timeutil/fake_clock.go#L15-L93
[settingstest]: ../settings/settingstest/stub.go#L11-L35
[deps]: ../go.mod#L8-L59
