# Let plugins issue and consume credentials

**Status: accepted version 1 design; [SDK slices 1–4](#implementation-slices) implemented, and extended in [v0.31.0, v0.35.0, v0.42.0 and v0.43.0](#extending-version-1). Host implementation remains separate.**

[Documentation home](README.md) · [Capabilities](capabilities.md) · [Native connections](connections.md) · [Resource contracts](resource-v2-contracts.md)

## Status and scope

Add one backend capability, `credential`. A plugin can define a credential type, issue credentials, consume credentials, or combine those roles. The host owns selection, grants, storage, the lease cache and interaction with the user. The provider still owns its native client and talks to its own backend.

The baseline below is SDK **v0.24.0**. The SDK now supplies the wire contract, [author API](../pkg/credential), authenticated callback bind, plugin and host transports, generation-bound sources, the [HTTP adapter](../pkg/credential/credentialhttp) and the [author test harness](../pkg/credential/credentialtest). The host still has to implement authorization, interaction and the lease cache. Resource messages, `types.Connection` and `CreateClient` are unchanged. A declaration neither grants access between plugins nor exposes secrets to the frontend.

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
| Installation vs. registration | [`PluginMeta.Load` / `HasBackendCapabilities`][manifest] decode manifest strings and recognize a fixed set of backend names. [`ParseCapability`][capnames] returns false for unknown names; [`PluginMeta.Validate`][manifestvalidation] checks connection and theme declarations without rejecting unrelated capability names. [`sdk.NewPlugin`][newplugin] reads the installed manifest, checks its ID and installs settings. [`tools.RegisterPlugin`][toolreg] constructs a manager and installs its transport via [`Plugin.RegisterCapability`][register]. Registration is before `Serve`, not authorization. |
| Process discovery | [`Plugin.Serve`, `effectiveProtocolVersion` and `registerLifecycle`][serve] install lifecycle and serve one go-plugin `VersionedPlugins` set. The effective process protocol defaults to [`CurrentProtocolVersion = 1`][processversion]. Lifecycle snapshots the sorted registered keys **before** adding itself. [`Server.GetCapabilities` / `GetInfo`][getinfo] report that snapshot and protocol information, not grants or feature ranges. |
| Existing callbacks | [`hostconnections.Service` / `Binding.Context`][hostops] bind delegated resource operations to an owner, route and invocation token. [`RegisterServer`][hcserver] admits the request before dispatch. This is not a secret/material callback. [`ActivityBinding` / `ActivityReporter`][activityproto] are a separate bind and a process-scoped reporting service; [`activity.Binding`][activitybind] does not use connection grants. See [both broker paths](#bind-and-negotiate). |
| Authority-bearing wire | [`strictRoot`][strictroot] selects the resource, tools, host-connections and specific utility roots; *not every protobuf in the SDK is strict*. [`strictCodec.Unmarshal`][codec] checks selected bytes before generated decoding. [`wireMessage.admitField`][strictfields] refuses unknown fields and duplicate singular/oneof selections. [`admitResourceContractVersion`][exact] refuses missing or unequal resource versions; [`Client.call`][resourceclient] also checks the reply. [`WireVersion`][wireversion] is 5. [`ValidateFeatures`][features] rejects unknown resource traits. |
| Errors | [`ResourceOperationError`, `NewError`, `ErrorCode` and `IsErrorCode`][domainerror] separate reviewed codes and public text from the local `Err`. `NewError` does **not** redact its argument. [`wireStatus` / `domainError`][statuscodec] use a fixed status text with a domain-qualified `ErrorInfo` reason for classified errors. Provider errors may carry a reviewed class's `Message` as an English `LocalizedMessage` (valid UTF-8, ≤2,048 bytes); title, suggestions and native cause do not cross. [`ResourceRPCError`][strictroot] is classification-only. None of the three credential codes below exists in that vocabulary. |
| Acquisition | [`ConnectionAcquisitionTimeoutSetting`][timeout] defaults to **60 seconds**; registering it permits 1–300 whole seconds. [`startClient`][startctx] and [`acquire`][acquire] give `CreateClient` and optional `OnStart` one shared acquisition deadline. A successful generation outlives that deadline; a stream opened on the wire during acquisition does not shed its copied deadline ([`acquisitionContext`][acqctx]). |
| Channel identity | [`Server.BindHostServices`][hcbind] and [`activityBindingServer.Bind`][actserver] check the version, broker and binding, not gRPC peer auth information. There is an important exception elsewhere: [`relatedUnary`][peercheck] reads `peer.FromContext(ctx)`, requires `credentials.TLSInfo` and a nonempty verified chain before decoding an owner request. Neither existing callback bind conveys that fact to plugin authors. |

The table above is the v0.24.0 baseline. Today the manifest's capability names are the one list in [`pkg/types/capability`](../pkg/types/capability/capability.go): `capability.Parse` returns false for an unknown name, and `PluginMeta.Load` refuses an unknown or repeated name whether or not themes or checks are declared.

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

These are the **closed canonical v1 schemas** shipped by `pkg/credential`. Each value is a byte slice; every listed field is required unless marked optional. Formats describe the expected encoding, not proof of authenticity or matching keys. The [material API](../pkg/credential/material.go) provides corresponding constructors and readers. All fields, including nonsecret ones, travel only on the protected channel.

| Canonical type | Material fields and formats |
| --- | --- |
| `core.bearer/v1` | `token`: `bearer-token`, secret; do not assume it is a JWT. |
| `core.basic/v1` | `username`: `text`; `password`: `text`, secret. |
| `core.x509/v1` | `certificate_chain`: `pem-certificate-chain`, leaf first; `private_key`: `pem-private-key`, matching secret key. Both multiline. |
| `core.ssh-key/v1` | `private_key`: `openssh-private-key`, multiline secret. |
| `core.ssh-cert/v1` | `certificate`: `openssh-user-certificate`; `private_key`: `openssh-private-key`, matching multiline secret key. |
| `core.oauth-token-set/v1` | `access_token` and optional `refresh_token`: `oauth-token`, secret; `token_type`: `oauth-token-type`. No automatic bearer projection. |
| `core.opaque/v1` | `value`: `bytes`, secret. This type is not a wildcard. |
| `core.aws-credentials/v1` | `access_key_id`: `aws-access-key-id`; `secret_access_key`: `aws-secret-access-key`, secret; optional `session_token`: `aws-session-token`, secret. Static keys or one session. A profile name, region or endpoint is not a credential and has no field. Needs `credential.aws-credentials.v1` ([Extending version 1](#extending-version-1)). |

Each canonical type also has English presentation in [`credential.CanonicalTypes()`](../pkg/credential/canonical.go): a title, a description, a category, an icon and a label for every field, so that a host draws a canonical credential without a table of its own. See [Describe types, fields, issuers and slots](#describe-types-fields-issuers-and-slots).

A privilege tier, if declared, is an ordinal on the issuer's own named scale. The host may display it and order candidates from the same issuer on the same scale, never compare tiers across issuers or use them for authorization.

A lease envelope distinguishes **expires at a timestamp**, **unknown until rejected**, and **static**. No timestamp sentinel stands for the other two. It carries optional `renew_after`, `renewable`, maximum TTL where applicable, issuer identity, an opaque lease handle, revision, revocation class and `parent_leases`: the handles of all direct input leases, empty for a root. A timestamp is an upper bound for serving material; it does not prove validity until then. Renew-after is a scheduling hint, not a promise of renewal. Reject results outside the authorized TTL or target rather than changing what the issuer claims happened.

## Author experience

[`credential.RegisterPlugin`](../pkg/credential/plugin.go) validates any nonempty combination of types, issuers and slots, like [`tools.RegisterPlugin`][toolreg]. Check its error before `Serve`. Declarations are immutable; callbacks can run concurrently. `Discover` must return metadata only. Callback results and errors are checked before the SDK returns them to the host.

### Consume one slot in a managed HTTP client

Keep the generation-bound `SourceFor` result, not a token. Call `Get` during construction to surface a missing binding or required interaction to the start caller. Wipe the caller-owned lease after this readiness check. The transport fetches its own lease for each attempt.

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
            lease, err := source.Get(ctx)
            if err != nil { return nil, err }
            lease.Wipe() // Only checking readiness here; the transport uses fresh leases.
            transport, err := credentialhttp.NewBearerTransport(source, "https://api.example.test")
            if err != nil { return nil, err }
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

The entrypoint owns `c.Close()`. Each adapter owns a transport; the managed client's `DestroyClient` calls its `CloseIdleConnections`, which has nothing to release today because no connection is kept alive. Use `NewBearerTransport` for an exact `core.bearer/v1` projection, or `NewBasicTransport` for `core.basic/v1`. The closed catalogue has no API-key/header type. There is no automatic projection from OAuth or opaque material and no raw-material callback. The host owns refresh. Long-lived clients can watch for replacements after startup; cancel the watch on retirement, not at the start RPC's deadline. A plugin built outside this module must select the SDK's gRPC fork in its own `go.mod`: Go does not inherit `replace` directives (see [Source-session transport](resource-v2-api.md#source-session-transport)).

Configure an HTTPS origin using ASCII DNS labels (international names must already be A-labels, and the last label cannot be all digits or a hexadecimal number), a dotted-decimal IPv4 address, or a bracketed IPv6 literal spelled exactly as requests will spell it: no zone, no IPv4-mapped form, no expansion or compression, only ASCII case may differ. No trailing dot. Matching uses ASCII case folding and default HTTPS port normalization only, not DNS aliases, wildcard/suffix matching, percent encoding or conversion of Unicode names. Each request must target that origin; an existing Authorization header is refused rather than overwritten. The transport uses direct, certificate-verified TLS, never an environment proxy. `WithRootCAs` can supply a private trust root without disabling peer verification. Pass the source that `credential.SourceFor` returned: the transport depends on the generation lifetime only that value carries, and refuses any other `Source`, such as a wrapper or a fake, with `ErrConfiguration`. To test a consumer, script a real source with the [harness](#testing).

The adapter never follows redirects. If `http.Client` follows one, the new hop goes through the same admission **before Get or I/O**; a different origin gets a typed error, not an anonymous request. Adapter errors never contain a query, header value or target diagnostic. Go's `http.Client.Do` wraps a transport error in `*url.Error`, whose **own text includes the request URL**. Match with `errors.Is`/`errors.As` through that wrapper rather than logging `err.Error()`. Never put credentials in a URL; the adapter has no such applier.

A `Get` precedes every send and the adapter keeps no cache: one `Get` for the first attempt and, after an authenticated rejection of a retryable request, one more to learn whether a newer revision exists. A lease which is not newer (the same revision or an older one) is wiped unsent and the caller receives the original rejection, so such a request makes two `Get` calls and one send. The adapter checks generation authority before every write of the request and finite expiry before every write of its header; an upload whose header was sent while the lease was valid is not cut short when the lease later expires. It wipes its lease material as soon as the header is built, and its handle and receipt after it classifies the response and reports any rejection. A panic in a caller-supplied `GetBody` or upload propagates, but only after the lease is wiped, a response not returned is closed and the request scope is released. Cleanup is guaranteed for panics on the calling goroutine; a panic in an upload body's `Read` on `net/http`'s own writer goroutine ends the process, exactly as with `net/http` alone. `net/http` requires an immutable Authorization string; Go cannot zero that string or the TLS library's buffers. The private request and header are never attached to the returned response. Retirement cancels active work; the owner closes each response body. `Close` after a body was read to its end returns nil whatever the caller's context or the source did afterwards; errors surface on `Read` and on a `Close` before the end.

The adapter uses direct HTTP/1.1 with a fresh verified connection per attempt, even for an `Idempotency-Key` request. This prevents implicit same-lease transport retries. After a credential rejection it reports the sent receipt, even on a second rejection or an unsafe method. Only GET, HEAD, OPTIONS, PUT and DELETE may retry, with no body or a successful `GetBody` and a strictly newer lease. Otherwise the caller receives the original rejection, including its readable body. A failing `Get` or `Invalidate` is an error, not an anonymous fallback. Before an actual retry the adapter drains at most 8 KiB for at most 250 ms and closes the first response.

The source has three operations:

| Operation | Contract |
| --- | --- |
| `Get(ctx) (Lease, error)` | One host RPC per call, including concurrent calls. No SDK material cache. The caller owns the returned bytes and can `Wipe` them. Per installed reference the SDK remembers the current revision and any known status/lease-handle digest, never the material or handle itself. A finite lease which expires during local delivery is withheld; check its expiry again before later use. |
| `Invalidate(ctx, lease, reason) error` | Send the exact acquired handle/revision and `credential.TargetRejected`, never a response body. Concurrent identical reports share one in-flight RPC with the initiating caller’s deadline; each caller may stop waiting independently. The host compares the reported revision with its current one before refreshing. |
| `Watch(ctx) (ReplacementStream, error)` | Read the current revision/status, then replacements; `Close` when done. Notifications carry no material: call `Get` after a revision change. A notification in strict stream order that a `Get` or another Watch has already overtaken is skipped; the subscription stays open. A duplicate or decreasing revision on that stream, or contradictory facts at the same current revision, end it with `DataLoss`. Observed withdrawal forbids material at that revision. Resubscribe after overflow. **Watch never sends a deadline to the host.** Caller cancellation or deadline expiry cancels it locally and at the host; retiring its bind, generation or source also ends an idle subscription. A call which races the host's revocation or rebinding of the source ends with `ErrSourceRetired` or with a gRPC `PermissionDenied` status: a `Recv` parked on the stream, and a `Get`, `Invalidate` or `Watch` begun before the plugin applied the change (a `Watch` reports it at its first `Recv`). The revocation of the reference and the retirement of the generation reach the plugin separately, so either can come first, and `PermissionDenied` is the more common for a parked `Recv`. A call begun after the plugin applied the change gets `ErrSourceRetired`; loss of the bind is always the `Unauthenticated` class. Treat every one of them as “this source is gone” and do not subscribe again on that `Source`: a new generation supplies a new one. |

After successful native start, [`acquisitionContext.complete`](../pkg/resource/v2/controller_acquisition.go) stops the timer and clears the deadline without closing `Done`. A watch opened with the hook context (or its cancelable child) therefore survives that start deadline. An independently requested caller deadline still ends its subscription, without ever transmitting `grpc-timeout`. `Get`, `Invalidate`, issuer `Input` and `Prompt` are ordinary bounded calls and do send their effective deadlines.

An adapter may retry an operation once, only if safe to replay. Call `Invalidate` with the exact lease used, only on evidence that the target rejected **that credential**. An authorization denial or a network failure is not that evidence.

**Report where the credential goes.** A consumer knows its destination; the host knows what it authorized for this binding. `credential.SourceFor(ctx, "api", credential.WithTarget(origin))` returns a source which reports that target with every `Get` and `Watch`, for the host to compare with its own record; `origin, err := credential.Origin("https://api.example.test")` builds the claim ([Claims and origins](#claims-and-origins)). The claims are the plugin's statement, not proof; the host decides what a mismatch means (the test harness's `PinTarget` plays a host which refuses one). A target is at most 32 distinct claims, each of the one kind the vocabulary has, `origin`, in canonical form; anything else makes `SourceFor` return `credential.ErrInvalidTarget` (a slot with no binding fails first, with `ErrCredentialRequired`), and a host which negotiated `credential.target.v1` refuses it as well. Several `WithTarget` options add their claims together. They reach only a host which negotiated `credential.target.v1`; to any other host nothing is sent and the call proceeds as before. A source made with a target is its own source: it takes back only the leases it delivered and shares no in-flight rejection with the slot's plain source, though both observe the same revisions. `credentialhttp` sends no target of its own; give it a source made with `WithTarget`.

| Adapter | Hook that reports rejection to `Invalidate` |
| --- | --- |
| HTTP `RoundTripper` (core) | A 401 from the authenticated origin is a credential rejection. A 403 is not, unless that target explicitly uses it to mean credential rejection and the caller selects `WithForbiddenRejection`. Network errors do not invalidate. |
| client-go `WrapTransport` | Wrap the API request/response and report an authentication rejection after sending the lease, not a Kubernetes authorization denial. |
| Cloud SDK, e.g. `aws.CredentialsProvider` | Associate the signed request with its lease and inspect the service error in response middleware for expired or invalid credentials. Retrieval alone cannot see that response. |
| Registry helper | Pair the helper with the registry client's challenge/response handler. Report a rejected login or authenticated request, not the initial anonymous challenge. |
| `ssh.AuthMethod` | Pair the method with the client's handshake result. Report a verified server's rejection of the attempted credential, not a dial or host-key verification failure. |

The last four adapters live in the consuming plugin first. Move one to a shared module only when two plugins need the same adapter. The core [`go.mod`][deps] already requires go-plugin, gRPC/protobuf and OpenTelemetry; it does not list client-go, a cloud SDK, a registry client or `golang.org/x/crypto` for SSH. Version 1 adds none of those dependencies.

### Declare a root issuer

The native provider owns its credentials and produces a registry login. The SDK does not implement the provider. `Type` on candidate metadata is the exact declared output; a label is not a target or an access decision.

```go
type Registry interface {
    Login(ctx context.Context, operationID string, maxTTL time.Duration) (user, pass []byte, expires time.Time, err error)
}

func Register(p *sdk.Plugin, registry Registry) error {
    login := credential.Issuer{
        ID: "registry-login", Produces: credential.TypeBasic, Revocation: credential.TTLBound,
        Discover: credential.OneCandidate("release", credential.Metadata{
            Type: credential.TypeBasic, IdentityLabel: "Release robot",
            TargetClaims: []credential.Claim{{Kind: "host", Value: "registry.example.test"}},
        }),
        Issue: func(ctx context.Context, req credential.IssueRequest) (credential.IssueResult, error) {
            user, pass, expires, err := registry.Login(ctx, req.OperationID, req.MaxTTL)
            if err != nil { return nil, credential.ProviderError(err) }
            return credential.Issued(credential.Basic(user, pass), credential.Until(expires)), nil
        },
    }
    return credential.RegisterPlugin(p, credential.PluginOpts{Issuers: []credential.Issuer{login}})
}
```

Honor a positive `req.MaxTTL` before creating a credential upstream: request a lease within the bound or fail before issuance if the provider cannot do so, because the SDK refuses an overlong lease rather than clamping it.

`Issued` returns `IssuedLease`. Set `Renewable`, `RenewAfter`, `MaxTTL` and `IssuerPrivateState` only as applicable. Alternatively return `Pending{Handle, RetryAfter}`; the handle is secret. For `Issue` and `Renew`, a positive requested or issuer `MaxTTL` requires a future expiry timestamp. The plugin measures both bounds from request receipt, before calling the issuer. The host makes the authoritative check on response receipt: the remaining lifetime must not exceed either bound. The issuer's maximum must not exceed a positive requested maximum. Neither side shortens an overlong lease. `UnknownUntilRejected()` and `Static()` are distinct choices, not timestamp sentinels.

### Failure classes of an issuer call

Only the gRPC class of a failed `Discover`, `Issue`, `Renew`, `Revoke` or `Observe` crosses to the host: never an error value, a message or provider text. A host retries a class it takes for transient, and every retry of `Issue` or `Renew` makes the issuer mint another credential upstream, so the class says whether asking again can help.

| Class | From the issuer's side (the plugin SDK answers the host) | From the host's side (the SDK client refuses what it received) |
| --- | --- | --- |
| `DataLoss` | The SDK refuses the issuer's own result, with a fixed reason and no text: material which breaks the declared schema, a field or private state over its limit, no expiry or one outside the supported range, an expiry beyond the request's cap or the issuer's own `MaxTTL`, a lease which has already expired on arrival, a pending handle which is empty or too long or a retry time which is not positive, a result with no outcome, an audience the peers do not admit, a revocation statement the peers do not admit (neither a handle nor `Unrevocable`, both, a handle over its limit, either from an issuer which declares no revocation, or a handle which holds a secret of the lease's own material), an observation with no valid time, discovery which returns too many candidates or a candidate of another type, and a reply the wire refuses. The issuer never sees it. The host takes it as permanent: nothing about the same request will change it. | The same checks, on an issued result the SDK received. A reply the SDK cannot accept. |
| `Internal` | A panic, or an unclassified error, in the issuer's own code; also a defect of the SDK itself. The host may try again. | A defect of the SDK itself. |
| `InvalidArgument` | The request is refused before issuer code runs (a `Revoke` or `Observe` which names its lease the wrong way for the agreement is one), or the issuer returns `ErrInvalidMaterial` or `ErrInvalidParameters`. | A request which the client refuses before it sends it. |
| `Unauthenticated`, `PermissionDenied` | The issuer returns `ErrInteractionRequired`, `ErrCredentialRequired` or `ErrAccessRequired`; the class carries the reviewed failure code. | The same classes, after the failure code is admitted against the issuer's declared inputs. |
| Any other class | The issuer returns a gRPC status of that class, or `context.Canceled` or `context.DeadlineExceeded`: the class survives and the text does not. | The same. |

An issuer which returns a gRPC status of class `DataLoss` makes the host see that class too, as for any status, but it need not: the SDK answers for a result it refuses, and the author fixes the result, not the error. `credentialtest` runs the real SDK server, so a harness `Issue`, `Resume` or `Renew` ends with the same class a host sees.

### Declare parameters and name an audience

An issuer can declare the non-secret values a host sets for each issuance, such as a role or a namespace: `Parameters: []credential.Field{{Name: "role", Required: true}, {Name: "namespace"}}`, at most 16. The host supplies them in `IssueRequest.Parameters`, a `map[string]string`, and the SDK checks them on both sides before issuer code runs: every name is declared, every required one is present, and every value is nonempty, one line of printable text and at most 2,048 bytes. A declaration may not mark a parameter `Secret` or `Multiline`. The SDK cannot tell a secret from other text, so it accepts a value which merely looks like one: never put a secret in a parameter; take it as an input credential. A failure is `credential.ErrInvalidParameters` to the issuer and `InvalidArgument` on the wire, and the issuer is not called. Parameters belong to `Issue`; a renewal carries none, so keep what a renewal needs in the issuer's private state. Both peers must negotiate `credential.parameters.v1`; a plugin which declares parameters is not described to a host that did not.

`IssuedLease.Target` names the audience of what the issuer issued, as `origin` claims built with `credential.Origin` ([Claims and origins](#claims-and-origins)). It is the issuer's statement for the host's review, not proof and not a grant. It reaches a host which negotiated `credential.audience.v1`; toward any other host the SDK omits it, whatever it holds, and the issuance proceeds without it. Toward a host which did negotiate it, an audience the peers do not admit (more than 32 claims, a repeated claim, another kind, a value which is not a canonical origin) fails the `Issue` or `Renew` and delivers nothing. The host receives the `DataLoss` class and no error value, so it matches on the class; the issuer never sees the failure, which the SDK raises after the issuer returns. A lease whose material breaks its schema, or which has already expired, is refused with `Internal` instead.

The issuer ID `stored` is reserved for the host's own protected store. A plugin cannot register an issuer named `stored`, and a host refuses an inventory which declares one.

### Name a lease by its revocation handle

An issuer which declares revocation (`Explicit` or `Verified`) states, with every lease it issues and every renewal, how that lease is revoked. It returns a **revocation handle**: `IssuedLease.RevocationHandle`, one to 512 bytes, such as the ID the upstream service gave the lease and the server which gave it. The handle is all that `Revoke` and `Observe` need to address the lease, and nothing more. It is sensitive but not material: a host keeps it in a durable record, so that it can still revoke after it restarted, so it must not contain the credential or anything which could serve it again. What renews the lease, which may hold the key itself, stays in `IssuerPrivateState`, which a host keeps in memory only and never persists. Never return the state, a slice of it or any part of `Material` as the handle; the two are separate values on purpose. The SDK refuses the one mistake it can see: a handle which contains, as exact bytes, the value of a secret field of the lease's own material (a value of at least 8 bytes) fails the call with `DataLoss`. That is a guard and not a proof: a handle which merely encodes the secret passes, as does one which holds a nonsecret field, so the rule above is the contract.

Some leases cannot be revoked at all, such as an STS session or the token of an account which the issuer did not create. The issuer then sets `IssuedLease.Unrevocable` instead of returning a handle. It is a statement and not an empty handle, so a handle which was merely forgotten is still refused: a lease has exactly one of the two. A host settles an unrevocable lease as "revocation unknown" without calling the issuer. Set it only where it is true, since it ends the host's duty to revoke.

The feature is `credential.revocation-handle.v1`, which a host offers and a plugin names in answer ([Extending version 1](#extending-version-1)). Once both negotiated it:

- An issuer which declares revocation must state, with every `Issue` and `Renew` result, exactly one of a nonempty handle of at most 512 bytes and `Unrevocable`, and the statement of a renewal replaces the earlier one. An issuer which does not (the class `ttl-bound`, whether or not it implements `Revoke` or `Observe`) must state neither. A lease which breaks either rule, or whose handle holds a secret of its own material, is not delivered: the plugin SDK fails the call with the `DataLoss` class, and the host refuses such a result from a plugin which skipped that check.
- `Revoke` and `Observe` of such an issuer carry `LeaseOperation.RevocationHandle` and **no** `IssuerPrivateState`: the host keeps the handle and has no state to send. A call which carries the state, both or neither fails with `InvalidArgument` before anything is sent, and a plugin refuses a sender which does the same way before the issuer runs. `Renew` still carries the state, and never a handle. A lease which is `Unrevocable` has no handle, so no `Revoke` or `Observe` is sent for it.

Toward a host which did not negotiate it the plugin SDK omits the handle and the statement, whatever the issuer returned, and delivers the lease as it always did; that host sends `Revoke` and `Observe` the private state, and a handle in either direction is refused. A plugin built before the feature is never sent a handle and never sends one. That path exists for wire compatibility only: a host which must not persist an issuer's renewal state does not use it.

**What a host does.** A host which journals revocations keeps an issuer's renewal state out of the journal by these rules:

1. Serve an issuer whose `Revocation` is `explicit` or `verified` only on a bind which negotiated `credential.revocation-handle.v1`. On a bind which did not, do not serve it: the host would have nothing to revoke by but the private state, and it must not store that. A `ttl-bound` issuer is not affected.
2. Journal the handle of each lease, with the lease handle and revision, and replace it at every renewal. Never persist `IssuerPrivateState`: hold it in memory for `Renew` and drop it when the lease ends or the host stops. Without the agreement nothing is journaled for the lease.
3. Settle an `Unrevocable` lease as "revocation unknown" and do not call the issuer. Journal no handle for it.
4. Settle a journal entry which the current bind cannot address as unknown, and never call for it. A handle journaled on a bind which agreed the feature outlives that bind when the plugin is downgraded to a build which does not agree it, and without the agreement the lease can be named only by the state the host never kept. A bind which did agree the feature refuses a `Revoke` which carries private state (`InvalidArgument`), so the state of an older bind could not be sent in the handle's place either.

`credentialtest` mounts the host which every plugin meets today by default: it does not offer the feature, so the SDK omits the handle and the issuer is sent its private state. `WithFeatures(protocol.FeatureRevocationHandle)` mounts the host which does. `Harness.RevocationHandle(result)` returns the handle the SDK delivered and `Harness.Unrevocable(result)` the statement, and on that host `Revoke` and `Observe` of an unrevocable lease are answered unknown without a call to the issuer, as a host settles them. The issuer's own `Revoke` reads its lease from the handle on one host and from the state on the other, which the SDK cannot hide, so test an issuer which declares revocation on both. `WithoutFeatures(protocol.FeatureRevocationHandle)` names the older host explicitly.

### Claims and origins

A `credential.Claim` is a kind and a value which a host displays and compares. It is public: never put a secret, a user name or a request path or query in one. The wire refuses a value over 512 bytes.

Two uses need a closed vocabulary, because a host compares them with its own record: the **target** a consumer reports (`credential.target.v1`) and the **audience** an issuer names (`credential.audience.v1`). Both carry claims of one kind, `origin`, whose value is `scheme://host:port` in canonical form. `credential.Origin(raw)` normalises; the peers never do, they refuse any other spelling, so a host compares claims byte for byte:

| Part | Canonical form |
| --- | --- |
| Scheme | Lowercase ASCII letters, digits, `+`, `-` and `.`, starting with a letter, at most 16 bytes. |
| Host | A DNS name in lowercase ASCII (an international name is converted to its A-label form: `bücher.example.test` becomes `xn--bcher-kva.example.test`), a dotted-decimal IPv4 address, or an IPv6 address in brackets in its shortest lowercase form without a zone. No trailing dot, no empty or over-long label, no label which starts or ends with a hyphen, and no last label which is a number (`127.1`, `0x7f.0.0.1`, `2130706433`), which a resolver could read as an address. |
| Port | Always written: decimal, no leading zeros, 1 to 65535. `Origin` writes the scheme's default when none is given (80 for `http`, 443 for `https`, 22 for `ssh`); any other scheme needs its port. |
| Refused, never dropped | User information, a path, a query and a fragment. |

A target or an audience is at most 32 distinct claims, and any other kind is refused wherever its feature is negotiated: by `SourceFor` and by the host for a target, by the plugin (`DataLoss`) and by the host for an audience. The claims in a candidate's `Metadata.TargetClaims` and in an `IssueRequest.Target` keep the free-form kinds the first release carried. A new kind, or a new spelling, needs a new feature version.

### Derive a registry login without interaction

Declare `Requires: []credential.Slot{{Name: "cloud", Accepts: []string{"aws.sigv4/v1"}}}`. Inside `Issue` or `Renew`, call `lease, err := req.Input(ctx, "cloud")` and `defer lease.Wipe()` after success. Only references supplied for the declared inputs of this operation resolve. No grant follows from an input name, a type ID or possession of a lease handle. The SDK refuses an issuer which needs callbacks unless the feature was negotiated and the callback is bound.

### Request a device-code sign-in

Declare `Interaction: []credential.PromptKind{credential.KindDeviceCode}` and call `req.Prompt(ctx, credential.DeviceCodePrompt{VerificationURI: uri, UserCode: userCode})` during `Issue` or `Renew`. Both peers must negotiate `credential.prompt.v1`. The SDK binds challenges to the original operation and refuses silent prompting with `ErrInteractionRequired` before making a host call. Only the verification URI and **user-facing** code go to the trusted sign-in surface; keep the device polling secret private.
When the service also gives the address that already carries the code (RFC 8628 `verification_uri_complete`), pass it as `VerificationURIComplete`: a host opens it and shows the code only for the person to compare with the page; without it the person types the code at `VerificationURI`. It must be on the origin of `VerificationURI` (scheme, host and port): a prompt that names another is refused with `InvalidArgument` before it is sent, and by the host that receives it.
A prompt reply acknowledges presentation of the challenge, not successful sign-in. The issuer then waits for the person in the same `Issue` (it polls the service until the sign-in is approved, denied or expired, or the call's context ends).
`OpenURLPrompt` carries an HTTPS URL and loopback session; `FormPrompt` carries field definitions; `ApprovalPendingPrompt` carries no ticket. The host supplies `Inputs []SourceRef` and any `ProtectedPromptAnswer` when calling `Issue` or `Renew`. Answers are private, nonsilent resume input for an authorized form or loopback challenge, not a return value of `Prompt`. `Revoke` and `Observe` take the same declared `Inputs`, never an answer, and only when both peers negotiated `credential.lease-inputs.v1`: they are always silent, so an issuer which needs an upstream lease to revoke a downstream one fetches it with `Input`, as in `Renew`. Without the feature the host sends none and the plugin refuses them.

### Sign a connection in

A plugin whose connections sign in as a command-line tool's `login` does (a cloud SSO profile, an OIDC kubeconfig user) declares an issuer with `SignsIn: true`. Its candidates are the plugin's own connections: the key of a candidate is the ID of the connection it signs in. When a start of that connection fails `UNAUTHORIZED` because nobody is signed in, a host that negotiated `credential.prompt.v1` may sign it in: it asks the issuer for that candidate interactively (`Silent` false, a fresh operation ID, no inputs, no parameters), presents its prompts, and starts the connection again once the `Issue` succeeded. Only a person's request starts one. The issuer keeps what the sign-in established where the connection reads it, for example the tool's own token cache, so that the tool and the plugin share one sign-in; the lease that comes back proves the sign-in and is not served to the connection, which a host wipes. A silent `Issue` of the same candidate (a recipe) issues from what the sign-in left, or returns `ErrInteractionRequired`.

Such an issuer declares at least one `Interaction` kind and no `Requires` and no `Parameters`: both peers refuse the declaration otherwise. `SignsIn` is admitted only after `credential.prompt.v1` was negotiated. A plugin omits it toward a host that did not, where the issuer is an ordinary one and the plugin loads as before; a host refuses it unasked (`DataLoss`).

### Resume an approval without holding an RPC open

An issuer can declare `KindApprovalPending`. Submit at most once on the initial attempt and return `Pending{Handle: ticket, RetryAfter: next}`. On resume, use `req.PendingHandle`, not `req.OperationID`, to identify the upstream work. The host seals the opaque handle to the originating issuer and request, and mints a **fresh operation ID for each attempt**, including resumes. Neither transport logs the handle nor includes it in a consumer lease. `ErrInteractionRequired` asks for sign-in, not permission to sign in. Make a repeated resume of the same pending handle safe (idempotent): after a cancelled or timed-out attempt the host cannot know whether the issuer ran, and a host may deliver the same handle again, with a fresh operation ID.

### Import a type and propose a connection

Declare `Type{ID, Extends, Fields, Validate, Import, Describe}`. `Validate(ctx, Material) error` runs after schema validation, with base validation first. `Import(ctx, ImportRequest) (ImportResult, error)` and `Describe(ctx, Material) (Metadata, error)` are optional. The importer must reject unsupported forms; it must not execute a helper, follow an external secret path, start a connection or infer consent.
Only the installed owner may declare a type in its namespace. `Describe`, `Issue`, `Renew` and `Import` check material against the declared schema, but do not run the native `Validate` callbacks. Structural success is not proof of a matching key pair, the right target, or an authorization grant.

For example, an importer that has parsed and validated a `.netrc` stanza for one fixed registry can return:

```go
m := credential.Basic(username, password)
m["registry"] = []byte("registry.example.test") // a required field declared by the subtype
return credential.ImportResult{
    Credentials: []credential.CredentialDraft{{
        Key: "robot", Metadata: credential.Metadata{Type: "registry.robot-basic/v1", IdentityLabel: "Registry robot"},
        Material: m,
    }},
    Connections: []credential.ConnectionDraft{{
        Plugin: "images", Label: "Release registry", Endpoint: "https://registry.example.test",
        Slots: map[string]string{"registry": "robot"},
    }},
}, nil
```

A draft key is local to one import. Only the host stores material, previews reviewed metadata and applies the binding after confirmation. Never send the `ImportResult` itself to the UI.

### Describe types, fields, issuers and slots

A declaration can say how a person should see it, so that a host which draws a credentials page (a list of credentials, a form to enter one, a picker for an issuer) shows the plugin's own words instead of inventing them from identifiers. Every member is optional presentation: it is never part of the material, and it changes nothing which the SDK checks or a host authorizes.

```go
credential.Type{
    ID: "acme.login/v1", Extends: credential.TypeBasic, Validate: validate,
    Title: "Acme login", Description: "An account of the Acme service.",
    Category: credential.CategoryLogin, Icon: "lock",
    Groups: []credential.FieldGroup{{Name: "account", Title: "Account"}},
    Fields: []credential.Field{
        {Name: "username", Required: true, Label: "Account name", Group: "account", Order: 1},
        {
            Name: "region", Format: credential.FormatAWSRegion, Label: "Region", Help: "Where the account lives.",
            Placeholder: "us-east-1", Group: "account", Default: "us-east-1", Order: 2,
            Choices: []credential.Choice{{Value: "us-east-1", Label: "US East"}, {Value: "eu-west-1", Label: "EU West"}},
        },
    },
}
```

| Declaration | Presentation |
| --- | --- |
| `Type` | `Title`, `Description`, `Category`, `Icon` and `Groups`: a `FieldGroup` is a `Name`, a `Title` and `Collapsed`. |
| A field of a type | `Label`, `Help`, `Placeholder`, `Group`, `Default`, `Order` and `Choices` (a `Choice` is a `Value` and a `Label`), beside the `Format`. |
| `Issuer` | `Title`, `Description`, `Category` and `Icon`. |
| A parameter of an issuer | The members of a field, except `Group`: parameters have no groups. |
| `Slot`, a consumer's or an issuer's input | `Title` and `Description`. |

**Text.** Presentation text is plain text, which a host draws and never interprets: one line of printable UTF-8, with no leading or trailing space and no `<` or `>`. There is no markup, link or image. The SDK refuses a control character, a line break, a bidirectional override and either angle bracket on both peers, with a diagnostic which names the member and never quotes its text.

| Member | Limit |
| --- | --- |
| `Title`, a field's or a choice's `Label`, a group's `Title` | 64 bytes |
| `Description`, `Help` | 256 bytes |
| `Placeholder` | 128 bytes |
| `Default` | 256 bytes |
| A choice's `Value` | 128 bytes; at most 32 choices for a field, no two with the same value |
| A group's `Name` | 64 bytes of lowercase letters and digits with single hyphens; at most 8 groups for a type, those it inherits included |
| `Icon` | 32 bytes of lowercase letters and digits with single hyphens |
| `Order` | 1 to 1000 |

A group needs a `Title` and a choice needs a `Label`: each exists to carry that text. Every other member may be left out.

**Categories.** `Category` is one of a closed list, so that a host never meets one it does not know. A new category needs a new feature version ([Extending version 1](#extending-version-1)). A host groups credentials by it and draws a glyph for it.

| Category | Constant | For |
| --- | --- | --- |
| `token` | `CategoryToken` | Bearer and OAuth tokens and other single secret strings. |
| `login` | `CategoryLogin` | A user name and password. |
| `certificate` | `CategoryCertificate` | Certificates and their keys. |
| `ssh` | `CategorySSH` | SSH keys and certificates. |
| `cloud` | `CategoryCloud` | The credentials of a cloud provider. |
| `kubernetes` | `CategoryKubernetes` | The credentials of a Kubernetes cluster. |
| `database` | `CategoryDatabase` | The credentials of a database or a message broker. |
| `source-control` | `CategorySourceControl` | The credentials of a code host or a registry. |
| `other` | `CategoryOther` | Whatever no other category fits. |

**Icons.** An `Icon` is the ID of a glyph, such as `key-round` or `shield-check`, which the host maps to its own picture; an ID it does not know means its default glyph. No URL, path or image crosses the wire and nothing is fetched, so a plugin cannot make a host load or draw anything of its own. Marks and colours stay the host's choice.

**Defaults, choices and order.** `Default` and `Choices` are hints for the form a host draws. The SDK never checks material or a parameter's value against them and never supplies them for a caller: an optional parameter which is left out stays left out, and the plugin's own `Validate` and issuer keep the last word. A secret or multiline field has neither, since a form shows them in a control which such a field does not have, and a `Default` beside `Choices` is one of them. `Group` names a group of the type, and a form shows the groups in the order of the type's groups. An `Order` puts a field before those of its group which have none, lowest first; the others follow in declaration order, a base's fields before a subtype's.

**Inheritance.** A subtype inherits the presentation of a base field as it inherits its format. A subtype which repeats an inherited field (to tighten `Required`, say) and leaves a member empty has the base's; a member which it states replaces the base's, and `Choices` replace the whole list. An `Order` of zero is empty. A canonical type is a base like any other: a type which extends `core.oauth-token-set/v1` inherits the label, the help and the `Bearer` default of `token_type`. The presentation of a type itself (`Title`, `Description`, `Category`, `Icon`) is not inherited, because it names the type and a subtype is another one. The groups of a subtype are its base's and its own, one of its own replacing a base's of the same name, at most eight; a field may name any of them. The effective field must still agree with itself: a default which it inherits must be among the choices it states. A field which a subtype makes secret or multiline inherits no default and no choices, so a declaration which made `token_type` secret before the feature existed is still valid, while one which states a default or choices for such a field is refused. A host applies the same rules to the declarations it reads.

**Negotiation.** Presentation is the extension `credential.presentation.v1`. A plugin names it in answer to an offer, whatever it declares. Toward a host which negotiated it, the declarations are sent as authored. Toward a host which did not, the SDK omits all presentation and still describes the plugin, with exactly the declarations of a plugin built before the feature: presentation is no condition of loading. A host refuses presentation from a plugin which did not negotiate it (`DataLoss` at `Declarations`), as it refuses any declaration which the peers refuse. The fields of a `FormPrompt` carry none: a prompt is the host's trusted entry surface, and a plugin's text does not reach it, so a form field with any is refused with `InvalidArgument`.

**Canonical types.** `credential.CanonicalTypes()` returns the eight canonical types with their schema and English presentation: a title, a description, a category and an icon for the type, and a label for every field, with help, a placeholder or a default where it helps. It is also the one source of the SDK's own material checks. No plugin can change it, because the namespace is the SDK's, and a plugin's own types carry their own presentation. The result belongs to the caller. A host shows the presentation a plugin declared first, the canonical table second for a `core` type, and words made from identifiers last.

| Type | Title | Category | Icon |
| --- | --- | --- | --- |
| `core.bearer/v1` | Bearer token | `token` | `key-round` |
| `core.basic/v1` | Username and password | `login` | `lock` |
| `core.x509/v1` | X.509 certificate | `certificate` | `shield-check` |
| `core.ssh-key/v1` | SSH key | `ssh` | `square-terminal` |
| `core.ssh-cert/v1` | SSH certificate | `ssh` | `square-terminal` |
| `core.oauth-token-set/v1` | OAuth tokens | `token` | `globe` |
| `core.opaque/v1` | Opaque value | `other` | `scroll-text` |
| `core.aws-credentials/v1` | AWS credentials | `cloud` | `cloud` |

**Formats.** A field's `Format` names the kind of value it holds, so that a host draws the right control and may warn about what a person typed. The registered vocabulary is the `Format` constants of the package. A host treats a format as a hint: a check which it makes on one is a warning, and its own check of the material and the plugin's `Validate` have the last word. A format which the host does not know, including any which a plugin makes up (`vault-token`, say), is plain text, so the SDK admits any format which is one line of printable text of at most 128 bytes, and a plugin written before this list is unaffected. The canonical types use the first twelve.

| Format | Names |
| --- | --- |
| `text` | One line of text with no further structure. |
| `bytes` | An uninterpreted value which may span lines. |
| `bearer-token` | A bearer token: one line, no whitespace. |
| `oauth-token` | An OAuth access or refresh token. |
| `oauth-token-type` | The type of an OAuth token, usually `Bearer`. |
| `pem-certificate-chain` | PEM certificates, the leaf first. |
| `pem-private-key` | A PEM private key. |
| `openssh-private-key` | An OpenSSH private key. |
| `openssh-user-certificate` | An OpenSSH user certificate on one line. |
| `aws-access-key-id` | The ID of an AWS access key: 20 characters, `AKIA` for a long-lived key and `ASIA` for a temporary one. |
| `aws-secret-access-key` | The secret of an AWS access key: 40 characters. |
| `aws-session-token` | The session token of temporary AWS credentials. |
| `url` | An `http` or `https` URL. |
| `uri` | A URI of any scheme, such as a connection string. It may carry a secret, so a host never echoes one. |
| `host` | A host name or an IP address, without a scheme, a port or a path. |
| `port` | A TCP or UDP port number, 1 to 65535. |
| `email` | An email address. |
| `uuid` | A UUID in its 8-4-4-4-12 hexadecimal form. |
| `duration` | A length of time, such as `15m` or `1h`, or a number of seconds. |
| `json` | A JSON document. |
| `pem-certificate` | One PEM certificate. |
| `openssh-public-key` | An OpenSSH public key on one line. |
| `aws-arn` | An Amazon Resource Name. |
| `aws-region` | The name of an AWS region, such as `us-east-1`. |
| `aws-account-id` | An AWS account ID: 12 digits. |

## Wire

### Bind and negotiate

There are two useful precedents, with different versions:

1. **Host connections:** the host dispenses [`lifecycle.Plugin`; its `GRPCClient` retains the broker][lifecycleplugin]. [`GetInfo`][getinfo] advertises [`hostconnections.Version = 2`][hostops]. [`Client.ServeHostConnections`][hcclient] allocates `NextId`, runs `AcceptAndServe`, registers the bounded callback server, waits for readiness and calls [`PluginLifecycle.BindHostServices`][lifecycleproto]. The helper sends its exact version and checks the echoed version; it does not itself call `GetInfo`. The [plugin handler][hcbind] rejects a wrong version, zero broker ID, unavailable broker or rebind; it dials the ID, installs the connection once and echoes the version. [Versions 1 and 3 are rejected][hctest].
2. **Activity:** [`lifecycle.Plugin.GRPCServer`][lifecycleplugin] also registers a *separate service* from the [activity package][activityproto]. [`Client.ServeActivities` / `activityBindingServer.Bind`][actserver] use a new broker ID, a host server, a plugin dial and an exact echoed [`activity.Version = 1`][activitybind]. Activity does not add an activity field to `BindHostServicesRequest`. Both helpers return an idempotent stop function. The call context bounds binding, not the accepted server's lifetime; retire the process after an uncertain bind. [`Plugin.Serve`][serve] closes the plugin-side bindings at shutdown.

Version 1 uses this sequence for `credential`:

1. Register `credential.RegisterPlugin(p, PluginOpts{…})` before `Serve`. It installs one go-plugin transport named `credential`, an immutable declaration inventory and a process-local credential binding shared with the SDK's hook adapters. On the host, supply the matching client transport in the go-plugin set. As in [`tools.Plugin.GRPCServer` / `GRPCClient`][toolreg], one side registers the service and the other constructs its client. Add `credential` to the [SDK capability parser/backend list][capnames] and [manifest backend detection][manifest]. An issuer-only plugin need not register resources.
   **Version 1 host dial requirement:** use one `transport := &credential.Plugin{}` in the go-plugin client's plugin set for this process. Before dialing, append **that same instance's** `transport.GRPCDialOption()` to `plugin.ClientConfig.GRPCDialOptions`, alongside the host's standard SDK options. It passively observes exact connection lifetime, not RPC headers, payloads, statuses or telemetry. No matching observer means no bind and no protected traffic; metadata negotiation does not require the option. On the plugin side `sdk.Plugin.Serve` adds its connection observer only for a registered credential capability.
   Installing the option twice, sharing the instance between processes, or reconnecting the primary permanently invalidates the original observation. Allocate a fresh instance for a fresh process, never to rebind the old one. On the plugin, use the standard `Serve` path: a custom primary server without the credential connection observer cannot establish this bind.
2. The host checks the lifecycle capability snapshot for `credential`. Only if advertised does it dispense the matching transport and send the **metadata-only** `Negotiate`: exact credential version `1` and host-supported features. The plugin returns the same version and its features. Negotiate `credential.material.v1` and the relevant roles/operations, including callback and prompt support, before use in either direction. Do not append a trait to the existing [closed resource feature list][features].
3. After negotiating `credential.material.v1` and `credential.host-callback.v1`, pin `Declarations` to the installed owner. The dispensed `PluginClient.ServeCredentials(ctx, service)` opens a dedicated go-plugin broker listener and calls `CredentialBinding.Bind` on the primary connection. It returns an idempotent stop function. The call context bounds the handshake, not the established service. The binding descriptor is registered beside `CredentialPlugin` on the process's existing primary gRPC server; it shares neither a service nor an ID with activity or host-connections.
4. The host asserts `channel_authenticated` only on verified TLS. As in [`relatedUnary`][peercheck], the receiver independently checks the actual peer's verified chain before decoding a protected request. Each direction requires the same peer leaf on the broker and the primary connection. A metadata-only broker probe exchanges distinct TLS-exporter proofs over both sessions; no reference or material is sent. Every protected call checks its actual pinned channel before transmit and before decode. A second connection with the same certificate, or a reconnect, cannot borrow the bind. Negotiation alone remains process-scoped metadata. Bind once; stop at retirement. After a bind may have reached the plugin, an unsuccessful or ambiguous outcome is terminal: the helper fails closed and stops its server, and the host **must retire the process**.
   The pair has one nonrenewable lifetime. Explicit stop, refusal of the pinned agreement, or loss of **either original transport** cancels admitted work in both directions and refuses new protected sends. A protected result, including an actionable failure or pending handle, is checked again at local delivery. A late result is withheld; the SDK clears its detached mutable bytes, not a provider’s storage or a lease already delivered.
   A completed issuer reply wins a later cancellation of its caller on a healthy bind. This preserves a host's ability to record or revoke the upstream lease. It does not extend callback authority: cancellation, deadline or RPC completion ends that attempt's `Get` and `Prompt` access **before** synchronous telemetry. After telemetry the SDK rechecks the original bind, source and finite expiry before releasing the result.
5. With the slots role negotiated, call `PluginClient.AttachSources(ctx, connectionID, revision, []credential.SourceRef{…})` on the credential service, not in a resource request. The plugin rejects unknown connections, undeclared slots, stale revisions and duplicate names or references. Generation construction in [`startSlotLocked`][generation] snapshots the active set. Replacing the set fences existing sources; it does not silently redirect a running client. The SDK attaches sources to a controller through a module-internal seam, so a plugin author cannot implement, install or remove that hook. It is absent for controllers without managed clients.
6. Now a plugin may call the bound host service with an opaque scoped source, or the host may call a declared type or issuer operation. Discovery and binding are not permission to issue, disclose or prompt. Recheck authorization and binding revision at delivery, including after an upstream call.

### Version 1 package and contracts

The `omniview.sdk.credential.v1` descriptors are the wire contract. Both directions admit raw frames before using them, including every `Watch` item and the stream's terminal failure. The [SDK](../pkg/credential) supplies typed plugin and host transport adapters; neither author nor host needs to handle protobuf messages.

Metadata-only programs import [`pkg/credential/protocol`](../pkg/credential/protocol) for `Version`, `Feature` and `Negotiate`. It has no gRPC codec or SDK registration dependency. The author/host package imports `pkg/sdk` and therefore links the same existing strict codec as the SDK; it changes no installation trigger or input policy for existing services.

| Descriptor | Boundary |
| --- | --- |
| [`credential.proto`](../proto/v1/credential/credential.proto) | Host → plugin: negotiate features, read declarations, attach scoped sources and call declared type or issuer operations. Defines the shared version, schema, material, source, expiry and failure contracts. |
| [`binding.proto`](../proto/v1/credential/binding.proto) | Host → plugin beside lifecycle: offer the dedicated callback broker ID. `Bind` requires a nonzero ID and an explicitly present, true `channel_authenticated`; the indication cannot replace independent verification of the intended mTLS peer. |
| [`host.proto`](../proto/v1/credential/host.proto) | Plugin → host on the bound channel: `Get`, `Invalidate`, `Watch` and `Prompt`. `Watch` sends the current revision and status first, then replacements; only `Get` delivers material. |

`version` must equal 1 on every outer request and reply, including each stream item. `CredentialFailure` is a typed gRPC status detail, not an outer frame, and has no version field. Protocol version, type version and lease revision are independent. Feature negotiation admits behavior; it never relaxes byte-level admission or grants access.

Only host-reviewed metadata and status are suitable for ordinary UI. The designated trusted sign-in surface can present a challenge, but has no readback for secrets. Material (including nonsecret schema fields), import documents, source references, lease handles, issuer-private and pending state, and submitted form answers stay on the protected path. Never echo rejected values.

- `SourceSet` replaces the authorized slot set for one connection revision. Issue each `source_ref` for one authenticated process, connection, slot, binding revision and allowed target/grant. Within a source set or an issuer's `Issue`/`Renew` input list, both the slot names and the reference bytes must be unique: `Get` identifies a source by its reference alone. Reject a stale set, revoked reference, wrong caller or substitute lease. Never let a plugin select a credential by guessing its ID. For issuer inputs the host provides equivalent, operation-scoped source refs. A source ref is not issuer-private state.
- Both servers and clients must admit frames for **this new package** before native dispatch or use of returned bytes. Validate frame size, nesting, counts, field types, uniqueness, required presence, exact version and supported variants. Bound per-field material, imports, lists, pending work and watch queues. A generated protobuf decoder alone is not this policy (compare [`strictRoot`][strictroot] and [`decodeResource`][codec]).
- `Envelope.delivery_mode` must explicitly be `material` in v1. Reject `injected`, `identity`, omission and all other modes; never downgrade to material. Fields `grant_id` (11), `principal_chain` (12), `tenant` (13), `scope` (15) and `holder_binding` (16) have descriptors from the start. They are reserved for future negotiated behavior, not protobuf `reserved` tags. No v1 feature admits them: reject **any** wire occurrence, even an empty value, rather than silently dropping an authority constraint.
- Reserve the shape of `ACCESS_REQUIRED` with an optional suggested issuer now. A suggestion is a selectable, host-verified option, not a grant or permission to escalate. Reserve a later local helper surface for kubeconfig `exec`, AWS `credential_process` and registry credential helpers. It would authenticate the local caller, scope requests to authorized leases and inherit expiry/revocation. No external endpoint or unattended export is part of v1; do not embed material in those configuration files.

### Extending version 1

The wire stays strict: a reader refuses an unknown field, even one protobuf calls optional, and nothing here relaxes that. A field added after the first release therefore follows one rule. It is admitted only behind a new, named feature. Both peers must negotiate the feature before either sends the field. A sender never emits it to a peer that did not agree, and a receiver refuses it without the agreement (`InvalidArgument` for a request, `DataLoss` for a reply) before native code runs. Byte-level admission learns only the field's shape and its list limit, in the same table as every other field, so a message from an unupgraded peer still fails closed; what the values may be (a parameter's value, a claim's kind and spelling) is checked by the SDK on both peers, before native code runs. A closed vocabulary which comes with a feature is part of that version: a new value or a new spelling needs a new feature. Every added field ships with its feature, its admission row, a test that an old peer never receives it and a test that it is refused without the agreement.

A plugin names an extension only in answer to a host which offered it, and only if its declarations use what the extension refines: target needs slots; audience, parameters, lease inputs and the revocation handle need issuers; the AWS type and presentation need nothing. A host which predates an extension therefore never hears its name. A host refuses a plugin which advertises an extension its declarations do not support. A plugin whose declarations use parameters or the AWS type is not described to a host which did not negotiate them (`FailedPrecondition`), and a host refuses such a description (`DataLoss`). Presentation is the other way round: a plugin which declares it is still described to a host which did not negotiate it, without it, and a host refuses presentation from a plugin which did not negotiate it (`DataLoss`). The revocation handle is no condition of loading either: toward a host which did not negotiate it a plugin is described as before and its issuers return no handle.

| Feature | Adds | Wire | Without the agreement |
| --- | --- | --- | --- |
| `credential.target.v1` | A consumer reports the target it sends a credential to. | `SourceRequest.target` (3), at most 32 distinct `origin` claims in canonical form. | The SDK sends none. The host refuses one, and any other kind or spelling. |
| `credential.audience.v1` | An issuer names the audience of an issued lease. | `Issued.target` (7), at most 32 distinct `origin` claims in canonical form. | The plugin omits it, whatever it holds. The host refuses one (`DataLoss`), and any other kind or spelling. |
| `credential.parameters.v1` | An issuer declares non-secret parameters and a host sets them. | `Issuer.parameters` (9), at most 16 fields; `IssueRequest.parameters` (11), a `Material`. | The plugin is not described to the host. The plugin refuses a request which carries them. |
| `credential.lease-inputs.v1` | `Revoke` and `Observe` take declared inputs. | No new field: `LeaseOperation.inputs` (9) on two more methods. | The host sends none. The plugin refuses them. |
| `credential.aws-credentials.v1` | The canonical `core.aws-credentials/v1` type. | No new field: a new type ID. | A declaration or an import draft of the type is refused. |
| `credential.presentation.v1` | Titles, descriptions, categories, icons, groups and, for a field, a label, help, a placeholder, a default, choices and an order, for a person to read ([Describe types, fields, issuers and slots](#describe-types-fields-issuers-and-slots)). | `Type` 6–10, `Field` 6–12, `Issuer` 10–13 and `Slot` 3–4, and the messages `FieldGroup` and `Choice`; a limit on each member and a closed list of categories. | The plugin omits all of it and is still described, as a plugin built before the feature would be. The host refuses any (`DataLoss`). |
| `credential.revocation-handle.v1` | An issuer which declares revocation states how each lease is revoked: a revocation handle, or that the lease is unrevocable. A host names the lease to `Revoke` and `Observe` by the handle, never by the issuer's private state, and serves such an issuer only on a bind which negotiated it ([Name a lease by its revocation handle](#name-a-lease-by-its-revocation-handle)). | `Issued.revocation_handle` (8), `Issued.unrevocable` (9) and `LeaseOperation.revocation_handle` (12); a handle is at most 512 bytes. | The plugin omits the handle and the statement, whatever they hold, and the host sends the private state. The host refuses either in a result (`DataLoss`) and the plugin refuses a handle in a request (`InvalidArgument`). |

### Host integration

- At go-plugin client construction, add the **per-process transport's** `(*credential.Plugin).GRPCDialOption()` to the normal dial options, as described above. The observer cannot be installed retroactively on a dispensed connection. It does not alter telemetry, propagation or admission for other services.
- Check the lifecycle advertisement, negotiate and pin the installed owner before binding. Offer the [extensions](#extending-version-1) the host implements as well as the roles; offer none and the wire is the first release's. Supply `credential.HostService` to `ServeCredentials`: `Get(ctx, ref, target)` resolves an opaque ref; `Invalidate` reports the exact rejected handle and revision; `Watch(ctx, ref, target)` returns the **current** `Replacement` and a `ReplacementStream` subscribed atomically with that snapshot; `Prompt` presents an authorized challenge and returns a disposition, never answers. Retire the bind and stop the callback when retiring the process, as described below. Do not keep a lock across an outbound plugin call that any callback will need.
- Keep only what `Revoke` needs in a durable revocation record, and never an issuer's renewal state. Offer `credential.revocation-handle.v1` and serve an issuer whose `Revocation` is `explicit` or `verified` only on a bind which agreed it; the path which sends such an issuer its private state is kept for wire compatibility only. On an agreed bind, journal the `RevocationHandle` each `Issue` and `Renew` result carries (replace it at every renewal) with the lease handle and revision, hold `IssuerPrivateState` in memory for `Renew` only and never persist it, send `Revoke` and `Observe` the handle and no state, settle a lease marked `Unrevocable` as unknown without a call, and settle a journal entry which the current bind cannot address (the plugin was downgraded and no longer agrees) as unknown, never calling it ([Name a lease by its revocation handle](#name-a-lease-by-its-revocation-handle)). A lease of such an issuer comes with a handle or `Unrevocable`, or the SDK refuses it (`DataLoss`). Nothing is journaled without the agreement.
- `target` (v0.31.0 added it to `Get` and `Watch`, which breaks every implementation of `HostService`) is the consumer's own report of where it will send the credential: claims, or nil when it reports none, when the reference is an issuer input, or when the bind did not negotiate `credential.target.v1`. It is a statement, never proof and never a grant. The claims are `origin` claims in canonical form ([Claims and origins](#claims-and-origins)), which the SDK has already checked, so compare them byte for byte with the target authorized for the binding as policy requires, refuse or flag a mismatch, and never widen access from them. The slice is the host's. A host which ignores it behaves as before.
- After `ServeCredentials` succeeds, select on `(*credential.PluginClient).BindDone()` to learn that the bind has ended. The channel closes once, for any reason: the host's `Fence` or `stop`, loss of either original connection as the host observed it (including the plugin closing only its callback connection), a refused or changed negotiation, or process retirement. An idle bind is otherwise silent, because the SDK refuses protected calls on a dead bind before they reach `HostService`. The close happens after that refusal is in effect. It carries no reason. A closed bind cannot be replaced, so the host MUST retire the plugin process, as it must after any uncertain bind. Before a successful bind, and after a failed one, `BindDone` returns a nil channel that never fires: a failed `ServeCredentials` reports through its error, and a client that was never bound is not reported as lost.
- Retire a bind in two steps: fence, then stop. The `stop` function that `ServeCredentials` returned stops the callback server and closes the brokered connection. That can wait on the peer or the network (a plugin process that is alive but silent can hold it for tens of seconds), so a host runs it on its own goroutine. Until it has run, a `HostService.Get` whose handler had already returned a lease can still be delivered. Call `(*credential.PluginClient).Fence()` first, when the host decides to retire the bind and before it closes or revokes the state its handlers consult. `Fence` is synchronous and cheap: it changes state under the client's own locks and cancels contexts, and waits for nothing: not the peer, the network, an in-flight handler (its context is canceled, asynchronously; it may keep running) or the teardown. Each protected result and request has a last check before it leaves. A result in either direction (a `HostService` reply, a `Watch` notification, the plugin's result of a host call) has the SDK's final check, the last one before the SDK publishes it. A request that the host sends to the plugin has the send check, which gRPC runs on the selected connection just before it writes the call's headers. The guarantee ends at those checks. When `Fence` returns the host can rely on this: nothing that has not yet passed its last check leaves or is delivered, including a `HostService` reply that the host's handler returned but the SDK has not yet published (the SDK refuses it and wipes its copy); no new protected call is admitted, so a callback that arrives afterwards never reaches the host's handler and no new call to the plugin starts; and, if a bind had been established, `BindDone` is closed. A client that was fenced before its bind went live never binds, and `BindDone` stays nil. What has already passed its last check is not recalled, in either direction: a reply, a `Watch` notification or a request may still be written after `Fence` returns, with the material it carries, so treat it as delivered. Each check runs under a lock that `Fence` also takes, so each result or request either passed before `Fence` took effect or is refused. A callback that passed its entry check just before `Fence` can also enter the host's handler after `Fence` has returned: its result is refused, but its side effects, such as an `Invalidate` or a `Prompt`, happen. Because the host fences before it closes or revokes the state its handlers consult, a reply that is delivered afterwards passed the final check while that state was still in place. The SDK then starts the teardown in the background, as for any other retirement. Call `stop` afterwards on its own goroutine: it stays idempotent and returns at once when a teardown is already running. `Fence` is idempotent and safe from inside a callback. Called before `ServeCredentials`, it makes that call fail; called while `ServeCredentials` is still binding, it ends the attempt, but the plugin may already have accepted the bind, so retire the process, as after any uncertain bind. A fenced bind cannot be replaced: retire the plugin process.
- The lease that `Get` returns stays the host's. The SDK reads it, copies what it sends, and never retains, mutates or wipes the host's value, because a host may return bytes it still serves from its lease cache. `Get` has returned before the SDK publishes or refuses the reply, so the host cannot otherwise tell when the SDK is done with the value. Implement `credential.LeaseReleaser` on the service you pass to `ServeCredentials` to learn it: `ReleaseLease(lease)` runs exactly once for each `Get` that returned a nil error, with the value `Get` returned, after the SDK's last read of it and before the reply is published, however the call ends: delivered, refused, fenced, withdrawn or an internal failure. Wipe the value there (`lease.Wipe()`) if you returned a private copy, or drop the reference you took if you returned shared bytes. A `Get` that returned an error is never released, and neither is a callback refused before it reached `Get`. A panic in `ReleaseLease` fails that callback, withholds the reply and wipes the SDK's own copy. Without the hook the SDK never wipes the value, and the host cannot know when it may. The SDK finds the hook by a type assertion on the value passed to `ServeCredentials`, so a wrapper around the service (logging, metrics, authorization) must forward `ReleaseLease` itself, or the hook is never called.
- A source reference is a name for **one binding of one profile incarnation**, never a reusable ID or a grant. Mint fresh reference bytes for every installation, even for the same slot on the same bind. This is a host obligation: the SDK checks currently installed refs and does not track spent ones. Before a profile removal or replacement becomes visible to the plugin, revoke **all** refs issued for it: refuse `Get`, `Invalidate` and `Watch`, including active deliveries. Issuer input refs similarly belong to one attempt and permit only `Get`. The host authorizes the process, target, type projection, dependencies, expiry and grants at each delivery.
  Binding revisions strictly increase per connection ID for the life of the bind, even across removal/recreation; never reset the sequence. Stop the old native generation, attach the current binding, and wait for acknowledgement before any manual or automatic start. An uncertain attachment may already have applied: revoke its refs, then send a newer revision. The plugin cannot identify a stale first frame that arrives before the replacement's revision. A premature generation can resolve its old source name but cannot get material from a revoking host; the required acquisition fails. After the new set is acknowledged a fresh generation can succeed. The SDK retains one replay watermark per historical connection ID, not a second lease cache; bound IDs or retire the process.
  Keep source references and lease handles in separate namespaces. Both adapters reject a primary **or parent** lease handle equal to any live source reference they know, even on another connection or issuer attempt, and reject self-parentage. This is not a history of spent identifiers.
- Keep the single lease cache and coalesce upstream acquisition/refresh there. Supply increasing revisions; compare a rejection to the current lease before acting. Check expiry and maximum TTL on receipt; never clamp. Finite expiry is checked again at the final local handoff; an already delivered lease is not a guarantee of validity at use. `Watch` sends the snapshot before any update and buffers at most eight waiting updates. On overflow it terminates with `ResourceExhausted`; only a send already admitted may complete, even if the snapshot has not yet been sent. Cancellation/`Close` must unblock the host's subscription. A host which ends a subscription because it revoked or rebound the source ends it with a gRPC `PermissionDenied` status: the adapter forwards the class it is given, so `ErrSourceRetired` would reach the plugin as `FailedPrecondition`.
- Mint a fresh, never-reused operation ID for **each** `Issue`/`Renew` attempt, including each resume. The sealed pending handle carries continuity, not the ID. Bind prompt destinations, loopback state and any protected answer to the current attempt. A delayed prompt naming a finished attempt then has no active authority, even during a resume. Reauthorize on resume; neither a presentation acknowledgement nor a pending ticket authorizes delivery.
  The callback index refuses simultaneous reuse of an active attempt's ID; it does not retain an unbounded history of finished attempts. Lifetime uniqueness is the host's responsibility.
- After a cancelled or timed-out `Issue`, `Renew` or resume the outcome is unknown: the issuer may have run, may still be running, or may start after the host's call returned, because a cancelled RPC can reach the plugin late. Treat the attempt as possibly executed: record or revoke what it may have produced, and never assume that cancelling the call prevented it. A pending handle may therefore be delivered again with a fresh operation ID, so an issuer makes a repeated resume of the same handle safe (idempotent). Whether to offer a ticket again is the host's decision; the test harness never does once a request was handed to the transport.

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
| `explicit` | Call `Revoke` with the lease's revocation handle and no private state, and stop descendants from acquiring through it. Serve the issuer only on a bind which negotiated `credential.revocation-handle.v1`. A lease which its issuer stated `Unrevocable` has no handle: settle it as unknown without a call. | Record an acknowledged upstream revocation as such. A timeout or ambiguous reply is `RevokeUnverified`. |
| `verified` | Call `Revoke` and obtain an authoritative issuer `Observe` result, each naming the lease by its revocation handle as for `explicit`, on a bind which negotiated the feature. | `Revoked` requires confirmed invalidation. Otherwise retain `RevokeUnverified`; never restore delivery on uncertainty. |

## Security requirements

1. **Separate storage from presentation.** Store long-lived material and sealed issuer state only in the host's protected store or with its issuer. Plaintext may reach the authorized issuer, type handler or consuming adapter only for its job. Never persist live material in connection data (public **or private**), settings, drafts for display, consumer-managed files or a second consumer cache. Limit its in-memory lifetime; revocation cannot recall bytes already disclosed to a process.
2. **No secret egress to UI or observability.** No material, handles, provider responses, form answers or raw error text in UI return values, logs, error strings, events, traces, metrics, debug dumps or activity reports. Treat import documents as secret even before parsing. Use a trusted write-only host entry/prompt path for pasted input and MFA. Only the designated sign-in surface may render the short user-facing challenge; the device polling secret is never a display code. UI code gets safe metadata, status codes and host-authored text, never a read-back API for secrets.
   Credential RPCs forward cancellation, deadlines and trace identity only, not the caller's selected connection, requester, resource key, baggage or application headers. Their SDK spans contain the RPC method, gRPC class and, when admitted, credential failure code. Never pass whole protected values to a logging sink or reflection-based serializer.
   **Non-SDK peer limitation:** on the shared plugin server, a custom OpenTelemetry composite propagator can parse a peer-supplied malformed `baggage` header *before* its recording filter and report that header to its error handler. The SDK sends no baggage in either direction; the residual concerns data the peer put in its own header, not credential frames. The default SDK propagator is TraceContext-only. Do not add a baggage propagator to this shared server if untrusted header diagnostics are unacceptable.
3. **Admit errors, not sentences.** Only the credential service carries `CREDENTIAL_REQUIRED` (no eligible binding), `REAUTHENTICATION_REQUIRED` (sign-in required) or `ACCESS_REQUIRED` (grant/approval required). `CREDENTIAL_REQUIRED` must name the affected consumer slot or issuer input. The other two codes may omit the slot to refer to the operation's own issuer or credential. Admit the raw `CredentialFailure` from the status trailers and require a matching, domain-qualified `ErrorInfo`; use only the gRPC code if the details are absent, malformed or unrecognized. Preserve cancellation and deadlines. Do not put provider prose in a status or its details.
   For plugin issuer calls, only that issuer's declared `Requires` inputs are in scope for a slot-specific failure. The plugin and host each discard the whole detail and keep only the gRPC class if an explicit slot is not declared for that call; neither may treat it as a slotless request about the issuer itself.
   If `SourceFor` or `Get` fails during `CreateClient`, map the first two codes to resource `UNAUTHORIZED` and the third to `FORBIDDEN`. Both are [reviewed resource codes][domainerror]; [`wireStatus`][statuscodec] maps them to gRPC `Unauthenticated` and `PermissionDenied`, respectively. The host correlates the resource failure with the precise credential-plane status for the same binding and start. No new resource error code, status detail or readiness phase is needed.
   Native gRPC and Go interruptions take precedence over credential requirements in a joined error. Conflicting requirements project only their reviewed class. Unrelated native errors keep their identity. A trusted provider which explicitly constructs a public resource error message is publishing that message on the existing resource lane; do not put credential data in it.
4. **Bind to an authenticated principal.** Require mutually authenticated TLS on the primary and brokered channels with the intended peer/process. The host's bind indication and the credential server's own [peer TLS check][peercheck] are both required; neither can stand in for the other. Do not derive identity from caller-supplied plugin IDs, manifest strings, loopback location, diagnostic metadata or a broker ID alone. Do not downgrade to plaintext.
5. **Authorize each use.** Check consumer process, slot, binding revision, type, target, policy/grant, parent dependencies, maximum TTL and interaction mode. Fence a result after upstream calls and at every watch delivery. Reject untrusted claim values or labels in UI metadata and do not copy material into either. A privilege tier is not an authorization input. Do not let an issuer select arbitrary inputs or a consumer use parent handles to retrieve upstream material.
6. **Callbacks must be reentrant.** A host may be inside a plugin RPC when the same plugin calls `Get`. Its callback handler must need **no lock held by the host across that outbound call**. This includes connection load, profile save, watch refresh and start, and a plugin that is both issuer and consumer. Snapshot authorized state under a short lock, release before plugin calls, then fence before publishing. Do not require an already-started native client to authorize its own bootstrap. Discovery without a selected profile must not silently pick one ([`Controller.LoadConnections`][load]).
7. **Bound interaction and invalidate honestly.** Require explicit interactive intent and trusted, constrained destinations. Validate HTTPS origins and loopback state/redirects; never open arbitrary plugin URLs or run pasted commands. Stop serving on revocation or target rejection; an `Observe` failure is unknown, not success. Keep all parent dependencies for invalidation and reauthorization. Cache state never proves that the external connection or lease is live.
8. **Treat the host as the trust boundary.** The plugin SDK checks what an author's callback returns: declared types, material schemas, sizes, lease expiry and metadata-only discovery. It sanitizes callback errors before returning to middleware. A plugin's gRPC interceptors are its own code; rewriting the request or reply is the plugin choosing different data. The host independently admits the bytes it receives, checks the decoded result against its negotiated roles and pinned declarations, and refuses any mismatch. It does not rely on checks in the plugin process.
   On a protected unary RPC, middleware may invoke the native handler at most once. Repeating it could issue twice or retain an unbounded collection of abandoned replies. On replacement or refusal the SDK wipes only its own abandoned mutable buffers, never the middleware's storage or the provider's original.
   The host caps requests it sends and replies it accepts at 1 MiB; on the server, credential admission refuses requests larger than 1 MiB after receipt, so the existing 32 MiB server-wide receive limit bounds the frame buffered first. Credential methods do not use per-method server limits because of a separately tracked data race in the transport's per-method abort path.

## Compatibility and rollout order

| Peers | Required outcome |
| --- | --- |
| New host, old plugin | No `credential` advertisement: do not dispense, negotiate, bind or call. Existing native authentication remains available; do not manufacture slots from the profile. A missing optional RPC can be `UNIMPLEMENTED` (compare [`UnimplementedPluginLifecycleServer.BindHostServices`][unimplemented]); it is not a version negotiation strategy. |
| Old host, new plugin | Without negotiation a required slot fails locally with `CREDENTIAL_REQUIRED`; a native start returns only resource `UNAUTHORIZED`. Never fall back to files, settings or a private overlay. An old parser may ignore the name in a mixed manifest ([`PluginMeta`][manifest], [`Validate`][manifestvalidation]); v1 does not promise install-time refusal. |
| Both support `credential`, exact versions differ | Fail the capability explicitly before material, type import, callback use or prompting. No range negotiation, stripping unknown fields or probing older message shapes. |
| Both support the same version | Enable only mutually advertised features, independently per process and role. A successful handshake is not an access decision. Unrelated capabilities are unchanged. |
| Old host, new plugin, extension | The host offers no extension, so the plugin names none, sends none of their fields and refuses them from the host. A plugin whose declarations need one (issuer parameters, the AWS type) is not described to that host: it fails closed at `Declarations`, not later. |
| New host, old plugin, extension | The plugin names no extension: the host sends none of their fields, refuses one which arrives and uses only what the first release declares. |
| Old host, new plugin, presentation | The host offers no presentation, so the plugin names none and describes itself without any: exactly the declarations of a plugin built before the feature. It loads, since presentation is no condition of loading, and the host uses its own words. |
| New host, old plugin, presentation | The plugin names none and sends none; the host shows what the plugin declared, which is nothing, and uses the canonical table for a `core` type and its own words for the rest. A host refuses presentation from a plugin which did not negotiate it (`DataLoss`). |
| Old host, new plugin, revocation handle | The host offers no handle, so the plugin names none, states none (the SDK omits the handle and the `Unrevocable` statement) and is sent the private state on `Revoke` and `Observe`, as before. It loads and issues as it always did, and nothing about it is journaled for revocation. |
| New host, old plugin, revocation handle | The plugin names none and states none, so the host has no handle: it holds nothing but the private state to revoke an explicit or verified issuer by, and it must not persist that, so it does not serve those issuers. A `ttl-bound` issuer is unaffected. |
| New host, new plugin, revocation handle | Both negotiate it: an issuer which declares revocation states, with every lease, a handle or `Unrevocable`, or the result is refused (`DataLoss`). The host journals the handle and never the state, sends that handle on `Revoke` and `Observe`, and settles an unrevocable lease as unknown without a call. |
| Plugin downgraded after the host journaled a handle | The new bind did not negotiate the feature, so the host cannot address the lease: it settles the journal entry as unknown and never calls the issuer. A bind which did negotiate the feature refuses a `Revoke` carrying private state (`InvalidArgument`). |
| Old host, new plugin, the issuer's result refused by the SDK | The plugin answers with `DataLoss`, where a plugin built on `v0.32.0` or earlier answered `Internal`. No field or feature is involved, so there is nothing to negotiate. No host built on `v0.32.0` or earlier calls an issuer: it offers no issuer role, so a plugin is never asked. A host which serves issuers maps `DataLoss` to a permanent refusal and parks the recipe. |
| Old plugin which declares an issuer named `stored` | A host built on this SDK refuses its inventory (`DataLoss` at `Declarations`): `stored` names the host's own store, and the first release did not reserve it. Rename the issuer in the plugin before the host adopts this SDK. A host on the first release still accepts it. |

1. **Host first.** Release host support for the `credential` capability name, exact negotiation and bind, protected storage, policy, cache, interaction, safe statuses, configuration fencing and teardown. To old plugins this is an unused optional capability. The host may link a new SDK before any plugin requires it.
2. **Then participating plugins.** Rebuild opt-in plugins and add only `credential` to the manifest's capability list. There is no new manifest block: the peers negotiate roles and required slots fail closed at runtime. Keep old native-only plugins working; migration is user-authorized import, bind and confirmation, not copying secrets into an overlay.
3. **Later, separately breaking.** Only after old users and plugins can migrate, consider removing `Connection` private data and its [accessors][privatemap]/[constructor options][connopts], `LastRefresh`, `ExpiryTime`, `IsAuthed` and the private overlay path ([`Connection`][connection], [`IsAuthed`][isauthed], [overlay transport][overlaywire]). Audit non-credential private configuration first. Version 1 neither removes these APIs nor changes resource wire 3 to carry credentials.

## Implementation slices

Each slice is one reviewed pull request, in this order. Do not tag a release until slice 4 is in.

1. **Implemented:** the [proto package and generated bindings](#version-1-package-and-contracts), strict wire admission, and exact version and feature negotiation. No capability registration or service wiring is part of this slice.
2. **Implemented:** the [`pkg/credential` author API](../pkg/credential), plugin-side type/issuer handlers, matching host client and `credential` capability vocabulary. A host can negotiate, pin declarations to the installed owner and discover candidates without binding. A plugin that does not register the capability does not advertise it.
3. **Implemented:** the authenticated, channel-bound host callback, `AttachSources`, `Source`/`SourceFor`, generation snapshots, and scoped issuer inputs and prompts. Material remains unavailable without a bind.
4. **Implemented:** the standard-library [HTTP adapter](../pkg/credential/credentialhttp) and public [credentialtest harness](../pkg/credential/credentialtest).
5. **Implemented in v0.31.0:** the [extensions](#extending-version-1): consumer target, issuer audience and parameters, inputs on `Revoke` and `Observe`, the AWS canonical type and the reserved `stored` issuer ID, each behind a negotiated feature, with harness support.
6. **Implemented in v0.35.0:** [presentation](#describe-types-fields-issuers-and-slots) behind `credential.presentation.v1`, with `credential.CanonicalTypes()` holding the English presentation of every canonical type, and harness support.
7. **Implemented in v0.43.0:** the [revocation handle](#name-a-lease-by-its-revocation-handle) behind `credential.revocation-handle.v1`, so that a host persists what `Revoke` needs and never an issuer's renewal state: an issuer states a handle, or that a lease is unrevocable, with every lease; a host serves a revoking issuer only on a bind which agreed it; and `credentialtest` mounts either host (`WithFeatures`).
8. Implement the host outside this repository.

## Testing

[`credentialtest.Mount`](../pkg/credential/credentialtest) runs an isolated, in-process plugin and scripted test host. Both use the real go-plugin broker's temporary OS sockets, mutually verified TLS, channel observers, proof, strict frame admission and both credential services; only the host's decisions are scripted. **This is test support, not a production host or a security policy.** It applies the host prerequisites it can express (valid lease scripts for a consumer's slots, candidate keys from `Discover`), not a production host's grants, storage or policy, so a passing test shows that a plugin handles the host contract, not that a particular host would authorize it. The obligations under [Host integration](#host-integration) are requirements for the future production host, not claims about the fake.

Importing the package mounts nothing and installs no clock, broker or hook. It links the same packages as `pkg/credential`, and so the strict gRPC codec that `pkg/resource/v2/plugin` registers process-wide: a program which already imports the SDK or `pkg/credential` is unchanged, while a program which imports neither gains that codec. Cold-process tests compare all three imports. Only mounted instances use a fake clock, and each owns its own.

**Time moves only through `Advance`.** The mounted clock starts at the wall-clock instant of `Mount` (or at exactly the `WithStartTime` instant, years 1000 through 8999; `Mount` refuses anything else, and a nil, zero-value or instant `WithClock` clock), stays frozen, and every mounted peer reads it, never `time.Now`. An issuer under test which computes expiry from `time.Now` is therefore judged against a clock that does not follow it once `Advance` has moved the harness: after `Advance`, use `Harness.Now`, or give the issuer the fake clock you pass to `WithClock` (the pattern of [`exectest.WithClock`][exectest]). `Mount(t, owner, opts, ...Option)` takes options so mount policy can grow without a second constructor. A plugin built outside this module needs the SDK's gRPC fork replacement (see [Source-session transport](resource-v2-api.md#source-session-transport)).

`Mount` offers every [extension](#extending-version-1) by default except `credential.revocation-handle.v1`, which no released host offers yet: a `Mount` is the host a plugin meets today. `WithFeatures(protocol.FeatureRevocationHandle)` mounts the host which does offer it (below), and `WithoutFeatures(protocol.FeatureTarget, …)` mounts a host which predates some of the others, to see how a plugin behaves against it. To mount a host which offers none, name the first six: `WithoutFeatures(protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureParameters, protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials, protocol.FeaturePresentation)`; a plugin whose declarations need one of them (all but presentation) then fails `Mount`, as it fails `Declarations` against such a host. `Harness.ReportedTargets(slot)` returns the target each `Get` and `Watch` of a consumer slot reported, and `PinTarget(slot, claims...)` makes the scripted host refuse, with `credential.ErrAccessRequired`, a report which differs from the one it pins, as a host which authorized one target would. For an issuer, `Attempt.Parameters` supplies the parameter values of an `Issue`, which the SDK validates as in production, so a set which breaks the declaration fails before the issuer runs; `Harness.Audience(result)` returns the audience the issuer reported. `Harness.Declarations()` returns the declarations the scripted host received, so a test sees a plugin as a host does: with its presentation on a host which offers `credential.presentation.v1`, and without it, but still loaded, on one mounted with `WithoutFeatures(protocol.FeaturePresentation)`. `ExampleMount_target`, `ExampleMount_parameters` and `ExampleMount_presentation` show them. A plain `Mount` sends an issuer which declares revocation its private state on `Revoke` and `Observe`, as every host does today, and the SDK omits the handle the issuer returned. `WithFeatures(protocol.FeatureRevocationHandle)` mounts the host which is coming: it names the lease by the revocation handle the issuer returned (`Harness.RevocationHandle(result)` reports it) and sends no private state; an explicit or verified issuer which states neither a handle nor `Unrevocable` is then refused at `Issue` with `DataLoss`, and a lease which `Harness.Unrevocable(result)` reports is settled unknown, without a call to the issuer, as a host settles it. The issuer's own code reads its lease from one or the other, which the SDK cannot hide, so test an issuer which declares revocation on both hosts. `ExampleMount_revocationHandle` shows both.

`ExampleMount_provider` and `ExampleMount_consumer` in [`credentialtest`](../pkg/credential/credentialtest) show a provider whose issuer needs one input and a prompt, and a managed consumer reaching `httptest.NewTLSServer`; the [author tests](../pkg/credential/credentialtest/author) cover both in depth. Mount real `PluginOpts` callbacks to script provider results. For a consumer, `Bind` attaches ordered leases to declared slots (the mount itself already ran the protocol bind) and `Start` runs a real managed generation. A lease script which breaks a rule (an undeclared slot, a type the slot does not accept, missing or oversized material, no expiry, an undefined revocation class, a non-increasing revision, a handle which an earlier withdrawal denied, including one denied while `Bind` was running) fails at `Bind` with a clear error, not later as an opaque delivery failure. Three kinds of script which the SDK can never deliver are not yet caught there and fail every `Get` with `Internal`: a renew-after hint beyond the lease's expiry, and an issuer reference with no plugin or no issuer. So does a lease whose expiry lies beyond its maximum lifetime when it is delivered. Those are the rules of a consumer's `Bind` script; an issuer input is a different contract (below). `Advance`, `Rotate` and `Withdraw` drive expiration, replacement and local withdrawal without wall time; withdrawing a lease fences every lease issued through it, including through an issued intermediate that no slot holds and every revision of an issued lease which a slot may still serve after later renewals. `Advance` resolves a whole tick before it announces any of it, so a watcher hears the same sequence whatever order the harness visits the bindings in. A replacement is never announced as active if a parent of it is gone when the tick ends: one which a withdrawal before the tick already denied ends the binding unbound, as `Rotate` leaves it, and one whose parent expires or is withdrawn in the same tick is not announced either. `Remove` revokes old references before removing the profile; `Retire` ends the bind. An open watch ends as it would behind a real host: when its profile is removed or rebound, with `ErrSourceRetired` or a gRPC `PermissionDenied` status (both mean that the source is gone, so a test asserts the pair, not one value; a `Get`, `Invalidate` or first `Recv` which races the revocation ends with the same pair), and with the unauthenticated class when `Retire` ends the bind. `Calls`, `Count` and `AssertCalls` expose only operation names (the exported `Method` constants; an unknown name fails the test), declared slots/issuers, prompt kinds and revisions, not protected arguments. The history counts what reached the plugin or a host callback, recorded when the plugin admits a frame and before any author code runs: a refusal the harness or the SDK made before anything left the host is not an operation and is not recorded, and a frame the host stopped waiting for (a cancelled or timed-out `Issue`, `Renew` or `Resume`) is recorded whenever the plugin admits it, even after that call returned. The issuer may still run for it: the request can reach the plugin, and the issuer can start, after the host stopped waiting; if the frame is still parked when the plugin sees the cancellation it is refused at native entry and the issuer does not run, and the host cannot tell which. So the history does not say whether a pending receipt is spent (below). `Call` cannot be written positionally. No keychain, browser or sleep is required.

Use `Validate`, `Describe` and `Import` for type handlers. `Discover`, `Issue`, `Renew`, `Revoke` and `Observe` call the corresponding issuer RPCs; `Resume` repeats an `Issue` or `Renew` with the sealed continuation and is not a separate wire method. `Issue` accepts only a key from the issuer's latest `Discover`. Each attempt gets fresh callback references and a fresh operation ID, while a continuation keeps the identity of its input leases: an omitted handle repeats the first attempt's, and a revision may advance but never decrease below one the plugin already received, even in an attempt whose issuer then failed. The harness dispatches with exactly the inputs the test supplies, as given: it judges neither an input's type, its material, its expiry or lifetime nor its revocation class, because the SDK's adapter judges all of them only when the issuer fetches the input, and refuses a defective one with `Internal`. An issuer which never fetches a defective input succeeds and one which fetches it is refused, exactly as behind a real host (a twin test compares the harness with the real adapters for each kind). Before dispatch the harness refuses only the host's own prerequisites: an undeclared input name, an input whose identity changed or whose revision went back within a chain, and an input which a withdrawal denied. An input which expires while an attempt is running withholds that attempt's lease, and a later attempt which supplies the same input is dispatched like one which expired between attempts. A real host which hands over an input with a handle, revision, issuer or revocation class missing is refused at fetch; the harness fills those four as `Bind` does (a fresh handle, revision 1, the test issuer, `TTLBound`), and an omitted issuer does not repeat on a continuation, so name it again. A declared input the test leaves out is simply not delivered, so the issuer's own handling of it (the typed `ErrCredentialRequired`, a fallback, a silent renewal that needs none) is what the test observes, judged by the SDK's real adapter. A pending receipt is spent as soon as its request is handed to the transport, whatever follows: success, failure, cancellation, a deadline or an issuer which never started. The outcome of a cancelled or timed-out attempt is unknown, here as for a real host, so the same ticket is never offered again; only a refusal the harness makes itself before handing anything over (a refused input, a retry hint not yet due, a context which had already ended) leaves the receipt unspent. After a cancellation the spent receipt is refused like any stale one and a new `Issue` runs the flow again; a cancelled `Renew` leaves its receipt, which may be renewed again. An issuer must make a repeated resume of the same pending handle safe. Use `Attempt.Inputs` and exact `PromptReply` challenges to script presentation, denial, cancellation or timeout. A form or loopback answer is returned to the issuer only on an authorized interactive resume. Advance the fake clock past the retry hint before an unattended poll of a pending receipt; an authorized interactive answer may resume at once. An issued `IssuerResult` holds no material. To inspect or bind the projection, provide a zero `Attempt.Lease`, keep its bytes immutable while bound, then `Wipe` after retirement.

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

- **Canonical types:** The [eight core schemas](#model-and-terms) fix the v1 field names and formats. No automatic OAuth token-set projection to bearer. `core.aws-credentials/v1` needs `credential.aws-credentials.v1`.
- **Presentation:** Titles, descriptions, categories, icons, groups and the labels, help, placeholders, defaults, choices and order of fields are [optional, plain text with limits](#describe-types-fields-issuers-and-slots) behind `credential.presentation.v1`. The categories are a closed list and an icon is a glyph ID, never a URL or an image. Presentation is omitted toward a host which did not negotiate it, is no condition of loading, and is inherited by a subtype field by field. The canonical types have English presentation in the SDK, which a host uses for a `core` type; a plugin cannot change it.
- **Privilege tier:** An issuer may declare an ordinal in its own named scale. Use it for display and for ordering candidates within that issuer and scale, never for authorization.
- **Discovery:** `Discover` is a bounded pull, with no discovery watch. `Source.Watch` is for replacements of an authorized lease.
- **Manifest and refusal:** Add only the `credential` capability name, no new manifest block. Release the host first, negotiate at runtime and fail an unnegotiated required slot with `CREDENTIAL_REQUIRED`.
- **Strict wire:** This capability adds a package and defines the reserved envelope fields in its first descriptor. A field added later follows [one rule](#extending-version-1): it is admitted only behind a negotiated feature, so an unupgraded peer neither receives nor accepts it.
- **Authenticated bind:** The host sets `channel_authenticated` true only for mutually authenticated TLS; the credential server also verifies the gRPC peer's TLS chain as in [`relatedUnary`][peercheck]. Either check failing means no material.
- **Binding changes:** The host retires that connection's generation through its configuration-change path and supplies fresh source refs before the next admitted start. The SDK attaches them per generation at [construction][generation], without changing profile equality.
- **Native start errors:** For `SourceFor` or `Get` failures in `CreateClient`, return existing resource `UNAUTHORIZED` for credential/reauthentication required and `FORBIDDEN` for access required ([allowlist][domainerror], [codec][statuscodec]). The host correlates that error with the binding's precise credential-service status; v1 adds no resource code or detail.
- **Revocation and parentage:** A pasted static secret is `ttl-bound` with `static` expiry; the UI must distinguish local deletion from revocation at the service. `parent_leases` records every direct input so the host can fence all dependencies.
- **Adapters:** Only the standard-library HTTP adapter ships in the core module. The [client-specific rejection hooks](#consume-one-slot-in-a-managed-http-client) live in consuming plugins first, in a shared module only when two plugins need the same adapter; [`go.mod`][deps] need not gain client-go, cloud SDK, registry or SSH dependencies.

### Still open

- Install-time refusal for older hosts belongs to the SDK's separate manifest-versioning work. Version 1 relies on [release order and runtime refusal](#compatibility-and-rollout-order).
- Applying the [extension rule](#extending-version-1) to the SDK's other strict roots is for their owners; an older [strict reader][strictfields] there still rejects a newly sent unknown field even when protobuf calls it optional.

[hooks]: ../pkg/resource/v2/provider_options.go#L77-L141
[load]: ../pkg/resource/v2/controller_inventory.go#L12-L40
[controller]: ../pkg/resource/v2/controller.go#L128-L194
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
[capnames]: https://github.com/omniviewdev/plugin-sdk/blob/v0.24.0/pkg/types/capability.go#L9-L71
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
[wireversion]: ../pkg/resource/v2/domain.go#L13-L14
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
