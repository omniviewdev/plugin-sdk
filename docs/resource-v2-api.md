# Resource v2 API reference

**API status:** This reference targets SDK v0.45.0 with resource RPC wire `5` and host callback broker `2`. Rebuild hosts and providers together when changing wire versions. Optional action features are negotiated separately on wire `5`.

[Documentation home](README.md) · [Quickstart](quickstart.md) · [Resource tasks](resources.md) · [Connections](connections.md) · [Agent-only work](capabilities.md#agent-only-work)

Use this page to find interfaces, request fields, capabilities, values, and errors. Migrate and rebuild resource consumers together; no legacy resource-method fallback is provided. Use [advanced contracts](resource-v2-contracts.md) for admission edge cases, ownership, limits, and historical design rationale.

## Responsibilities and source map

| You need to… | Public surface | Source |
| --- | --- | --- |
| Discover types and support | `Provider`, `Catalog`, `ResourceType`, `Capability` | [domain.go](../pkg/resource/v2/domain.go) |
| Implement finite operations | `Getter`, `Enumerator`, `NativeQuerier`, `Mutator`, `Actioner` | [domain.go](../pkg/resource/v2/domain.go) |
| Declare actions and schemas | `action.Descriptor`, `action.Schema`, `action.Event` | [pkg/action](../pkg/action) |
| Report affected native resources | `action.EventAffected`, `action.AffectedFrame`, `action.AffectedResource` | [Affected-resource receipts](#affected-resource-receipts) |
| Compose callbacks and clients | `NewController`, `Config`, `Registration`, `Lifecycle` | [provider_options.go](../pkg/resource/v2/provider_options.go), [connections](connections.md) |
| Build exact bodies | `Value`, `JSONToValue`, `ValueFromNative`, `NativeFromValue`, `TimestampValue` | [value_json.go](../pkg/resource/v2/value_json.go), [domain.go](../pkg/resource/v2/domain.go) |
| Classify failures | `ResourceOperationError`, `NewError`, `ErrorClassifier`, `ErrorCode` | [errors.go](../pkg/resource/v2/errors.go) |
| Add metadata or streams | Optional ancillary and update interfaces | [Optional extensions](#optional-extensions) |
| Declare what history may record | `ResourceType.History`, `FactField.Track`, `HistoryPolicy.LabelDisposition` | [History declarations](#history-declarations), [history.go](../pkg/resource/v2/history.go) |
| Register plugin process | `sdk.RegisterResourcePlugin` | [Runnable quickstart](quickstart.md) |
| Add exec, logs, metrics, forwarding, or tools | SDK capability registration | [SDK capabilities](capabilities.md) |

Providers define native semantics. The host authorizes access, issues authority, and pins accepted catalog observations. Transport adapters and generated protobuf messages are not required in provider handlers.

A provider that could not read some types names them in `Catalog.Unread` as selectors of `pkg/typeselect`: at most `MaxCatalogUnread` (64), sorted, none twice; with more, it states `*`. A type in `Types` is there, even when a selector matches it; else one matched by `Unread` is not known; else it is not there. `Coverage` does not change. `ValidateAuthoredCatalog` holds tests to the rules; a live list that breaks one is repaired as it is sent. The SDK's `Controller` binds `Unread` into `Revision`; a provider of its own changes its revision itself. The member is sent only to a host that announced `catalogUnread`.

`CatalogRequest{Route, Refresh}` separates observation from discovery. Default `Refresh: false` observes installed support without native discovery or schema acquisition. Explicit eligible refresh owns its discovery errors and cannot poison ordinary observation of a valid snapshot. Initial native identity, scope, and discovery remain mandatory and fail closed. Optional schema resolution never enters the support revision.

## Construction and examples

Only `Catalog` is required. Lifecycle, enumeration, writes, and source sessions are independent choices. `native` means provider-specific data, not Kubernetes data.

`pkg/resource/v2/domain.go` — contextual interface excerpts from [source](../pkg/resource/v2/domain.go). These declarations use the package's `context` import and domain types.

```go
type Provider interface {
	Catalog(context.Context, CatalogRequest) (Catalog, error)
}

type Getter interface {
	Get(context.Context, GetRequest) (Record, error)
}

type Enumerator interface {
	Enumerate(context.Context, EnumerateRequest) (SourcePage, error)
}

type NativeQuerier interface {
	NativeQuery(context.Context, NativeQueryRequest) (SourcePage, error)
}

type Mutator interface {
	Mutate(context.Context, MutationRequest) (Record, error)
}

type Actioner interface {
	Action(context.Context, ActionRequest) (Value, error)
}
```

Choose either composition:

1. Use `NewController(Config[T])` for callback dispatch, catalog binding epochs, admission, and result fences.
2. Implement `Provider` directly when you own those behaviors. See [custom provider generations](resource-v2-contracts.md#route-qualified-admission).

A controller without `Lifecycle` is valid. Its operation callbacks receive a nil client. Start with the [embedded notes plugin](../examples/resource-plugin); use [connections](connections.md) only when you need managed clients.

### Operation capability lookup

Support requires both a positive, matching scoped catalog capability and an implementation. A controller's broad method set does not advertise support.

| Catalog operation | Direct interface | Controller callback | Request → result |
| --- | --- | --- | --- |
| `OperationGet` (`get`) | `Getter` | `Registration.Get` | `GetRequest` → `Record` |
| `OperationEnumerate` (`enumerate`) | `Enumerator` | `Registration.Enumerate` | `EnumerateRequest` → `SourcePage` |
| `OperationNativeQuery` (`nativeQuery`) | `NativeQuerier` | `Registration.NativeQuery` | `NativeQueryRequest` → `SourcePage` |
| `OperationCreate` (`create`) | `Mutator` | `Registration.Mutate` | `MutationRequest{Operation: "create"}` → `Record` |
| `OperationMutationUpdate` (`mutationUpdate`) | `Mutator` | `Registration.Mutate` | `MutationRequest{Operation: "update"}` → `Record` |
| `OperationDelete` (`delete`) | `Mutator` | `Registration.Mutate` | `MutationRequest{Operation: "delete"}` → `Record` |
| `OperationAction` (`action`) | `Actioner` or `StreamingActioner` | `Registration.Action` for finite actions, `Registration.StreamAction` for streaming ones | `ActionRequest` → `Value` or action events |
| `OperationSourceUpdates` (`sourceUpdates`) | `SourceProvider` | `Registration.Source` | `SourceOpenRequest` → snapshot and changes |

Create, mutation update, and delete are independent. Source updates never admit a write. Discovered actions also need action descriptors; action discovery remains optional for native callers.

### Controller registration lookup

| Field | Meaning |
| --- | --- |
| `Config.Catalog` | Required route-qualified discovery callback |
| `Config.Registrations` | Exact-type callback registrations |
| `Config.ResolveRegistration` | Optional dynamic resolver; return the requested type and matching route |
| `Config.DynamicSources` | Advertise dynamically resolved source callbacks during feature negotiation |
| `Config.DynamicStreamingActions` | Advertise dynamically resolved `StreamAction` callbacks during feature negotiation |
| `Config.ConnectionActions` | Actions of a connection, which have no resource type: descriptors with `connection` scope and their `Action` and `StreamAction` handlers, which receive the route's leased client. A descriptor with a `ConnectionOwner` runs on the owner's connection instead: see [connection actions on another plugin's connection](#connection-actions-on-another-plugins-connection) |
| `Config.PluginActions` | Actions of the plugin itself, which have no route: descriptors with `plugin` scope and their `Action` and `StreamAction` handlers, which receive no client |
| `Config.Lifecycle` | Optional configured-client ownership; [setup](connections.md#choose-client-ownership) |
| `Config.ErrorClassifier` | Fallback classification after registration classifier declines |
| `Registration.Type` | Exact opaque type, never a wildcard |
| `Registration.Connection` | Restrict to one explicit route; empty permits any explicitly supplied route |
| `Registration.Scope` | Optional additional scope restriction; nil does not bypass catalog admission |
| `Registration.Source` | Emit the snapshot boundary and subsequent changes for an admitted source |
| `Registration.Action` | Serves the finite actions (`Streaming: false`) of the type |
| `Registration.StreamAction` | Serves the streaming actions (`Streaming: true`) of the type; a streaming request to a registration without it is `UNSUPPORTED` |
| `Registration.Actions` | Optional descriptors of the type's instance and type actions, each on the lane its descriptor names; when supplied, undeclared action names are rejected |

Overlapping registrations for the same operation fail at dispatch. Keep registration scopes and lifecycle configuration immutable after construction.

## Route-qualified admission

Identity and access are separate:

| Type | Required information | Not… |
| --- | --- | --- |
| `ResourceAddress` | `Provider`, host-issued `Authority`, opaque `Type`, identity `Scope`, opaque `ID` | A connection selector |
| `ResourceReference` | `Address`; optional `Incarnation` observation | A source revision |
| `Subject` | `Route`; optional `Reference` (nil is connection-wide) and, with a `Reference`, optional `Part` (opaque `Kind` and `Name`) | An identity of its own: only the address of its `Reference` identifies |
| `AccessRoute` | Explicit `Connection` | Identity, permission, or an implicit default |
| `ReadTarget` | `Route`, `Provider`, `Authority`, `Type`, query `Scope`, `Representation` | A host query plan |
| `EnvironmentIdentity` | `Scheme`, `ID`, `Strength`, optional `Exclusive`; a list is declared per `ResourceType` | Authority, permission, or a profile or endpoint name |
| `DurableReference` | `Environment` fingerprints, `DurableAddress` (`Provider`, `Type`, `Scope`, `ID`); optional `Incarnation` | An authorization identity |

`NativeAuthorityHint` is metadata only. Equal hints do not grant authority or establish sharing. Its `ID` outlives the process of the plugin: a host takes another ID of the same `Scheme` on a connection for another system and may ask the person before anything goes on. Leave the hint out where nothing native says an ID.

`AddressKey(address)` encodes a `ResourceAddress` as one canonical string tagged `AddressKeyVersion` (`omniview.address.v1`): a JSON array of the version, `Provider`, `Authority`, `Type`, the scope as `[dimension, value]` pairs ordered by dimension, and `ID`, written without HTML escaping or a trailing newline. It fails for an address `ValidateAddress` refuses. The key includes the host-issued `Authority`, so it is the key for authorization and for identity inside a host window: it changes when the host retires an authority, and one object reached through two authorities has two keys. [`DurableAddress.Key`](#durable-identity) leaves the authority out and is the one that holds across connections. The incarnation is part of neither key. Equal keys never grant access and never permit sharing a body, cache or projection between routes.

A `Subject` names what a caller points at: a `Route`, a `ResourceReference` and optionally one `Part` of the resource, such as a container of a pod or a condition of a node. `Part.Kind` and `Part.Name` are opaque text that the plugin owning the resource defines; the SDK never parses them. A `Subject` whose `Reference` is nil is connection-wide: it names the connection its `Route` selects and no resource, such as the CPU of a whole cluster. `IsConnectionWide` reports it. It has no address and so no `AddressKey`, and it carries no `Part`. `ValidateSubject(subject)` checks a `Subject` whole: the route and the reference as their own JSON decoding does, a `Part` only with a reference, and each of `Part.Kind` and `Part.Name` not empty, valid UTF-8 and at most `MaxPartTextBytes` (256) bytes. Its errors are fixed words that never contain the text they refuse: `RESOURCE_LIMIT` for a part text that is too long, `INVALID_REQUEST` for anything else. Two subjects name the same resource when the `AddressKey` of their references' addresses is equal. A nil `Part` means the whole resource. A nil `Reference` and a nil `Part` are omitted from JSON, and `Subject` has no JSON methods, so a type that embeds it keeps its own members in the same object.

```mermaid
sequenceDiagram
    participant Host
    participant Provider
    Host->>Provider: Catalog(explicit route)
    Provider-->>Host: Types, capabilities, bound revision
    Note over Host: Authorize target and operation, then retain accepted observation
    Host->>Provider: Operation(explicit route and representation, pinned context)
    Provider-->>Host: Validated result or classified error
```

| Observation helper | Use |
| --- | --- |
| `WithCatalogRevision` | One explicit observation for a single-route source call |
| `WithCatalogRevisionForRoute` | Observation keyed by exact provider and route |
| `CheckCatalogRevisionForRoute` | Check current catalog against the selected observation |
| `NewCatalogBindingEpoch`, `BindCatalogRevision` | Custom-provider binding generations; controllers handle these automatically |

Pins are observations, not permissions. Do not replace a stale accepted pin with a fresh cached revision. Required missing or stale observations return `RESET_REQUIRED`.

A plugin no longer resolves links across routes, so discovering relationships pins the source route only. A read of a linked resource is a separate read of its own route and needs that route's own accepted observation. Qualified observations override defaults; duplicates fail closed. See [full pin rules](resource-v2-contracts.md#route-qualified-admission).

The controller retains its configured native-generation lease through admitted
work and rejects late results of reads and dry runs after cancellation or
retirement. What a mutation or an action answered stands, also when the catalog
changed while it ran. An advertised
catalog/descriptor observation is not replaced with a fresh one to make a stale
request succeed. These fences are not rollback guarantees: a native side effect
may have begun before cancellation or retirement is observed.

An open source is checked against the catalog when it opens, and again only after
the plugin calls `Controller.CatalogChanged`. **Call it each time `Config.Catalog`
or `ResolveRegistration` starts to answer something else** (access was revoked, a
type was installed or removed), once the new answer is served. The next thing an
open source emits is then checked first: a source whose own contract is no longer
offered ends with a `bindingChanged` reset, and any other goes on. No timer reads
the catalog, and neither the transport nor the host checks a second time, so a
plugin that does not call it keeps its open sources on the contract they opened
with. A provider that is not a `Controller` ends its own sources.

`SourceEmitter.Snapshot` and `Changes` take a batch of any length and send it in
order, in as many frames as the session's limits need. A frame of several
records also stays under 256 KiB, because a host holds far more than the wire
size of a dense object while it admits a frame. A larger record travels alone.

### Durable identity

`Authority` is host-issued and connection-local. The host retires it when a connection stops, when its endpoint or credentials change, and on the first catalog observation after a restart, so it cannot name a resource across those events. Use it, and `ResourceAddress`, for authorization, consent, call binding and reference currency, exactly as before.

History and correlation need an identity that survives those events. A provider declares fingerprints of the target per `ResourceType` as `Environment`, a list of `EnvironmentIdentity{Scheme, ID, Strength, Exclusive}`. Each is a fact about the target itself, and a connection declares only what its caller can read, so connections to one target with different permissions declare different fingerprints:

| Field | Meaning |
| --- | --- |
| `Scheme` | Kind of fact with its version, such as `kubernetes.root-ca.v1`; unique within one provider |
| `ID` | The value; at most `MaxEnvironmentIDBytes`, no control characters |
| `Strength` | `strong` identifies the environment, so a provider emits it only when the value is unique to one environment in practice. `weak` is a correlation hint that unrelated environments may share or that comes from local configuration; it never identifies |
| `Exclusive` | A strong fingerprint of which one environment has exactly one value at a time, such as a namespace UID, unlike a CA bundle that rotates |

`SameEnvironment(a, b)` is true when the declarations share a strong fingerprint and no exclusive scheme carries different values. The exclusive veto matters because strong fingerprints can be shared by different environments: minikube profiles on one machine share a root CA, so the CA alone would join them unless their namespace UIDs, which are exclusive, differ. The relation is not transitive across partial declarations, so a store resolves environments by merging every record that shares a fingerprint with a declaration, applying the same veto, and never by comparing declarations pairwise. Fingerprints cannot tell apart two clusters restored from one backup; a store must split them once their objects diverge, which shows as the same object observed concurrently with conflicting incarnations.

| Provider | `Scheme` | `ID` | Strength |
| --- | --- | --- | --- |
| Kubernetes | `kubernetes.namespace-uid.v1` | UID of the `kube-system` namespace | strong, exclusive |
| Kubernetes | `kubernetes.root-ca.v1` | SHA-256 of the SubjectPublicKeyInfo of one root CA certificate; one entry per certificate | strong |
| AWS | `aws.account-region.v1` | `<partition>:<account ID>:<region or global>` | strong |
| Database server | `postgres.system-identifier.v1` | Value of `pg_control_system().system_identifier` | strong |

Never derive a fingerprint from a local path, a profile or connection name, an endpoint URL, or a credential; an identifier read only from local configuration may be a weak hint at most. A provider that cannot establish a fact omits it, and a type with no strong fingerprint has no durable identity. A provider that changes what an `ID` means must issue a new `Scheme`. `Environment` is limited to `MaxEnvironmentIdentities` entries.

`NewDurableReference(environment, reference)` drops the authority and returns the `DurableReference` of a `ResourceReference`: the declared fingerprints, a `DurableAddress` (provider, type, scope ordered by dimension, native ID) and the optional `Incarnation`. It requires a strong fingerprint. `DurableAddress.Key` returns the canonical, version-tagged key of the object inside its environment; the store resolves the environment, so it is not part of the key. The incarnation is outside the key: deleting and recreating an object keeps its identity and changes its incarnation.

`DurableAddress.Key` is the key across connections: it leaves out the host-issued authority as well as the environment. `AddressKey` keeps the authority, so it is the key for authorization and for identity inside a host window, and it changes when the host retires an authority. See [route-qualified admission](#route-qualified-admission).

Equal durable identities are correlation evidence only. They never permit sharing a body, cache, grant or projection between routes, and they never grant access: a reader may see history for an (environment, type, scope) population only if the reader's own current route is permitted to read that type and scope now. An open source session keeps one environment for its whole life: `EnvironmentContinuous` is true while a declaration gains, loses or changes fingerprints but still refers to the same environment, and a session whose declaration stops being continuous is retired like one whose `NativeAuthorityHint` changed.

`environment` is an optional repeated protobuf field (15) of `ResourceType`; `contract.ResourceWire` is unchanged. It travels under the announced extension feature `environmentIdentity` (`FeatureEnvironmentIdentity`): `Client` announces it on every call with the other extension features it understands, and a plugin sends the field only on a call that announced it. A host built on an SDK that has no such field never announces it, so it never receives a field its strict unknown-field admission would refuse, and a plugin built on such an SDK declares none and ignores the announcement. Host and plugin can be upgraded in either order; a type has a durable identity once both have the field. A plugin still fences its own source sessions on the continuity of the declaration, whatever a host announced.

### History declarations

A host can keep the history of what it observes: the identity, relationships and timestamps of each object, and its labels and declared facts as they change. It never records a record's body, and nothing below licenses it to. The user is not asked what is safe to record. You declare it once, in the catalog, and every host applies it the same way; declare nothing and the defaults apply.

| You declare | On | The host then | When undeclared |
| --- | --- | --- | --- |
| `Sensitive` | `ResourceType.History` | Records the type's identity, relationships and timestamps, and no label and no fact | The type is not sensitive |
| `WithholdLabelValues` | `ResourceType.History` | Records the key and not the value of each label whose key matches a pattern | No pattern; the built-in guard below still applies |
| `Track` | `FactField` | Records the fact as every change (`changes`), as its latest value only (`latest`) or not at all (`none`) | `latest` |

```go
secrets.History = &resourcev2.HistoryPolicy{Sensitive: true}
pods.History = &resourcev2.HistoryPolicy{WithholdLabelValues: []string{"owner", "example.com/contact-*"}}
pods.Facts = []resourcev2.FactField{
	{Name: "phase", Kind: resourcev2.FactKindString, Track: resourcev2.FactTrackChanges},
	{Name: "restarts", Kind: resourcev2.FactKindNumber},                                   // latest, the default
	{Name: "chartIcon", Kind: resourcev2.FactKindString, Track: resourcev2.FactTrackNone}, // shown, never kept
}
```

**Sensitivity.** Declare `Sensitive` on a type that holds credentials, secret material or arbitrary user configuration, such as Kubernetes Secrets and ConfigMaps. Its relationships stay history, because who uses a Secret is not secret, and what it holds is never recorded. An undeclared type is not sensitive, and that is safe: a host records an attribute of a type only from a fact the plugin declared (it wrote an extractor to emit it), records no body, and withholds a label that looks like a credential. What is left is what the plugin itself publishes as a fact or a label, which `Sensitive`, `FactTrackNone` and `WithholdLabelValues` are for.

**Labels.** Labels carry what selectors match on, so a host records label values by default and the plugin withholds. The alternative, recording values only for keys on an allow-list, leaves history with keys alone unless a plugin lists every key its objects use, which an open key space cannot (Kubernetes `app`, `tier`, `pod-template-hash`, `app.kubernetes.io/*`, and any key a user invents). The cost of the default is a credential in a label, which the built-in guard and the plugin's patterns exist for. `HistoryPolicy.LabelDisposition(key, value)` is the one rule every host applies, a pure function that allocates nothing:

| Result | The host records | When |
| --- | --- | --- |
| `LabelDrop` | Nothing of the label | The type is sensitive, or the key is empty, longer than `MaxHistoryLabelKeyBytes`, not valid UTF-8 or holds a control character |
| `LabelKeyOnly` | The key, not the value | The key matches `WithholdLabelValues` or names a credential (`password`, `secret`, `token`, `api-key` and the like); or the value is longer than `MaxHistoryLabelValueBytes`, is not printable UTF-8, or looks like a credential: a well-known token prefix, an AWS access key ID, a JSON Web Token, PEM armor, a `bearer` credential, a URL with credentials, or `password=`-style assignments |
| `LabelRecord` | The key and the value | Anything else |

A pattern in `WithholdLabelValues` is a label key, prefix included, written exactly (`owner`), with a trailing `*` (`example.com/*`), a leading `*` (`*-hash`) or both (`*token*`), or `*` alone for every key. ASCII letters match in either case, and there is no other syntax: no regular expression and no `*` inside a pattern, so no label value is ever matched against a pattern a stranger wrote. A plugin may declare at most `MaxHistoryLabelPatterns` patterns of at most `MaxHistoryPatternBytes` bytes. Patterns add to the guard and never relax it. The guard is a safety net for the accident of a credential in a label, not a promise: no heuristic finds every one, and the declaration is the control.

**Facts.** Declare in `FactField.Track` what is worth keeping of each fact, wherever it appears (on the object, its parts and its links):

| `Track` | The host | Use it for |
| --- | --- | --- |
| `changes` | Records every change of the value with its time, so history shows the value at any moment | A fact that changes a few times in an object's life and whose changes people look for: a phase, an image, a desired replica count, a chart version |
| `latest` (default) | Keeps the latest value only, in place; a change does not start a new version of the object, and a version that ends for another reason keeps the last value it saw | A counter or gauge that moves often and is useful as last known context, such as a restart count. It cannot flood history, which is why it is the default |
| `none` | Records nothing | A fact that is only shown (an icon URL), never changes (it restates the type) or is too volatile or large to keep |

`FactField.Tracking` resolves the default, and `ResourceType.FactTracking(name)` also applies the type's sensitivity and answers `none` for a fact the type does not declare, so every host reads the declarations alike:

```go
policy := descriptor.History // nil when undeclared; the methods accept it
for key, value := range observation.Metadata.Labels {
	switch policy.LabelDisposition(key, value) {
	case resourcev2.LabelRecord: // record the key and the value
	case resourcev2.LabelKeyOnly: // record the key
	} // LabelDrop: record nothing
}
for name, value := range observation.Derived.Facts {
	switch descriptor.FactTracking(name) {
	case resourcev2.FactTrackChanges: // record each change
	case resourcev2.FactTrackLatest: // update the value in place
	} // FactTrackNone: record nothing
}
```

A plugin that declares nothing, or is built on an SDK without these fields, gets the defaults: no type is sensitive, every fact is `latest`, and the guard judges every label. A host applies the declaration it read last from the next observation on; one that becomes stricter should also remove what the host recorded under the looser one. Changing a declaration never changes a source session's contract, so it resets nothing.

`history` is an optional message field (16) of `ResourceType` and `track` an optional string field (4) of `FactField`; `contract.ResourceWire` is unchanged. They travel under the announced extension feature `historyDeclarations` (`FeatureHistoryDeclarations`), independent of `derivedFacts` and `environmentIdentity`: `Client` announces it on every call with the other extension features it understands, and a plugin sends the fields only on a call that announced it. A host built on an SDK that has no such fields never announces it, so it never receives a field its strict unknown-field admission would refuse, whatever else it announced, and a plugin built on such an SDK declares none and ignores the announcement. Host and plugin can be upgraded in either order; a type is recorded under its declarations once both have the fields.

### What agents may read

`History.Sensitive` answers whether history records a type's values. `ResourceType.AgentValues` answers a different question, whether an AI agent may read them, and a host applies `ResourceType.HiddenFromAgents`:

| `AgentValues` | An agent is given | For example |
|---|---|---|
| not said (empty) | what `History.Sensitive` says: hidden for a sensitive type, readable for any other | a Kubernetes Secret, sensitive for history |
| `AgentValuesHidden` (`hidden`) | no value of the body, nor anything read from it | a Helm release, whose chart facts are history and whose body holds rendered Secrets |
| `AgentValuesReadable` (`readable`) | the object, a sensitive type's too | a ConfigMap, kept out of history as arbitrary user configuration |

For a hidden type, a read of an object gives an agent no value of the body and none of the facts derived with the record; a model representation is withheld too, however safe it already is. The host keeps what says which object it is and what it holds: the reference; `apiVersion`, `kind` and `type`; of `metadata` the `name`, `generateName`, `uid`, `resourceVersion`, `generation`, creation and deletion timestamps and any text that repeats the identity; and the name of every key, the length of every list and every null. A map key that holds data therefore stays visible. What history records (facts, labels and keys) stays readable to agents through the host's graph tools: `History` decides that.

The answers of a hidden type's actions are withheld as well. `Presentation.Agent` on an action says only whether an agent may see the action. This is not access control: the person's own window is unchanged, no permission is granted and no action is hidden.

The member travels only to a host that announced `agentValues` (`FeatureAgentValues`). A host that predates it is sent the rest of the type and may hide nothing by type: type-level hiding starts with omniview #1653. A caller that announces `agentValues` and not `historyDeclarations` is told `hidden` for a sensitive type that says nothing. A value the SDK does not know makes the catalog invalid, so a third value needs a feature of its own. `Client` announces the feature on every call, so a host that takes this SDK applies `HiddenFromAgents` in the same change.

### Relationships

A relationship says why two resources are linked, and its vocabulary is closed, so a host that reads declarations from many plugins reads one language. A `RelationshipType` is a core type or a plugin's own relation named `<plugin>.<name>`. It describes meaning only: it never authorizes following a link or reading its target.

| Core type | Links | Recorded by | A descriptor that records it says |
| --- | --- | --- | --- |
| `owns` | An owner to what it owns | The owned resource, which names its owner; the owner lists nothing | `EdgeIncoming` |
| `runs_on` | A workload to its execution resource | The origin | `EdgeOutgoing` |
| `uses` | A consumer to a dependency | The origin | `EdgeOutgoing` |
| `exposes` | An exposing resource to what it makes accessible | The origin | `EdgeOutgoing` |
| `manages` | A manager to a managed resource | The origin | `EdgeOutgoing` |
| `member_of` | A member to its containing group | The origin | `EdgeOutgoing` |
| `selects` | A selector to a matching resource | The origin | `EdgeOutgoing` |
| `backed_by` | A resource to the resource that supplies what it is made of | The origin | `EdgeOutgoing` |
| `authenticates_with` | A resource to the credential or identity it signs in with | The origin | `EdgeOutgoing` |
| `issued_by` | A credential to its issuer | The origin | `EdgeOutgoing` |
| `same_resource` | Two resources that are one real thing seen twice; the only symmetric type | Either end | `EdgeSymmetric` |

A plugin relation is named `<plugin>.<name>`: two lower-case words around one dot, each starting with a letter and holding letters, digits and single hyphens or underscores, at most `MaxRelationshipTypeBytes` long in all. `RelationshipType.Valid` checks that form and nothing else; whether the prefix is the plugin's own ID is for the host to check. A plugin relation is never symmetric, and every descriptor of one plugin relation says the same direction, because the relation takes its holder from them. Text outside the vocabulary is refused in a descriptor, a derived link and `ResourceType.Links`.

`EdgeDirection` orients a relationship relative to the resource that states it, the source of a descriptor or the observed object of a link:

| Direction | The resource that states the relationship is |
| --- | --- |
| `EdgeOutgoing` (the empty value) | The origin |
| `EdgeIncoming` | The destination |
| `EdgeSymmetric` | Neither, because the relationship has no origin and no destination; `same_resource` takes it and takes no other direction |

The extractor of a descriptor reads the body of the resource that declares it, so that resource records what it finds when it is the holder. `RelationshipType.HolderDirection` is the table above for a core type, and `RelationshipDescriptor.HeldBySource` applies it to a descriptor. A Pod that names its owner is the destination of `owns` and says `EdgeIncoming`; a Service that selects Pods is the origin of `selects` and says `EdgeOutgoing`. A descriptor that says the other end, such as `owns` with `EdgeOutgoing` on the owner's type, is valid and describes the relationship from that resource's side, but a host that keeps history records it from the other end. A host reads this table and keeps none of its own.

`RelationshipExtractor.Method` is an `ExtractorMethod`, and any other value is refused:

| Method | What it reads from `FieldPath` | Example |
| --- | --- | --- |
| `MethodFieldPath` | The IDs of the targets | A Pod's `spec.nodeName` |
| `MethodLabelSelector` | A plain label map; an empty or absent map selects nothing | A Service's `spec.selector` |
| `MethodLabelSelectorObject` | A `{matchLabels, matchExpressions}` object; an empty object selects every target in the declared scope and an absent one selects nothing | A NetworkPolicy's `spec.podSelector` |

```go
// Scope fields are left out.
descriptors := []resourcev2.RelationshipDescriptor{
	// A Pod names the ReplicaSet that owns it, so the Pod records the edge.
	{
		Type: resourcev2.RelOwns, TargetType: "k8s:apps/replicasets", Label: "owned by", Direction: resourcev2.EdgeIncoming,
		Extractor: &resourcev2.RelationshipExtractor{
			Method: resourcev2.MethodFieldPath, FieldPath: `metadata.ownerReferences.#(kind=="ReplicaSet").name`,
		},
	},
	// A Service selects the Pods its labels match, so the Service records the edge.
	{
		Type: resourcev2.RelSelects, TargetType: "k8s:/pods", Label: "selects",
		Extractor: &resourcev2.RelationshipExtractor{Method: resourcev2.MethodLabelSelector, FieldPath: "spec.selector"},
	},
}
```

`ValidateRelationshipCatalog` checks the descriptors of every type of a provider together, which no single `GetRelationships` call can: each descriptor is valid, and the descriptors of one plugin relation agree on direction. Call it in the provider's tests with the descriptors of all its types, and in a host where it gathers the descriptors of a plugin.

A `DerivedLink` is held by the object whose observation carries it, and `Direction` says whether that object is the origin or the destination of the relationship, with the values above and the same rule for `same_resource`. Its `Relation` is a relationship of the vocabulary, declared in `ResourceType.Links` like any relation a type emits, so a link needs no descriptor. `LinkRelationOwns` and `LinkRelationMemberOf` name the two that providers emit most:

```go
pod.Links = []string{resourcev2.LinkRelationOwns}
release.Links = []string{resourcev2.LinkRelationMemberOf}

// The Pod holds the link to its controlling owner, so the Pod is the destination of owns.
derived.Links = append(derived.Links, resourcev2.DerivedLink{
	Relation: resourcev2.LinkRelationOwns, Direction: resourcev2.EdgeIncoming, Target: owner, UID: ownerUID,
})
// The release holds the links to what it rendered, so the release is the destination of member_of.
derived.Links = append(derived.Links, resourcev2.DerivedLink{
	Relation: resourcev2.LinkRelationMemberOf, Direction: resourcev2.EdgeIncoming, Target: member,
})
```

A link whose relation is outside the vocabulary, or whose direction does not fit its relation, fails `ValidateDerivedFacts`; at runtime the SDK and the host drop the derived facts and keep the observation, as for any derived fact that fails its bounds.

`direction` is field 5 of `DerivedLink`. The renamed relations and that field are why the resource wire is `5`: a host and a plugin built on different resource wires refuse each other's first call, so rebuild them together. See [Migrating plugin authoring](plugins/MIGRATING.md).

### Scope lookup

| Shape | Meaning |
| --- | --- |
| Address `Scope` | Each declared identity dimension exactly once |
| `QueryScope` | Each declared query dimension exactly once; dimensions intersect |
| `ScopeAny` | Every value of one dimension; omit `Values` |
| `ScopeOneOf` | Exactly the nonnil `Values` selection |
| Empty `oneOf` | Matches nothing; return an honest empty page without broad acquisition |
| Empty query scope | Valid only when the type has no query dimensions |

Query-only dimensions cannot be inferred from identity. The one exception is a dimension the type declares to select the ID, below.

### Point reads

A host that shows one record names it by its `ResourceAddress`. `ScopeForAddress(address, descriptor)` narrows only the dimensions the address carries, so every selection-only dimension stays `any` and a source opened with that scope reads, and with updates watches, the whole collection that holds the record. A type declares which query dimension holds the native ID with `Dimension.SelectsID`, and then a host can read the one record:

| Piece | Rule |
| --- | --- |
| `Dimension.SelectsID` | On a query dimension, never an identity one, at most one per type. Every identity dimension of the type is then also a query dimension. `ValidateCatalog` refuses any other declaration. The plugin filters the dimension in `Enumerate` and `Source` like any other and serves `Get`. |
| `ScopeForPointRead(address, descriptor)` | `ScopeForAddress` with that dimension narrowed to `oneOf [address.ID]`. A type that declares none gets `ScopeForAddress` unchanged, so the host keeps reading the collection. It does not authorize: the host admits the scope it returns. |
| `PointReadAddress(target, descriptor)` | Whether a target names one record by ID, and its address: one distinct value on the ID dimension and on each identity dimension (a value given twice is one value), and `any` on every other query dimension. Any other scope, including two IDs or an ID with a label selection, is a collection. |
| `SourceOpenRequest.Point` | The open's intent: the address of the one record it reads. The target's scope must name exactly that address (`INVALID_REQUEST` otherwise). An open without it is a collection read, whatever its scope. |
| `SourceBegin.Point` | The plugin's confirmation, in the first frame, that it serves the open as a point read. It is set exactly when the open has a point. |
| `AdmitPointRead(catalog, request)` | The admission of a point open: the type's `get` for the point's own scope (an ID-restricted `get` capability or registration serves it), `sourceUpdates` too when the source follows, and the scope check above. |

A point read is held at both ends of the transport, whatever implements the source:

- **Plugin side.** The SDK server admits a point open by `AdmitPointRead`, so a type without `get` refuses it with `UNSUPPORTED` and is never listed instead; a plugin that only reads by ID serves point reads without stating `sourceSessions`. It hands the provider its own copy of the open, confirms the point in the begin frame and drops every observation, upsert and removal of another record before anything is written to the stream, for a `Controller` and for a provider that implements `SourceProvider` itself. A failure or reset of a point read keeps its code and reason and carries a fixed text, never the provider's words, which could name another record. Its coverage, at the snapshot's end and on changes, keeps enumeration and consistency, and any limitations become one fixed text.
- **Host side.** `Client.OpenSourceStream` admits the open the same way. A begin frame that does not confirm a requested point fails the session with `UNSUPPORTED` before any record; a begin that confirms a point nobody asked for, or any record or removal that is not the point, fails it with `PROVIDER_ERROR`.
- **Progress.** While a provider scans other records before the point, the begin frame goes on its first batch, so the 30-second opening deadline, which applies only before the begin, holds. A batch with nothing of the point sends nothing more, so no frame counts the other records or their batches. The snapshot-progress deadline that follows the begin (`WithSourceSnapshotProgressTimeout`, 5 minutes by default) then bounds the whole scan before the point: a point follow on a type without a field-selected watch must find its record within it.

A `Controller` serves a point open this way:

- **Snapshot.** It calls the registration's `Get` once with the address and never `Enumerate`, so a type that reads by ID and does not list serves it. The snapshot holds that record, `exhausted` and `pointInTime`. When `Get` answers `NOT_FOUND`, typed or classified by the registration's `ErrorClassifier`, the snapshot ends `exhausted` with no record, which is how a source says the record is not there. Any other error fails the source.
- **Snapshot and updates.** It calls `Source` with the narrowed target and `SourceRequest.Point`, the record's address. A `Source` that can watch one record, as a watch with a field selector can, watches only it. One that cannot may list-watch the collection that the target's other dimensions select: the controller drops every observation, upsert and removal of another record before it is checked, and does not send a change batch left empty.
- **Fence.** The selected contract of a point read includes its `get`: withdrawing it while the record is read or followed resets the source with `bindingChanged` and delivers nothing more.

A native query is never a point read, and the finite `Enumerate` call is unchanged.

`Client` announces the extension feature `pointReads` (`FeaturePointReads`) on every call. A plugin sends `SelectsID` only on a call that announced it, so a host built on an earlier SDK never receives a field its strict admission would refuse, and never sends a point. A host built on this SDK opens a point read only for a type whose catalog declares `SelectsID`, which a plugin built on an earlier SDK never does; if such a plugin were reached with a point anyway, its begin would not confirm it and the session would fail before any record. `contract.ResourceWire` is unchanged.

### Search metadata

A search matches more than the label of an action and the display name of a type. These members hold the other words.

| Member | Contract |
| --- | --- |
| `Descriptor.Keywords` | At most 8 keywords. Each is one lowercase word of 1 to 32 characters (runes), with no white space, control or formatting character (a bidirectional mark is one), and none twice. Nothing folds or trims a keyword: one that is not already in that form refuses the descriptor, so the declaration is what the digest pins. |
| `Descriptor.Label` | At most 64 characters (author rule). |
| `Descriptor.Description` | At most 1,024 characters, and its first sentence at most 160 (author rule). `action.FirstSentence` gives the first sentence: the text up to and including the first `.`, `!` or `?` that is followed by white space or ends the text, or all of it when there is none. The rule knows no abbreviation, so `Use e.g. this one.` ends at `e.g.`. A connection or plugin action with `Presentation.Agent` set to `true` needs a description (author rule): an agent reads it as the description of the tool. |
| `ResourceType.Plural` | What more than one of the type is called, such as `Network Policies`. At most 128 bytes of one line (author rule; a host drops one that breaks it, alone, and counts it). A host uses it where it counts. Sent only to a host that announced `typePlural`. |
| `ResourceType.DeletesContents` | Deleting one also deletes what it holds. A host asks for a typed word first. Sent only to a host that announced `deletesContents`. |
| `ResourceType.ShortNames` | The names a person types for the type, such as `po`. At most 8, each 1 to 16 characters of `a` to `z` and `0` to `9`, none twice. |
| `ResourceType.Categories`, `ResourceType.Keywords` | The groups a type belongs to (`all`) and other words that find it. Each list follows the rules of `Descriptor.Keywords`. |
| `ResourceType.Description` | The limits of an action description (author rule). |

Two paths hold these rules, and they differ on the members that existed before this release.

- **Author path.** A plugin built on this SDK is held to every rule where it declares or registers its actions and types: `action.ValidateAuthored` and `action.ValidateAuthoredCatalog`; `resourcev2.ValidateAuthoredCatalog` and `ValidateAuthoredCatalogFeatures`; and, as the plugin runs them, the controller's action registration and `ValidateProviderCatalog`. Call them in your tests. An author sees a breach at build or test time.
- **Admission path.** A host admits what a plugin sent with `action.Validate`, `action.ValidateCatalog`, `action.DescriptorDigest`, `action.DescriptorJSONSize`, the strict JSON decoder, `resourcev2.ValidateCatalog`, `ValidateCatalogFeatures`, `FromProtoCatalog` and `ValidateActionCatalogResponse`. For the label, the description and the agent rule it keeps exactly the limits of SDK v0.58.0, which had none, so a plugin that is already installed keeps loading, and its digests and bytes do not change. A host shows an over-long legacy description as it always did; `action.FirstSentence` gives a bounded sentence to anyone who needs one. The new members (keywords, short names, categories) are new, so the admission path refuses a breach of their rules too.

The lists of words are also bounded as the raw message is read, before a typed list is built: at most 8 entries, and a short name of at most 16 bytes or a keyword of at most 128 bytes (32 characters of four bytes), in JSON, in a protobuf handed to the adapters, and on the wire.

`Client` announces the extension feature `searchMetadata` (`FeatureSearchMetadata`) on every call. A plugin sends `ShortNames`, `Categories` and `Keywords` only on a call that announced it, so a host built on an earlier SDK never receives a field its strict admission would refuse. A catalog confirmed to a host that announces the feature is never confirmed to one that does not, and the other way round. `Descriptor.Keywords` is not under the feature: a descriptor member travels as it always has, so a plugin that declares keywords needs a host built on this SDK.

### Type presentation

A type may say how it reads as data, so a host can draw a list and a detail of it without a screen written for it. `ResourceType.Presentation` is a `*TypePresentation` ([presentation.go](../pkg/resource/v2/presentation.go)). It is catalog data like `Facts` and `Keys`: it grants no capability and a host runs none of the plugin's code for it.

| Member | What it says | Bound |
| --- | --- | --- |
| `Columns` | The columns of a list: `ID` (stable within the type), `Title`, `Path`, `Cell`, `Priority` (0 always shown, 1 wide screens only) and an optional `Description` | 32 columns; `ID` and `Title` 1 to 64 bytes, `Description` up to 256; `ID` unique; `Cell` is `text`, `number`, `bool`, `age`, `time` or `status` |
| `CreatedField` | Where the creation time is | a `FieldPath` |
| `StatusField` and `StatusRoles` | Where the status word is (with `StatusConditions`, used when they give no word), and the role of each word: `healthy`, `running`, `progress`, `attention`, `error`, `stopped` or `info` | 64 words of 1 to 128 bytes; a `status` column needs roles |
| `ConditionsField` | Where the list of conditions is, and the member of each condition that holds its `Type`, `Status`, `Reason`, `Message` and `Time` | `Type` is required, and so is exactly one of `Status` and `WithoutStatus` (see below); each member name is one plain key, and the names differ |
| `StatusConditions` | The type's status word from a named condition: each entry is a condition `Type` and the word when it is `True` and when it is `False` (see below) | 4 entries, each type once; `Type` 1 to 128 bytes; a word up to 128 bytes, at least one of the two set; an author needs `ConditionsField` |
| `ReadOnlyPaths` | The paths the server owns: a person never writes them and a diff of an edit leaves them out | 64 paths, each once |
| `Group` | The plugin's own grouping word for its sidebar. A host reads none of it | 64 bytes |
| `List` | `""`, where a host may serve an unscoped list of the type, or `"none"`, for a type listed only under a parent | |

A `FieldPath` is one to 16 plain keys of 1 to 256 bytes each, from the root of the record's body. **Each segment is one literal key, as the body spells it.** It is never a dotted path and no escape is read in it: `a.b` is one key with a dot in it, and `a~1b` is a key with a tilde in it, not a JSON Pointer. A key holds none of `*`, `?`, `[` and `]`, is not made of digits alone (that is an index), and is not `__proto__`, `constructor` or `prototype`, the names an object inherits. A host that reads a path reads the record's own members only (never an inherited one), and what it shows of them is decided by its own rules of what a person may see, not by the path. Printer columns can differ per version of a type: send the columns of the representation the type serves, and a host never merges versions.

All text of a presentation (a title, a description, a column id, a group, a status word, a path segment, a condition member) is valid UTF-8 with no control character of any range (C0, C1 and delete), no formatting character (category Cf: bidirectional marks and overrides, zero-width joiners, the byte order mark, tag characters) and no line or paragraph separator. A plain space is text. The older members of a type keep the rules they had.

`TypePresentation.Validate` refuses a count or size over its bound with `RESOURCE_LIMIT` and any other violation with `INVALID_REQUEST`. **An author is held to it strictly**: `ValidateAuthoredCatalog` (which a plugin's controller and transport server run), `ToProtoCatalog` and the JSON encoder refuse a catalog with an invalid block, and the JSON decoder refuses the document. **A host that reads a catalog from the wire does not refuse it for one bad block.** `FromProtoCatalog` drops the block of that one type, keeps the type and the rest of the catalog, and counts the drop in `Catalog.Dropped.Presentation` (a count a host reads and a plugin never sets; it is not encoded). The wire walk (`ValidateWire`) still refuses a frame whose counts or texts exceed a bound before the generated decoder builds them, because that bound is what keeps a frame from costing memory. The JSON reader holds the same bounds token by token, before the typed decode builds a column, a path, a role map or a string.

An absent presentation costs the reflection admission nothing, so a catalog whose types declare none is admitted exactly as it was before the member existed. A declaration that is all zero values is valid and says nothing.

**Conditions with no status.** Some types list a condition only while it holds and give it no status member: a list of what is wrong. The author says so with `WithoutStatus` (`"withoutStatus":true` in JSON). A hint with neither `Status` nor `WithoutStatus`, or with both, is refused, so a status member that was forgotten is still told. `StatusConditions` read a status, so an author cannot declare them beside such a hint. Argo CD's Application is the example, with the verdict in a status field of its own:

```go
resourcev2.TypePresentation{
	ConditionsField: &resourcev2.ConditionsHint{
		Path: resourcev2.FieldPath{"status", "conditions"}, Type: "type",
		Message: "message", Time: "lastTransitionTime", WithoutStatus: true,
	},
	StatusField: resourcev2.FieldPath{"status", "health", "status"},
}
```

What a host may conclude:

| Case | The host may say |
| --- | --- |
| The type declares no status (`WithoutStatus`) | The condition is present. No status column, no "Unknown", no good or bad colour |
| The type names `Status`, and a condition lacks it or says `Unknown` | Unknown for that condition |
| The list is empty | No conditions reported. Never "healthy" |

No verdict is not "fine": Argo CD's conditions are mostly errors and warnings (`ComparisonError`, `SyncError`, `OrphanedResourceWarning`). The verdict of such a type comes from `StatusField`.

A hint that says `WithoutStatus` travels only to a host that announced the `conditionsWithoutStatus` feature. A host from before the field refuses the whole catalog that carries it, so it is sent the block without `ConditionsField` and keeps the columns and the status.

**Status from a condition.** A type whose status is one of its conditions lists them in `StatusConditions`, as `[]StatusCondition{{Type, True, False}}` (`"statusConditions":[{"type":…,"true":…,"false":…}]` in JSON):

- A host looks for the entries in their order. The first entry whose `Type` the record has a condition of decides, and no later entry is looked for. `Type` is compared byte for byte with the member that `ConditionsField.Type` names; of two conditions of that type, the first of the record's list counts.
- The word is `True` when the member that `ConditionsField.Status` names is true, and `False` when it is false: a boolean, or the text `true` or `false` in any ASCII case. `StatusRoles` gives the role of the word. A word it does not name has no role.
- When there is no word (the status is neither, such as an unknown one, or the entry's word for it is empty), and when the record has no condition of a listed type, `StatusField` applies as it does without this member.
- An entry with one word still ends the search: list it last, unless `StatusField` is wanted for its other outcome.
- It gives the type's status word only. A `status` column always reads its own `Path`.

`StatusConditions` need `ConditionsField`. This rule is an author's alone: `ValidateAuthoredCatalog` refuses the declaration, so a plugin that makes it is not served. `TypePresentation.Validate`, the encoders and the decoders keep such a block and its entries do nothing, so a host that withholds `ConditionsField` of a block it was sent can still encode its catalog.

The member is newer than the block, so it has its own feature: `Client` announces `statusConditions` (`FeatureStatusConditions`), and a plugin sends the member only on a call that announced it. A host that reads presentation from before the member is sent the rest of the block and takes the status word from `StatusField`.

**An object that is leaving.** `LeavingField` (`"leavingField":["metadata","deletionTimestamp"]` in JSON) is where the time is at which an object was asked to go. Only an RFC 3339 time counts there: any other value, and none, says nothing. While a record has such a time, a host says Deleting for its status, over every listed condition and `StatusField`, with since when. The word and its role are the host's: neutral at first, a warning once it has taken longer than the host allows. It does not change a column. Declare it for a type whose objects stay until something lets them go. It has its own feature, `leavingField` (`FeatureLeavingField`): a plugin sends the member only on a call that announced it, and a host from before it says the status as it did.

`Client` announces the extension feature `typePresentation` (`FeatureTypePresentation`) on every call. A plugin sends the block only on a call that announced it, so a host built on an earlier SDK never receives a field its strict admission would refuse, and a plugin built on an earlier SDK never sends one, so a host built on this SDK reads such a plugin's types with no presentation. A type that declares none encodes to the bytes it did before the member existed. A catalog that a host sends a consumer plugin over the host connections callback carries a presentation, like the search metadata, only when the consumer announced `typePresentation` (the SDK's own callback client does), so a consumer built on an earlier SDK is sent none. A catalog confirmation holds only for a host whose announcement of point reads, search metadata, type presentation, status conditions, mutation dry runs and field patches is the same as the one the confirmed catalog was built for. `contract.ResourceWire` is unchanged. The earlier `FeaturePresentation` and `PresentationProvider`, which serve the column definitions of the old UI, are not related and are unchanged.

### Mutation dry runs

A create or update can be asked as a dry run: the provider answers the `Record` the write would store and writes nothing. It returns no receipt, and a host never records it as a change.

| Member | Meaning |
| --- | --- |
| `Capability.DryRun` | On a `create` or `mutationUpdate` capability: the provider answers a dry run of that verb on that scope. `ValidateCatalog` refuses it on any other operation. Declare it only when the backend honours a dry run, and only with a handler for it (below). |
| `MutationRequest.DryRun` | Ask for the record the write would store. `ValidateMutationRequest` refuses it for `delete`: delete has no dry run. `ExpectedRevision` keeps its meaning. |
| `DryRunMutator` (`MutateDryRun`), `Registration.MutateDryRun` | The one place a dry run is delivered. It is separate from `Mutator.Mutate`. |
| `FeatureMutationDryRun` (`mutationDryRun`) | The plugin's SDK reads both members, and refuses a dry run, before the provider is called, for a capability that does not declare it. |

**A dry run never reaches `Mutate`.** The SDK calls `MutateDryRun` for a request with `DryRun` set and `Mutate` for every other request. `Mutate` has no `DryRun` branch to forget: `Controller.Mutate` and `Client.Mutate` answer `INVALID_REQUEST` to a request that has it, `MutateDryRun` answers `INVALID_REQUEST` to one that does not, and the plugin server picks the method by the wire field. A capability may declare `DryRun` only when the handler exists: a `Controller` refuses a catalog that declares it for a scope that a registration without `MutateDryRun` handles, and `ValidateProviderCatalog` refuses it for a direct provider that does not implement `DryRunMutator`. A handler must change nothing.

A plugin on an SDK from before the field refuses or ignores an unknown `dry_run` on the wire, and a loose reader performs the write. A dry run therefore reaches a provider only through all of these gates:

- `Client.MutateDryRun` sends a request only to a plugin that states `FeatureMutationDryRun`. Otherwise it answers `UNSUPPORTED` and sends nothing.
- Admission (`AdmitOperation`, which the client, the plugin server and `Controller.MutateDryRun` all run) needs a capability that declares `DryRun` for the verb and scope, and a provider that implements `DryRunMutator`. A broader capability without the flag does not admit it. The provider is not called.
- The plugin server refuses a dry run from a host that did not announce the trait.
- A catalog that declares `Capability.DryRun` needs the plugin to state the trait, or the catalog is refused. A `Controller` states it when a registration has `MutateDryRun` or it has a `ResolveRegistration`; a direct `Provider` that implements `DryRunMutator` states it by detection, and one that lists its own traits must list it. The server's catalog confirmation holds only while the provider still states it.
- A delegated update (`hostconnections`) never carries a dry run, and the delegated catalog never declares one: the client and the host's server refuse the request and the server clears the flag.

The `Client` announces `mutationDryRun` on every call. A plugin states the trait and sends `Capability.DryRun` only to a host that announced it, so a host built on an earlier SDK never receives a field its strict admission would refuse. A request or a catalog that uses none of it keeps its bytes. `contract.ResourceWire` is unchanged.

A host that previews an update calls `Client.MutateDryRun` once per preview, only for a plugin that states the trait and a capability that declares it, and otherwise computes the change itself and says the server has not checked it. A preview is not a mutation: it must not be observed as one, recorded in inventory or history, or counted as a write.

### Field patches

An update can change the places of a stored object that it names, all or none, instead of replacing the whole object. A form that edits three fields sends three changes, each with the value the person saw.

| Member | Meaning |
| --- | --- |
| `MutationRequest.Patch` | A list of `FieldChange`, at most `MaxPatchChanges` (256) and `MaxPatchBytes` (1 MiB) of paths and values. Update only. An update carries an `Input` or a `Patch`, never both: with a patch the `Input` is the zero `Value` and the wire has no `input`. |
| `FieldChange.Path` | One to 16 plain keys of 1 to 256 bytes from the root of the stored object, the keys of nested maps. `ValidatePatchPath` checks it, with a sentence that names no segment, so a host can move a refused change up to its parent map. A segment has no wildcard, is never made of digits alone (an index, with or without a leading zero) and is never `-` (the end of a list). The name of an inherited member such as `__proto__` is a plain key in a patch (a type's presentation paths still refuse it). A key such as `a~b` or `a/b` is a key like any other. To change a list, set the list. |
| `FieldChange.Value`, `FieldChange.Remove` | Exactly one: the new value, or the removal of the place. |
| `FieldChange.Expected`, `FieldChange.ExpectAbsent` | What the person saw, in three states: none (both unset, nothing is checked), a value (`Expected`: the place must exist and equal it, kind included) and absent (`ExpectAbsent`: the place must not exist). Both set is invalid. A place that does not hold fails the whole patch with `CONFLICT`. `ExpectAbsent` is the proto `expected_absent` (field 5 of `FieldChange`) and the JSON member `expectedAbsent`. |
| `Capability.Patch` | On a `mutationUpdate` capability: the provider takes a patch for that update and scope. Declared beside `DryRun` on one capability, it also says a dry run of a patch is answered. |
| `PatchMutator` (`MutatePatch`), `Registration.MutatePatch` | The one place a patch is delivered. It is separate from `Mutator.Mutate`. |
| `FeatureMutationPatch` (`mutationPatch`) | The plugin's SDK reads both members, delivers a patch to `MutatePatch` and refuses one, before the provider is called, for a capability that does not declare it. |
| `FieldPath.Pointer()` | The path as a JSON Pointer, with `~` written `~0` and `/` written `~1`: the key of a place in `ResourceOperationError.Fields`. |

**What a patch means.** A patch is a merge over maps, and `resourcetest.ApplyPatch` is the reference applier:

- A path names a member of nested maps and never an element of a list. A list is a value, and a change sets it whole.
- A set creates any parent map that is missing.
- A remove of a place that is already absent succeeds and changes nothing, unless the change states an expectation that does not hold. The parent map stays after a remove, even when the remove leaves it empty.
- An expected value equals the stored one when the kinds are the same (an `int64` 2 never equals a `double` 2.0), lists hold equal members in the same order, maps hold the same keys with equal members (key order is no part of a map), and timestamps name the same instant (`...Z` and `...+00:00` are equal).
- A parent that exists and is not a map (a scalar or a list) is a `CONFLICT` that names that change's path.
- A place under a missing parent is absent.
- All changes are checked against the stored object, and then all are applied or none is. Changes may not overlap (two changes of one place, or one inside another, are invalid), so the order of the changes never decides the result.

A provider runs its patch function against the reference with `resourcetest.CheckPatchHandler`, which holds it to every one of these cases, atomicity and the conflict fields included.

**Conflicts.** A failed expectation, and a parent that is not a map, are `CONFLICT`. `ResourceOperationError.Fields` names the places by `FieldPath.Pointer()` with a public sentence that names no value found or sent. A patch has up to 256 changes and the transport's map holds at most 32 places of at most 256 bytes a key, and drops a map that breaks any bound whole, so `ConflictFields` builds the map: the first 32 places whose pointer fits, with the places after them left out. The `CONFLICT`'s `Message` says that the object changed, so a place that is not named is not a place that held. The SDK's own errors for a malformed patch name no path and no value.

**A patch never reaches `Mutate`.** The SDK calls `MutatePatch` for a request with `Patch` set and `Mutate` for every other request. `Controller.Mutate` and `Client.Mutate` answer `INVALID_REQUEST` to a request that has a patch, `MutatePatch` answers `INVALID_REQUEST` to one that has none or has `DryRun`, and the plugin server picks the method by the wire field. A dry run of a patch is a dry run: it goes to `MutateDryRun`, which needs a capability that declares both flags and a provider that implements both interfaces. **Adding `Patch` to a capability that already declares `DryRun` sends patch dry runs to the `MutateDryRun` handler that exists, which then needs a branch for `Patch`.** An author who does not want that declares `{DryRun}` and `{Patch}` as two capabilities of the same scope: a patch is then applied by `MutatePatch`, and a dry run of a patch is refused with `UNSUPPORTED` before any handler runs. A capability may declare `Patch` only when the handler exists: a `Controller` refuses a catalog that declares it for a scope that a registration without `MutatePatch` handles, and `ValidateProviderCatalog` refuses it for a direct provider that does not implement `PatchMutator`.

A plugin on an SDK from before the field refuses an unknown `patch` on the wire (a loose reader reads an update with no input as a write of nothing). A patch therefore reaches a provider only through all of these gates:

- `Client.MutatePatch` sends a request only to a plugin that states `FeatureMutationPatch`. Otherwise it answers `UNSUPPORTED` and sends nothing. A dry run of a patch needs the plugin to state both traits.
- Admission (`AdmitOperation`, which the client, the plugin server and `Controller.MutatePatch` all run) needs a capability that declares `Patch` for the update and scope (with `DryRun` on the same capability for a dry run), and a provider that implements `PatchMutator`. A broader capability without the flag does not admit it. The provider is not called.
- The plugin server refuses a patch from a host that did not announce the trait.
- A catalog that declares `Capability.Patch` needs the plugin to state the trait, or the catalog is refused. A `Controller` states it when a registration has `MutatePatch` or it has a `ResolveRegistration`; a direct `Provider` that implements `PatchMutator` states it by detection, and one that lists its own traits must list it.
- A delegated update (`hostconnections`) never carries a patch, and the delegated catalog never declares one.

Every bound is held on the raw bytes before the generated decoder builds a list, a path or a value of it: the count of changes, the segments and bytes of a path and the bytes of the patch. The `Client` announces `mutationPatch` on every call. A plugin states the trait and sends `Capability.Patch` only to a host that announced it. A request or a catalog that uses none of it keeps its bytes. `WireVersion` is unchanged.

A host that offers a field edit calls `Client.MutatePatch` only for a plugin that states the trait and a capability that declares it, and otherwise offers whole-object edits only. It never falls back from a patch to a whole object by itself.

### Creates that are followed

A create can get its name from the backend, take minutes, or lose its answer. `Registration.Create` serves all three. A host saves which run it begins, sends it once, and never sends it again. Later it asks `Registration.ObserveRun` what became of it, also after a restart of the host or of the plugin.

| Member | Meaning |
| --- | --- |
| `Registration.Create` | Makes one object and answers a `RunReport`. The type's creates no longer go to `Mutate`. The handler does not end with the call that brought it; its limit is ten minutes. |
| `Registration.CreateFacts` | What a person must know before the create. `NewController` refuses a `Create` that leaves a fact unsaid. Where `ResolveRegistration` brings it, only that type loses its create, and the SDK logs why. |
| `Registration.ObserveRun` | Reads how a run stands. It changes nothing and is called again and again. It needs `Lifecycle.Reached`. |
| `Lifecycle.Reached` | Which account or cluster the client really reaches. The SDK compares it with what the person saw, before each `Create` and each look. |
| `ResourceType.Writes` | What a catalog says of a create. A `Controller` fills it. A host reads it with `DeclaredCreate`. |
| `FeatureWrites` (`writes`) | The plugin serves the call and `ObserveRun`; the host sends them and reads `ResourceType.Writes` and `ConnectionStatus.Place`. |

**The four facts.**

| Fact | Words |
| --- | --- |
| `Naming` | `NamedByPerson`, `NamedByBackend`, `NamedByEither` |
| `Overwrites` | `Yes` if it can replace an object that exists |
| `AnswersOnce` | `Yes` if the backend tells a value that can never be read again |
| `Effects` | Objects that it makes, changes, keeps or removes beside the one that was asked for, each with an `ID`, a `Label` and whether it costs. `NoEffects()` says none; nil is unsaid |

**What a handler answers.**

| Answer | When |
| --- | --- |
| `Stored(record)` | It is done, and this is the object. |
| `Going(handle, status)` | The backend goes on. The `Handle` (at most 16 KiB) finds the work again. It is a secret, and it does not print itself. |
| `Finished(RunEnd{…})` | Any other end, such as a failure that left something behind. |
| `Refuse(code, message)` as the error | **Proof that nothing was changed and nothing will be.** A client that repeats requests by itself must not use it after a second attempt. |
| Any other error | Nobody knows. The person reads that, and the host looks again. |

```go
resourcev2.Registration[client]{
	Type: "snapshot",
	Create: func(ctx context.Context, c *client, in resourcev2.WriteRequest) (resourcev2.RunReport, error) {
		id, err := c.begin(ctx, in.Input, map[string]string{resourcev2.RunMark: in.RunID})
		if isInvalid(err) {
			return resourcev2.RunReport{}, resourcev2.Refuse("INVALID_REQUEST", "The backend does not take this size.")
		}
		if err != nil {
			return resourcev2.RunReport{}, err // Nobody knows if it was made.
		}
		return resourcev2.Going(resourcev2.Handle{Format: 1, Data: []byte(id)}, resourcev2.RunStatus{}), nil
	},
	CreateFacts: resourcev2.CreateFacts{
		Naming: resourcev2.NamedByBackend, Overwrites: resourcev2.No, AnswersOnce: resourcev2.No, Effects: resourcev2.NoEffects(),
	},
	ObserveRun: lookAtSnapshot,
}
```

**Mark what you make.** Put `RunMark` with `WriteHead.RunID` on the object as a label or a tag, or `RunMarkPlain` with `PlainRunMark` where a slash is not allowed. If the answer is lost, `ObserveRun` gets an empty `Handle` and finds the object by this mark; `IsRunMark` compares it. **An equal name is no proof, and neither is an object that is not there.** Answer `CannotTell(seen…)` then. Marks can appear late, so do not end a run because the first look found none.

**`Reached`** asks the target with the credentials that the next request will use, and answers 1 to 128 visible ASCII characters: the same for the same account, and different for another. Never read it from a configuration file, never answer a secret or a URL, and never change its form in a later version: open runs would then read "another account". A backend without accounts answers an ID that the server gives of itself, or else host and port. It has five seconds.

**An error of `ObserveRun` pauses the watch** and says nothing of the run: not signed in, no permission and no contact are no end. An end that leaves something open, such as declared effects without `Complete`, is looked at again. `RunEnd.Joined` adds what a later look found: it fills in what was not known and takes nothing back. A host uses it for the end that it saved.

**The same run ID twice** gets the first answer. The SDK keeps it for at least an hour, and the records in it up to 64 MiB in all. A report has at most 1,000 objects; the rest is counted in `More`.

**Old and new.** `writes` is sent only to a host that announced it. An older host reaches `Create` through its `mutate` call, but not where it could not tell a person what happens. It is refused, with proof, where the backend names the object (`NamedByBackend`), where a value is shown once (`AnswersOnce`), where an object can be replaced (`Overwrites`), and where a side effect costs, changes or removes something. A catalog for a borrowed connection never carries `writes`. `contract.ResourceWire` is unchanged.

## Request and result lookup

All types below live in [domain.go](../pkg/resource/v2/domain.go). Request containers are borrowed read-only during calls. Return independently owned mutable results.

| Request | Fields beyond explicit route/reference/target |
| --- | --- |
| `CatalogRequest` | `Route`, optional `Refresh` for explicit discovery refresh; discovery does not implicitly start a client |
| `GetRequest` | `Route`, `Reference`, explicit `Representation` |
| `EnumerateRequest` | `Target`, `PageSize`, optional source `Cursor` |
| `NativeQueryRequest` | `Target`, `Language`, typed `Query`, `PageSize`, optional `Cursor` |
| `MutationRequest` | `Route`, `Reference`, `Operation`, typed `Input` (or, for an update, a `Patch` and no `Input`), optional native `ExpectedRevision`, optional `DryRun` (see [mutation dry runs](#mutation-dry-runs) and [field patches](#field-patches)) |
| `ActionRequest` | Scope-specific route and target, action ID `Action`, typed `Input`, optional `ExpectedDescriptor` and `OperationID`. For a delegated action the host must pin `ExpectedDescriptor` and supply `DelegationToken`; the provider receives no token. |

`ExpectedRevision` is an optimistic-write observation, not a catalog pin. Canonical reads require an explicit representation. A host may resolve omitted UI selection only through the catalog's explicit `DefaultRepresentation`.

### Native query discovery and model representations

`ResourceType.NativeQueries` lists `NativeQueryDescriptor` values with a `Language`, optional author-facing `Description`, and an object-root `InputSchema`. This metadata describes the provider's existing native-query operation; it does not add a query engine or imply enumeration support. Keep the independent `OperationNativeQuery` capability and callback. When descriptors are present, admission rejects undeclared languages and validates the query against the declared schema. An omitted descriptor list preserves an opaque provider-native query contract.

```go
descriptor.NativeQueries = []resourcev2.NativeQueryDescriptor{{
    Language: "labels.v1",
    Description: "Select objects using the provider's label expression syntax.",
    InputSchema: action.Schema{
        Properties: map[string]action.SchemaProperty{
            "selector": {Type: action.SchemaString},
        },
        Required: []string{"selector"},
    },
}}
```

`ResourceType.ModelRepresentation` optionally names a declared representation for model consumers. It does not change `DefaultRepresentation`, which continues to serve existing UI selection. Both fields must reference declared IDs. A type-level hint avoids adding purpose labels to every representation or hard-coding provider-specific projections in the host. Neither hint grants capability or changes record coverage.

`ResourceType.Description` optionally describes the resource type for human or model consumers. Empty descriptions are omitted from JSON; omission does not block catalog discovery. Explicit JSON `null` is invalid, as for other optional string metadata. Catalog transport preserves the text without interpreting it as instructions or granting capabilities. Older SDK receivers with strict unknown-field admission require a compatible SDK upgrade before providers send nonempty descriptions.

### Action targets and schemas

Instance actions use `ActionRequest.Reference`. Type actions leave `Reference` zero-valued and supply `TypeTarget: &resourcev2.TypeActionTarget{Provider: provider, Authority: authority, Type: typ, Scope: scope}`. The route remains explicit in both cases. Do not fabricate an object ID for a type action. Admission validates the type target's complete query scope against catalog dimensions and independently advertised action capability.

Controller authors describe actions with `Registration.Actions`; direct providers optionally implement `ActionCatalog.GetActions`. When supplied, descriptors constrain the target, lane, input, and output. `Streaming: false` admits only the unary lane; `Streaming: true` requires the separate streaming interface and lane. Do not advertise streaming when only a unary callback exists. A nil registration descriptor list or absent optional discovery preserves native action dispatch without claiming schema validation; an explicitly empty descriptor list advertises no actions. MCP consumers omit actions without discovery metadata.

`ActionRequest.ExpectedDescriptor` is an optional `*action.Descriptor`. When invoking a discovered action, echo the descriptor returned by discovery unchanged, not a proposal or reconstructed metadata. Before native execution it must match the selected descriptor. A changed or missing declaration returns `RESET_REQUIRED` and requires rediscovery, never an automatic write retry. Invalid present descriptors return `INVALID_REQUEST`. Nil means no advertised expectation, not permission or a schema claim.

Action discovery preserves nil (unknown metadata) versus a nonnil empty list (explicitly no advertised actions) across transport. Controller registration, discovery, and resolution own independent copies of nested ancillary schemas, so later caller mutations cannot change an accepted descriptor observation.

Disjoint scoped registrations may reuse an action ID with identical descriptors; route/type discovery emits it once. If descriptors for that ID differ, route/type discovery omits the ID: that API cannot express query scope. Catalog-driven remote consumers cannot dispatch an omitted action, but a direct controller caller can still dispatch an explicit scoped target. Use distinct IDs or identical descriptors when actions must be discoverable remotely.

### Prepared gRPC action dispatch

After discovery, use `client.ActionPrepared(ctx, request, typ)` for unary actions or `client.StreamActionPrepared(ctx, request, typ, events)` for streaming actions. A valid dispatch issues one action RPC without client-side discovery. `Action` and `StreamAction` still perform cold admission.

- Set `request.ExpectedDescriptor` to the unchanged descriptor from `GetActions`. Pass the observed `ResourceType` for instance and type actions, or a zero `ResourceType` for connection and plugin actions.
- Pin the accepted catalog revision with `WithCatalogRevision` for locally routed actions. Instance and type actions also accept `WithCatalogRevisionForRoute` for the request's provider and route. Plugin and delegated connection actions need no consumer catalog pin.
- Call `Features` on the same client during discovery and confirm `FeaturePreparedActions`. `GetActions` does not negotiate features. Use cold methods when a wire-`4` peer does not offer prepared dispatch. Sending an `OperationID` also requires `FeatureActionCancellation`.

Keep these observations immutable through the call. Both streaming methods use the same event protocol and leave the caller's channel open. The server checks the live revision, public descriptor, and exact scoped registration before execution. Pins do not grant authority or replace confirmation.

Use `errors.As` with `interface{ ActionOutcomeUnknown() bool }` to distinguish an uncertain outcome from a definite refusal. A malformed response may follow a successful native mutation. `RESET_REQUIRED` still invalidates the cached pin when the outcome is unknown. Rediscover and re-admit before a new attempt. Never automatically retry a write.

A host decides how a failed mutation or action ended in this order: **the unknown mark** (`ActionOutcomeUnknown()`) says that nobody knows; else **the proof** that nothing was written says so; else the host **judges by the class** of the error, and takes `RESOURCE_LIMIT` as unknown. A plugin that gives no proof is judged by its classes, as before. A handler gives the proof with `resourcev2.WriteRefused(err)` (or an error of its own with a `WriteRefused() bool` method that answers true), only while it has written nothing so far, and only for a refusal that came instead of the write or before it: a client error (4xx) of its backend other than a request that timed out, or a write it never sent. A stream that fails after readiness ends in an error event, which carries the proof too, to a host that announced `FeatureStreamWriteProof`; an event a handler sends itself carries it where the `Err` of its error does. The SDK marks what it refuses before it asks the handler. It marks as unknown a panic, and a failure, a deadline, a cancellation or a lost connection (`UNAVAILABLE`, `TIMEOUT`, `CANCELLED`, `INTERNAL`, `PROVIDER_ERROR` and the like), so that a host that knows only the unknown mark does not take them for refusals. An unknown mark takes a proof away. The proof travels in the status of a call and of a stream that fails before readiness, and in the error event of a stream, except after the stream named a resource it wrote to (`EventAffected` with a resource): then it carries none. A stream that fails after readiness ends as an unknown event where a call would be unknown. `resourcev2.IsWriteRefused(err)` reads it.

### Action scopes, lanes, events and cancellation

An `action.Descriptor` declares `ScopeInstance` (target: `Reference`), `ScopeType` (`TypeTarget`), `ScopeConnection` (route only), or `ScopePlugin` (no target or route). `Registration.Actions` declares instance and type actions; `Config.ConnectionActions` and `Config.PluginActions` declare the others for SDK callers. Discovery takes an empty type for connection actions and an empty route and type for plugin actions. `ActionRequest.Scope()` must match the selected descriptor. These SDK routing shapes do not imply that a host UI exposes every scope.

Set `Effect` explicitly: `action.EffectRead`, `EffectWrite`, `EffectDestructive`, or `EffectOpenUI`. Destructive actions require a confirmation title, message, and button label. Local `open-ui` descriptors cannot stream, cancel, or dispatch backend work. `Hidden` affects discovery, not authority.

`Streaming` picks the executable lane: use `Registration.Action` for unary handlers and `Registration.StreamAction` for streaming handlers. After negotiating cancellation, a host can correlate a tracked run by sending its task ID in `ActionRequest.OperationID`. Leave it empty for plain calls.

`GetActions(ctx, route, "")` lists connection declarations without a catalog pin. The route selects connection scope and may belong to another plugin. Dispatch of a local connection action still requires the route's captured catalog revision and runs under the leased client. Plugin actions have no client lease and their context ends with the call or the controller. Both scopes require advertised descriptors. `NewController` validates each action catalog and checks handler consistency for connection and plugin actions. For instance and type actions, it validates descriptors at construction and rejects missing handlers at dispatch. An ID that resolves to more than one descriptor is refused as ambiguous.

A streaming handler sends `action.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]`. Emit exactly one `EventReady` after native establishment, then zero or more `EventProgress` and `EventAffected` events, then one terminal event and return. `EventProgress` carries `Data` (validated by `ProgressSchema`), `Activity`, or both. `Activity.Run` says how the work stands in phases, groups, items and log lines ([example](quickstart.md#say-how-a-run-stands)). `EventComplete` may carry `Data` validated by `OutputSchema`; `EventError` carries a typed public-safe error. `EventCancelled` and `EventUnknown` are distinct. Do not close the framework-owned channel or send anything after a terminal event.

Return setup errors before readiness. After readiness, if the producer returns without a terminal event, the SDK may derive one from the return and context: complete for a nil return, cancelled on host cancellation, or a classified error such as `TIMEOUT` at the deadline. On the client, a nil `StreamAction` error does not prove success. Read the terminal event to determine the outcome; EOF after readiness without one means the outcome is unknown.

The accepted catalog revision admits a stream until its ready event has been sent. A catalog that changes later, also by the action itself, ends neither the stream nor its outcome. A plugin built on SDK `v0.69.0` or earlier checks the revision before every event: there, such a change ends the stream and the host records an unknown outcome. The plugin's SDK decides, so nothing is negotiated and any host reads both.

The host's client leaves at a stream's terminal event, which ends the call and cancels the producer's context. Use a context derived with `context.WithoutCancel` for required cleanup after sending the terminal event.

`Cancellation` says what cancelling does: `stop` asks work to stop, and `detach` stops following while native work continues. Neither promises rollback. Empty offers no Cancel, and `detach` requires `Streaming`. The transport client calls `CancelAction(ctx, operationID)`, which ends the producer's context with a cancel cause and reports `found` (false if no action is running under that ID). Providers observe their context; they do not implement the cancel RPC. `resourcev2.ActionStopRequested(ctx)` is true when the context ended because of that call, and false for the deadline, a closed connection and a host that went away. A host that does not negotiate `FeatureActionCancellation`, or that sent no `OperationID`, stops an action by ending the call: the answer is then false. `DeadlineSeconds` bounds execution in both lanes: `0` means 600 seconds, with a maximum of 21600.

The Omniview host uses [`activity.StartResourceActionRequest`](../pkg/activity/activity.go) for the tracked lane of its unified `actions.Service.Run` entrypoint. The type is not a separate `StartResourceAction` Wails method or a provider RPC.

`action.Schema` is a bounded Draft 2020-12 object-root subset shared with native queries and tools. It supports descriptions, nested `properties` and `required`, boolean `additionalProperties`, arrays with one optional `items` schema, string `enum` and `minLength`, and exact inclusive numeric bounds. Use `action.Number("9007199254740993")` for such bounds instead of converting through `float64`. Validation preserves tagged `Value` kinds. Unsupported keywords, including references, `format`, `default`, and `uniqueItems`, fail admission; no value is coerced. A nil action schema leaves that lane undeclared, not validated.

### Affected-resource receipts

Use `EventAffected` to report evidence about native mutations on a streaming action. Set `Event.Affected` to an [`action.AffectedFrame`](../pkg/action/affected.go). Do not use `Data`, `Activity`, or `Error` on that event. Receipts are separate from business output and do not use the progress or output schemas.

| Field | Contract |
| --- | --- |
| `Sequence` | Start at `1` and increment by one for each affected event, including the final watermark. Progress events do not count. |
| `Resources` | A data frame carries 1–256 distinct native identities. Each `AffectedResource` supplies `Type`, `ID`, `Incarnation` and literal `Scope` pairs in increasing dimension order. Use the observed incarnation, not just the resource name. |
| `Disposition` | `DispositionAccepted` means the native backend accepted the mutation. `DispositionUncertain` means dispatch may have caused the mutation. Neither means the whole action succeeded. |
| `Final` | Send an empty final frame only when receipt reporting is complete. No affected event may follow it, but progress and a terminal event may. |

Each frame is limited to 64 KiB of JSON. On the wire the typed frame is strict JSON in the `affected_json` protobuf field, not a generic action result. Receipts carry no provider, route, or authority: the host admits them against the original run context. Do not derive a receipt from planned targets or retry an uncertain mutation to obtain one.

A final watermark reports completeness of the receipt stream, not completion of the action. No affected events means no coverage claim. Without the watermark, observed receipts may be incomplete even if a terminal event arrives. A consumer must not infer that unreported resources were untouched.

### Action previews

A finite action that writes can offer a dry run: the same request, answered with what running it would change, and nothing changed. Declare it on the descriptor and serve it with `PreviewAction`:

```go
resourcev2.Registration[Client]{
	Type: "apps/Deployment",
	Actions: []action.Descriptor{{
		ID: "scale", Scope: action.ScopeInstance, Effect: action.EffectWrite,
		Preview: action.PreviewDryRun,
	}},
	Action: func(ctx context.Context, c *Client, in resourcev2.ActionRequest) (resourcev2.Value, error) {
		// The write.
	},
	PreviewAction: func(ctx context.Context, c *Client, in resourcev2.ActionRequest) (action.Preview, error) {
		// Ask the backend for a dry run of the same write, and describe the difference.
		return action.Preview{
			Changes:  []action.Change{{Path: "/spec/replicas", Op: action.ChangeReplace, Before: "3", After: "5"}},
			Warnings: []string{"Pods are replaced one at a time."},
		}, nil
	},
}
```

**Declare a preview only when the backend honours a dry run.** A backend that ignores the dry-run request performs the change, and no host can tell. If the dry-run flag of an API, a database or an emulator is not honoured for an operation, declare no preview for that action. A preview is a statement about the backend, so write it from the backend's own dry run (a server-side dry run, a validation-only call), not from a guess about what the write would do.

Three layers keep a dry run from writing, and they do not depend on each other:

- The descriptor says which actions answer one. `Descriptor.Preview` is empty (none, the default) or `action.PreviewDryRun`. It needs a finite action with a `write` or `destructive` effect: a `read` or `open-ui` action has nothing to preview, a streaming action cannot be previewed, and a tool declares none.
- The plugin states `FeatureActionPreview` (`actionPreview`) only to a host that announced it, and the SDK client sends a dry run only to a plugin that states it.
- The SDK server routes a request with `dry_run` set to `PreviewAction` and never to `Action` or `StreamAction`, under the same admission, scope, catalog fence and descriptor pin as a run. A request for an action whose pinned descriptor declares no preview is `UNSUPPORTED`, and no handler is called. A dry run carries no `OperationID`; cancel it with its context. The descriptor's `DeadlineSeconds` bounds it as it bounds a run, and a host sets a shorter one.

A registration that declares a preview needs `PreviewAction`, beside `Action`, on `Registration`, `ConnectionActionRegistration` or `PluginActionRegistration`: `NewController` returns `INVALID_REQUEST` for a static registration without it, and discovery returns it for a dynamic one that `ResolveRegistration` produced. A direct provider implements `resourcev2.ActionPreviewer`.

`action.Preview` has three lists, each of whole entries, so that a consumer can cut it entry by entry:

| Member | Contract |
| --- | --- |
| `Changes` | At most 64. Each has a `Path` (a JSON Pointer into the target's object, at most 256 bytes; empty for the object itself), an `Op` (`add`, `replace` or `remove`) and the JSON text of the value `Before` and `After` (one JSON value each, at most 512 bytes). An add has no `Before` and a remove has no `After`. Leave a value out when it does not fit or must not be shown: the change then says where, and not what. |
| `Warnings` | At most 8 sentences of at most 256 bytes, about a run that can go ahead. |
| `Blockers` | At most 8 sentences of at most 256 bytes, about a run that cannot succeed as asked. Say what stops the run here, as data, not as an error: return an error only when the plugin cannot say. A host does not ask a person to approve a run whose preview has a blocker. |

An empty preview says the run would change nothing. A backend whose dry run only says that the request would succeed (many cloud APIs answer that way) gives no list of changes, so state the change the action makes from the request: a delete is a `remove` at the empty path, with the object's JSON as `Before` when it fits.

Paths, warnings and blockers are UTF-8 text without control characters. The whole preview takes at most 32 KiB in its compact JSON encoding. A plugin that has more to say sends the entries that fit and says so in a warning; it never sends a longer value. `Preview.Validate` checks every bound, the SDK server refuses a preview that breaks one with `INTERNAL`, and the client refuses it at the wire. A preview is the answer to a request that was not performed, so no failure of one is an unknown outcome.

On the wire a dry run is `ActionInput.dry_run` (field 8) on the finite lane, and its answer is the `preview_json` arm (field 8) of `Response`: one strict `Preview` JSON document. Resource wire `5` does not change: a host and a plugin that predate the trait never see the field, because the trait is negotiated. The stream lane refuses `dry_run`.

**A descriptor with `preview` is a version gate.** The descriptor codec is strict, so a host built on an SDK before the release that added the member refuses a descriptor that carries it, and does not list the action. A descriptor that declares no preview emits no member, keeps its bytes and its digest, and loads on any host. Move a host and the plugins that declare previews to the new SDK together.

Call `client.PreviewActionPrepared(ctx, request, typ)` after discovery, as for `ActionPrepared`: it sends one RPC. `client.PreviewAction` does cold admission first. Both answer `UNSUPPORTED`, with nothing sent, when the plugin does not state `FeatureActionPreview` or the action's descriptor declares no preview.

### Previewed revisions

A person who approves a preview approves a change to the object as it was then. A plugin that can hold the write to that version says so:

- `PreviewAction` sets `Preview.Revision`, an opaque text of at most 256 bytes with no control character: whatever the backend uses to tell one version of the object from another.
- `Action` and `StreamAction` read `ActionRequest.ExpectedRevision`. When it is set, they **write nothing and answer `CONFLICT`** unless the object is still at it. The check is atomic with the write: a read followed by a write does not keep the promise.
- A `Controller` registration declares this with `PinsRevision: true`; a direct provider states `FeatureActionRevision` (`actionRevision`) from `Features`. Do not declare it unless both sides of the promise hold.

The SDK puts `revision` in a preview only for a host that announced `actionRevision`, and sends `ExpectedRevision` only to a plugin that states it; otherwise the call is `UNSUPPORTED` and reaches no handler. A registration that does not pin is never run against a revision, and its previews carry none. An action of a pinning type that cannot be held to a revision returns no `Revision` and answers `UNSUPPORTED` to `ExpectedRevision`. A controller whose types all come from `ResolveRegistration` sets `Config.DynamicActionRevision`. On the wire it is `ActionInput.expected_revision` (field 10).

### Provider access

An action can ask the plugin whether the person's own credential allows it, so that a host can say why it is not offered. This is advisory availability for the UI. It never authorises: your `Action` handler must still enforce the credential when it runs, and an `allowed` answer never skips a confirmation. Declare the arm on the descriptor and answer it with `ActionAccess`:

```go
resourcev2.Registration[Client]{
	Type: "widgets/Widget",
	Actions: []action.Descriptor{{
		ID: "drop", Scope: action.ScopeInstance, Effect: action.EffectWrite,
		Availability: &action.Availability{
			Reason:   "Your role cannot drop widgets.",
			Provider: &action.ProviderAccess{Operations: []string{"widgets:Drop"}},
		},
	}},
	Action: func(ctx context.Context, c *Client, in resourcev2.ActionRequest) (resourcev2.Value, error) {
		// The write.
	},
	ActionAccess: func(ctx context.Context, c *Client, in resourcev2.ActionAccessRequest) ([]resourcev2.ActionAccess, error) {
		// One call for every action named in in.Actions, all of one target.
		return []resourcev2.ActionAccess{{Action: "drop", State: resourcev2.AccessAllowed}}, nil
	},
}
```

`Operations` are 1 to 8 opaque names of what the action will do, each 1 to 128 bytes, in the provider's own words (a plugin-side permission, an API verb). The arm needs a `Reason` (1 to 200 bytes), which a host shows when it will not show the provider's own text for a denial, and an instance, type or connection action. A plugin action has no arm, and the arm cannot be combined with a `ConnectionOwner`: an access request carries no delegation. Conditions over the displayed record (`When`) stay optional beside it, and need an instance action.

An answer is `allowed`, `denied` or `unknown`. A denial needs a `Reason` of at most 200 bytes. `unknown` says the provider cannot tell: a host runs the action anyway, and the provider's own check at write time decides. An action the request names and the answers omit is `unknown` too. An answer can only narrow what a host offers.

How the SDK holds the arm:

- The SDK applies a finite timeout of five seconds to an access call, as it does to its other short reads, in the client (before negotiation) and again in the server. A caller's shorter deadline wins. A handler that waits on the network must honour its context.
- The SDK server admits the target against the pinned catalog as a run of the action would (provider, dimensions, the type's action capability) before it calls the provider, so a provider never sees a target its catalog does not hold. The decoders hold exact member names and refuse explicit nulls, and an `actionAccess` request may set only its version, operation, route and body.
- The plugin states `FeatureActionAccess` (`actionAccess`) only to a host that announced it, and the SDK client asks only a plugin that states it. The wire is the `actionAccess` ancillary operation: the route, and one JSON document of at most 16 KiB each way in `access_json` and in the response `json`. Both are strict: no unknown member, no duplicate key.
- A request names 1 to 32 distinct action IDs of one target. The SDK server refuses the whole request, before it calls the provider, when an ID is not in the provider's catalog for that target, is of another scope, or declares no `Provider`. The server calls only `ActionAccess`, never `Action`. Answers for actions the request did not name are dropped before the rest are checked, so a valid denial beside them survives. A bad answer (a denial with no reason, an unknown state, an answer twice) is `INTERNAL` and is not returned.
- A registration that declares the arm needs `ActionAccess`, and one that has `ActionAccess` and declares no arm is refused: `NewController` returns `INVALID_REQUEST`. A registration that `ResolveRegistration` produces needs `Config.DynamicActionAccess`, which states the trait before any type is resolved; one that declares the arm or has a handler without the flag is refused. A direct provider implements `resourcev2.ActionAccessor`, and one that lists `actionAccess` among its own traits without it has the trait withdrawn.

### Connection actions on another plugin's connection

A connection action with `Descriptor.ConnectionOwner` runs on a connection the host borrowed from the owner plugin. Declare it in `Config.ConnectionActions`, as any connection action. It differs in four ways:

- The host discovers and resolves the descriptor **without** a token. Only after consent does it set `ActionRequest.DelegationToken`, an opaque grant of 1 to `MaxDelegationTokenBytes` (64) bytes for this one call. It has no JSON member, so a window cannot send one. The SDK binds the client and clears the token before the provider or handler receives the request.
- `ActionRequest.Route` names the **owner's** connection. This plugin's catalog does not hold it, so the SDK neither admits the route against that catalog nor fences the result with it: the host's delegation admitted it. The handler gets a nil client. It finds the borrowed connection in its context: `hostconnections.FromContext(ctx)`.
- The descriptor and the request agree in both directions, before the handler runs. An owner descriptor with no token is `DELEGATION_NOT_ACTIVE` ("The delegated action is not active."). A token for a descriptor with no owner is `INVALID_REQUEST` ("The action takes no delegation."). A token for an instance, type or plugin target is `INVALID_REQUEST` ("A delegation token needs a connection action.").
- It is a unary action with no preview. The catalog refuses an owner descriptor that streams or declares a preview. A dry run or a stream that carries a token is refused. Both client and server require prepared dispatch with the exact pinned `ExpectedDescriptor`.

The SDK server binds the token for the call alone: the owner is the descriptor's and the route is the request's. `CancelAction`, the operation deadline or handler return retires the client, cancels outstanding callbacks even with detached caller contexts, and discards late replies. A second call that presents a token already in flight is `DELEGATION_NOT_ACTIVE`, for any action or route. A client a handler keeps past its call refuses every operation with the same error. The host's service still checks each callback: the token, the owner, the route, the operation, the grant and that the owner connection is started.

Treat raw protobuf messages as credentials. The SDK omits payloads from RPC logs and redacts `fmt` (every verb), `GoString()`, `slog` and `encoding/json` output for the borrowed client and token-bearing message pointers. protobuf-go does not act on `debug_redact`, so the rest cannot be guarded: a direct `String()` call, `prototext`, `protojson` and the wire encoding show the token, including in enclosing requests. A logger that calls `String()` shows it too, as `zap.Any` with a message pointer does. Do not log them that way, and do not enable payload tracing on these RPCs.

Not every refusal is the SDK's. The host issues the token for one call and retires it when the call ends, so it also refuses a token that has expired or whose call has ended. A provider access arm cannot be combined with an owner: an access request carries no token.

#### Actions on what a person chose, planned and then written by the host

A connection action with a `ConnectionOwner` can declare `Accepts`: the person chooses objects of the owner's, the plugin answers what it would change, the person says yes to that list, and the host writes exactly it. The action has no run of its own, and its planner cannot write.

```go
ConnectionActions: &resourcev2.ConnectionActionRegistration[Client]{
	Actions: []action.Descriptor{{
		ID: "drain", Label: "Stop new pods here", Scope: action.ScopeConnection, Effect: action.EffectWrite,
		ConnectionOwner: "kubernetes",
		Accepts:         &action.Accepts{Types: []string{"core/Node"}, Selection: action.SelectMany},
	}},
	PlanAction: func(ctx context.Context, _ *Client, in resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
		owner, err := hostconnections.FromContext(ctx)
		if err != nil {
			return resourcev2.ActionPlan{}, err
		}
		var plan resourcev2.ActionPlan
		for _, chosen := range in.Chosen {
			node, err := hostconnections.Chosen(ctx, owner, "kubernetes", in.Route, chosen)
			if err != nil {
				return resourcev2.ActionPlan{}, err
			}
			value, found := hostconnections.Field(node, "spec", "unschedulable")
			if found && value.Bool {
				plan.Skipped = append(plan.Skipped, resourcev2.PlanSkip{Reference: node.Reference, Reason: "Already closed"})
				continue
			}
			if node.SourceRevision == nil {
				plan.Skipped = append(plan.Skipped, resourcev2.PlanSkip{Reference: node.Reference, Reason: "It has no revision"})
				continue
			}
			// add is for a path with no value, replace for one that has another.
			op := resourcev2.PlanAdd
			if found {
				op = resourcev2.PlanReplace
			}
			plan.Targets = append(plan.Targets, resourcev2.PlanTarget{
				Reference: node.Reference, Revision: *node.SourceRevision,
				Changes: []resourcev2.PlanChange{{
					Path: "/spec/unschedulable", Op: op,
					Value: &resourcev2.Value{Kind: "bool", Bool: true},
				}},
			})
		}
		return plan, nil
	},
},
```

- `Accepts.Types` are 1 to 8 exact types of the owner, and `Selection` is `one` or `many`: there is no default. The action writes or destroys, and neither streams nor previews, is not `Bulk` and declares no `Availability`. It may declare a `Confirmation`, whose title and message may hold `{name}`: the name of the one chosen object, or how many were chosen. A host on SDK v0.83.0 refuses such an action with `{name}`. A registration with such an action needs `PlanAction`, and one with `PlanAction` and no such action is refused.
- `ActionRequest.Chosen` are 1 to 64 objects, each of an accepted type, with its incarnation. The planner reads them with `hostconnections.Chosen`, which answers `CONFLICT` for one that is gone or replaced. The borrowed connection of a plan refuses `Update`. A plan has 30 seconds.
- An `ActionPlan` has at most 64 targets and 64 changes (1 to 16 per target), values of at most 1 KiB and 32 KiB in all. A target names the object, the revision it was read at and its changes; each object is in the plan once, as a target or as skipped with a reason, and only a chosen object is skipped. A path is a JSON Pointer through maps, at most 256 bytes, and no two paths of a target overlap. `add` and `replace` have a value, `remove` has none. A plan over a bound is refused whole. No target and no blocker says there is nothing to change; a blocker says why it cannot run.
- The host refuses what a plugin may not write (the object's identity, write-only fields, anything outside the grant), writes each target under its revision, and reports what became of each. A target's changes are one write.
- Only a host that announced `FeatureActionPlan` (`plugin.Client.Announce`) is offered the action, on every catalog answer. It runs on no other host, and a run of it is refused on all.

### Read actions that follow changes

A host can keep a page's view of a read action current without polling, if the action says what its answer depends on. Declare it on the descriptor. The host runs the action again when that changes, and never on a timer:

```go
resourcev2.Registration[Client]{
	Type: "apps/Namespace",
	Actions: []action.Descriptor{{
		ID: "summary", Scope: action.ScopeInstance, Effect: action.EffectRead,
		Follows: &action.Follows{
			Types:     []string{"apps/Deployment", "apps/Pod"},
			Where:     action.FollowNamed,
			Dimension: "namespace",
		},
		MinIntervalMs: 2000,
	}},
	Action: func(ctx context.Context, c *Client, in resourcev2.ActionRequest) (resourcev2.Value, error) {
		// Read the namespace's workloads and answer with their summary.
	},
}
```

| Member | Contract |
| --- | --- |
| `Follows.Self` | The answer depends on the target's own record, and a new revision of it is a change. It needs an instance action, which has a record. |
| `Follows.Types` | At most 16 types of the plugin's catalog, each of 1 to 256 bytes and each once. A change to a record of one of them, in the records `Where` names, is a change. An action with no connection (plugin scope) cannot name types. |
| `Follows.Where` | Which records of `Types`: `everywhere` (every scope of the connection), `target` (the scope of the target: of the instance, or the query scope of the type target) or `named` (the scope whose `Dimension` has the id of the target as its value). Types need it, and nothing else takes it. `target` needs an instance or type action, and `named` an instance action. |
| `Follows.Dimension` | The scope dimension (1 to 128 bytes) that the target's id is the value of: an action on the namespace `team-a` that names `namespace` follows the records inside `team-a`. `named` needs it, and nothing else takes it. |
| `MinIntervalMs` | The shortest time between two runs that a change causes. Zero means 1000. A declared value is 250 to 600000, and needs `Follows`: it is not a polling period. `Descriptor.MinInterval()` gives the interval a descriptor has. |

Only a finite action with the `read` effect and no `Confirmation` can follow. A host runs a followed action again without asking anyone, so `Validate` refuses a write, a destructive or `open-ui` action, a streaming action and an action that asks a question, whatever it follows. A tool declares none.

A host that binds a page to the action runs it when the first reader attaches, and again when something it follows changes, at most once per interval: one run is in flight and one is owed, and changes that arrive meanwhile make one run. It does not deliver an answer equal to the last one. An action with no `Follows` runs once, and again only when a person asks. A connection's metadata facts are not a way to say an answer changed, and a plugin does not keep a watch of its own for the purpose: declare what the answer follows.

Declare what the answer depends on, and no more. A type the answer does not read makes the action run for nothing, and a type it reads and does not name leaves the answer stale. The types must be types of the plugin's own catalog. A descriptor cannot be checked against a catalog, which can depend on the connection, so `Validate` checks only the shape of a type: a host checks each type against the catalog it holds, and a plugin's own tests can too.

**A descriptor with `follows` or `minIntervalMs` is a version gate.** The descriptor codec is strict, so a host built on an SDK before the release that added the members refuses a descriptor that carries them, and does not list the action. A descriptor that declares neither emits no member, keeps its bytes and its digest, and loads on any host. Move a host and the plugins that declare them to the new SDK together. Resource wire `5` does not change: a descriptor is JSON, and the members travel in it.

### Action feature negotiation

Call `Features` on the same `pkg/resource/v2/plugin.Client` you will use for the run. A Go method's presence does not prove remote support.

| Trait | Meaning |
| --- | --- |
| `FeatureActionCatalog` (`actionCatalog`) | The provider advertises descriptors through `GetActions`. |
| `FeatureStreamingActions` (`streamingActions`) | The provider can serve ready-gated action streams. Still check the selected descriptor's lane. |
| `FeaturePreparedActions` (`preparedActions`) | The transport verifies advertised membership and scoped admission, so the client can dispatch without repeating discovery. |
| `FeatureActionCancellation` (`actionCancellation`) | The transport supports `OperationID` and `CancelAction`. |
| `FeatureStreamWriteProof` (`streamWriteProof`) | An action stream's error event can prove that nothing was written. |
| `FeatureActionReceipts` (`actionReceipts`) | The transport can deliver typed affected events. This does not promise that any action reports receipts. |
| `FeatureActionPreview` (`actionPreview`) | The plugin answers a dry run through `PreviewAction`. The descriptor's `Preview` says which actions it answers for. |
| `FeatureActionRevision` (`actionRevision`) | The plugin's writes can be pinned to the revision of their preview. See [previewed revisions](#previewed-revisions). |

The SDK client announces understood extensions with each request. The server advertises prepared dispatch, cancellation, receipts, and previews (when its provider implements `ActionPreviewer`, as a `Controller` does) only to callers that announce those traits. It validates producer receipts even when the caller did not announce `actionReceipts`, but then omits those events and still sends ordinary events. Treat missing receipt support as unavailable evidence. These traits are part of wire `5` negotiation, not a fallback for an incompatible wire version.

### Operation results

| Result | Required meaning |
| --- | --- |
| `Catalog` | `Provider`, supported `Types`, opaque bound `Revision`, honest `Coverage` |
| `Record` | Requested `Reference`, map-root `Body`, admitted `Representation`, honest `Coverage`; optional native `SourceRevision` |
| `SourcePage` | Stable `Records`, optional `NextCursor`, explicit `Count`, `Coverage`, `Consistency`, optional `SourceRevision` |
| `Representation` | Body-format `ID` and format-contract `Revision` only; shared by finite and source records |
| `SchemaBinding` | Optional targeted observation: distinguish `available`, `absent`, and acquisition-failed `unavailable` |

### Result metadata

| Value | Valid form |
| --- | --- |
| Complete coverage | `Coverage{Kind: "complete"}`; no paths or reason |
| Partial / unknown coverage | `Kind: "partial"` or `"unknown"`; public-safe `Reason` required; each `Paths` entry is an RFC6901 JSON pointer starting with `/` naming a limited body subtree; empty `Paths` means the limitation is not localized |
| Unknown count | `Count{Kind: "unknown"}`; nil value, not zero |
| Exact / estimated count | `Kind: "exact"` or `"estimate"`; pointer to canonical unsigned decimal string |
| Page consistency | `"bestEffort"` or `"pointInTime"`; neither promises snapshot/live handoff |
| Cursor | Opaque source continuation; never reuse across changed target or generation |
| Available schema | Revision, non-empty dialect, exactly one inline document or document reference; `DialectJSONSchema202012`, `DialectJSONSchemaDraft07`, `DialectOpenAPI30` name the dialects the host catalog normalizes |
| Absent schema | No document binding; absence is not acquisition failure |
| Unavailable schema | No inline document; optional reviewed error code, never raw diagnostics |
| Auxiliary schema target | `AuxiliarySchemaTarget{Key, Reference, SourceRevision}` selects one exact resource; `Key` is 1–256 UTF-8 bytes without control characters; optional `SourceRevision` is nonempty when present |

Schema roots are local RFC6901 URI-fragment pointers. For JSON Schema dialects an empty root selects the whole document. For `DialectOpenAPI30` the root MUST name a `#/components/schemas/<name>` entry. No implicit external loading or normalization occurs. Bindings carry no validation claims: the host schema catalog is the only normalizer and validation authority, and JSON bindings with `validation` or `unvalidated` members are rejected as unknown fields.

Schemas do not belong to catalog representations, body provenance, or source identity. Optional `SchemaResolver.ResolveSchema(ctx, SchemaRequest)` resolves exactly one selected target. `SchemaRequest` contains `Route`, `Type`, and `Target`; `SchemaTarget` contains exactly one `Representation *Representation` or `Auxiliary *AuxiliarySchemaTarget`. Resolve catalog defaults before constructing an explicit format ID/revision. Auxiliary selection names one exact resource/key/revision, never all releases or a URL. Missing `FeatureSchemaResolver` means unsupported enrichment, not known absence.

`ValidateSchemaBinding` validates a returned observation without allocating a protobuf tree or acquiring documents. `SchemaDocumentProvider.GetSchemaDocument(ctx, route, exactRef)` is an internal lookup for currently held demanded documents; it must never substitute a newer revision. Public host/broker access instead takes `SchemaDocumentRequest{Request: SchemaRequest, Reference: exactRef}`. Independently admit current principal, grant, route, type, target, and exact resolved association before and after acquisition. Shared bytes, group/version documents, and digests do not grant access. Providers never supply editor model URIs or file matches.

`SourcePage` is bounded source acquisition, not a host query/history engine. Failed discovery is an error, not empty complete coverage. On error, callers discard the accompanying result.

## Exact values

`Value` preserves scalar intent. Set exactly the selected payload; the zero value is invalid.

| Kind | Go payload | Tagged JSON example |
| --- | --- | --- |
| `null` | No payload | `{"kind":"null"}` |
| `bool` | `Bool` | `{"kind":"bool","value":false}` |
| `string` | `String` | `{"kind":"string","value":"welcome"}` |
| `int64` | Canonical decimal `Int` | `{"kind":"int64","value":"-9223372036854775808"}` |
| `uint64` | Canonical decimal `Uint` | `{"kind":"uint64","value":"18446744073709551615"}` |
| `double` | Finite `Double`; preserves negative zero | `{"kind":"double","value":-0}` |
| `timestamp` | UTC RFC3339 `Timestamp` | `{"kind":"timestamp","value":"2026-01-02T03:04:05Z"}` |
| `list` | `List`; selected nil means empty list | `{"kind":"list","value":[]}` |
| `map` | `Map`; selected nil means empty map | `{"kind":"map","value":{}}` |

Use `JSONToValue` for map-root native JSON documents. Integral tokens retain exact signed/unsigned intent; fractional/exponent tokens become doubles. JSON strings remain strings, even when they resemble timestamps.

`ValueFromNative` preserves supported Go scalar types without a JSON float round trip. Use `TimestampValue` for explicit time intent.

`values.go` — complete standalone program using [Value JSON encoding](../pkg/resource/v2/value_json.go).

```go
package main

import (
	"encoding/json"
	"fmt"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func main() {
	value, err := resourcev2.JSONToValue([]byte(`{"count":18446744073709551615}`))
	if err != nil {
		panic(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(encoded))
}
```

Save `values.go` at the module root, then run:

```sh
GOWORK=off GOFLAGS= go run ./values.go
```

Expected output:

```json
{"kind":"map","value":{"count":{"kind":"uint64","value":"18446744073709551615"}}}
```

## Results and errors

Public error text must be safe for users. Never pass native error strings, credentials, private URLs, or configuration to `NewError`. It places detail directly in `Message` without redaction.

`pkg/resource/v2/errors.go` — contextual type excerpt from [source](../pkg/resource/v2/errors.go).

```go
type ResourceOperationError struct {
	Err         error             `json:"-"`
	Code        string            `json:"code"`
	Title       string            `json:"title"`
	Message     string            `json:"message"`
	Suggestions []string          `json:"suggestions,omitempty"`
	Fields      map[string]string `json:"fields,omitempty"`
}
```

`Fields` says what is wrong with the input of a failed action or mutation: a map from a place to a public sentence. A key is a JSON Pointer ([RFC 6901](https://www.rfc-editor.org/rfc/rfc6901)) into the action's params or the mutation's body, 1 to `plugin.MaxErrorFieldKeyBytes` (256) bytes. A value is one sentence of 1 to `plugin.MaxErrorFieldValueBytes` (200) bytes, public-safe like `Message`. Both are valid UTF-8 with no control character. At most `plugin.MaxErrorFields` (32) entries. A map crosses only beside a `Message` that crosses (a missing, over-long or invalid `Message` takes it with it), and never for `PROVIDER_ERROR`. A map that breaks any bound, repeats a key, holds a control character or holds a key that is not a JSON Pointer is dropped whole, never cut, and the class and `Message` still cross. `Error()` and the status text never include it. The largest status (a full map and a 2,048-byte `Message`) is about 22 KiB in the trailer; see [what crosses the transport](resource-v2-contracts.md#results-and-errors).

Keep raw diagnostics in `Err`. `Unwrap` exposes them locally; JSON and `Error()` exclude them. The host retains final redaction, trusted provenance, and recovery policy. Across the resource transport the classification, `Message` and `Fields` cross (`Message` as a `LocalizedMessage` detail of the gRPC status, only for a reviewed class, valid UTF-8, at most `plugin.MaxErrorMessageBytes` bytes; `Fields` as a `BadRequest` detail of the same status, sorted by key, only beside a `Message` that crosses); `Title`, `Suggestions` and `Err` do not. A provider built on an older SDK sends the classification only, and its `Message` arrives empty and its `Fields` nil. A host built on an older SDK skips the `BadRequest` detail and reads the class as before.

| Condition | Classification |
| --- | --- |
| Missing object | `NOT_FOUND` |
| Unsupported capability | `UNSUPPORTED` |
| Invalid canonical request | `INVALID_REQUEST` |
| Stale/missing required pin | `RESET_REQUIRED` |
| Retired source continuation | `CONTINUATION_EXPIRED` |
| Bounded payload/page exceeded | `RESOURCE_LIMIT` |
| Context cancellation / deadline | `CANCELLED` / `TIMEOUT` |
| Unknown error or unrecognized code | `INTERNAL` |

See [`IsErrorCode`](../pkg/resource/v2/errors.go) for the full accepted vocabulary. A classifier may decline with nil. Registration classifier runs before controller classifier; existing typed errors and cancellation retain classification.

## Optional extensions

Negotiate remote features through [`FeatureNegotiator`](../pkg/resource/v2/features.go). Static transport method sets do not prove support.

| Task | Interface / source | Key obligation |
| --- | --- | --- |
| Show connection inventory UI | `ConnectionBrowser` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Discovery does not start clients |
| Discover dimension values | `ScopeValuesProvider` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Values do not grant or constrain acquisition |
| Learn that dimension values changed | `ScopeValuesWatcher` in [ancillary.go](../pkg/resource/v2/ancillary.go) | A signal, never a list: call `changed`, and the host reads `ScopeValues` again |
| Add display metadata | `PresentationProvider` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Does not replace catalog capability declarations |
| Resolve one selected schema and held documents | `SchemaResolver`, `SchemaDocumentProvider` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Explicit target; preserve absence/failure; exact-reference document lookup |
| Declare relationships | `RelationshipProvider` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Declarations only; the host's extractor reads the links |
| Report resource health/events | `HealthProvider` in [ancillary.go](../pkg/resource/v2/ancillary.go) | Resource health is not connection health |
| Describe/stream actions | `ActionCatalog`, `StreamingActioner` in [ancillary.go](../pkg/resource/v2/ancillary.go) | One `ready` after native establishment, optional progress and receipts, then one terminal event |
| Publish source sessions | `SourceProvider`, `SourceEmitter` in [source.go](../pkg/resource/v2/source.go) | Emit snapshot, snapshot boundary, then changes; declare honest continuity |

An installed owner can separately opt in to the native `omniview.extension.v1.Owner`
service with `Config[T].RelatedReads`. Each `RelatedReadRegistration[T]` fixes the
versioned `Operation`, `RootType`, static `Sources` (1–8 distinct type IDs) and
typed `Read` callback. `sdk.RegisterResourcePlugin` binds the service to the
installed owner. `RelatedSourcesV1` reads only the registration. `ReadRelatedV1`
dispatches on an active client generation under a checked session and catalog
revision. Both methods require a mutually verified gRPC channel. The request
and response are closed JSON in one `google.protobuf.BytesValue`: 16 KiB
request, 512 KiB response (16 KiB for metadata), including protobuf framing.
Registration rejects source lists whose encoded discovery response exceeds
that metadata limit, including JSON escaping and the protobuf envelope.
Neither service uses resource commands, native queries or JS.

The callback receives the private incarnation-bearing root and only the collection
targets the host admitted. Use their **type-specific** authorities and scopes.
The root type as a source denotes only that exact point Get, never a collection
of other roots. The host may preauthorize a selection-only query dimension as
`any`; identity dimensions must retain the root's exact selection.
Re-read and authorize the root UID before acquisition and before returning.
Read through the leased client with the caller's native credentials, not a cache
or a more privileged client. Reserve work before each page or lookup: at most
8 acquisitions, 64 objects per page, 2 MiB decoded input total and 5 seconds.
Use a byte-limited reader and native page size; collecting then slicing is invalid.
`Sources` in the result names the authorized families actually examined, never
object counts. `complete` certifies exhaustive acquisition **and** read rights
over each examined nonroot family scope. Establish both independently of
candidate presence: a missing or denied individual candidate must not determine
coverage or reveal its existence. Otherwise return generic partial coverage,
or a permission error if no family can be examined. Supply at most 129 private candidates
(one overflow witness), with 1–64 string/finite-number fields, 1–4 exact evidence
references and an optional exact neighbor. Return no count, cursor or truncation
flag. The host independently checks evidence, consent and the 64 KiB compact
UTF-8 disclosure limit including `state`, `rows`, `coverage` and `truncated`.
Cancellation does not release the authenticated window's physical read slot
until its handler returns. Overlapping reads fail without starting native work.

Source sessions begin with a framework-issued `begin` frame. Providers emit snapshot observations and call `EndSnapshot` with coverage and continuity before sending changes. Snapshot-only sessions terminate at the boundary; update sessions terminate with reset or failure. Catalog `sourceUpdates` capabilities declare `gapFree` or `bestEffort` continuity. Existing explicit non-Kubernetes `AcquireOnConnect` policy still requires that capability; it does not make every connection an inventory consumer. Hosts supply session and generation tokens and frame limits, and must reopen after a reset.

`SourceOpenRequest.Binding` supplies the selected `Representation{ID, Revision}` once per generation. Finite `Record` and compact `SourceRecord` use that same format type. Observations retain tagged `Value` bodies, per-record coverage, and independent `DocumentCoverage.KnownAbsent` paths. Frame sequences use unsigned decimal strings in JSON; protobuf retains `uint64`. `CompactSourceRecord` adapts a finite record without schema copies.

Initial finite/source dispatch requires the exact accepted catalog observation. Ongoing source checks use `SourceOperationalContractEqual` and `CheckSourceCatalog`: retain the originally captured native binding epoch, selected type/format/operation/scope, identity/query dimensions, and continuity. Presentation, unselected support, and global catalog revision do not retire a healthy selected source. Partial discovery cannot prove withdrawal or grant unobserved support. Schema observations never change source identity.

Source admission also requires an SDK-owned `CatalogBindingEpoch`; custom providers issue and bind that epoch through the existing catalog helpers. A source-updates operation owns its snapshot and changes; it does not require or grant independent finite enumeration. Snapshot-only finite/native-query adapters still admit their actual acquisition operation, including opaque native-query contracts without schema metadata.

Resource wire version `5` rejects incompatible peers before interpreting changed payloads: a host and a plugin built on different resource wires refuse each other's first call, so rebuild them together. Wire `5` closed the [relationship vocabulary](#relationships), so the link relations `controller` and `member` became `owns` and `member_of`, and a derived link carries its `Direction`. Action descriptors still travel as JSON inside protobuf, but their vocabulary changed on wire `4` and `effect` is required. The retired bare-route catalog, schema-bearing representation, compact schema-revision, and bulk editor-list result tags are not reinterpreted. A finite adapter must demand schemas separately and must not fabricate source-session support.

Framework owns stream channels and completion. Send events and return; never close framework-owned channels. See [stream lifetime contracts](resource-v2-contracts.md#utility-and-stream-lifetime).

### Scope value change signals

`ScopeValuesProvider` answers once. A provider that also implements `ScopeValuesWatcher` tells the host when the answer changed, so a picker shows the values that exist now and notices that a chosen value is gone. The watch is an invalidation signal, not a second copy of the list: it carries no values, the host reads `ScopeValues` again, and `ScopeValues` keeps its admission and its limits.

```go
func (p *provider) WatchScopeValues(ctx context.Context, route resourcev2.AccessRoute, dimension string, changed func()) error {
	if dimension != "zones" {
		return resourcev2.NewError("UNSUPPORTED", "dimension cannot be watched")
	}
	changes, stop := p.subscribe(route) // subscribe before the first signal
	defer stop()
	changed() // the watch is live: the host reads now
	for {
		select {
		case <-changes:
			changed() // after ScopeValues would return the new values
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
```

- **Provider.** Call `changed` once the watch is live and after each change, once `ScopeValues` returns the new values. The host reads on every signal, so the first call is its read after the subscription and a change that lands in between is not lost. A missing call leaves a stale list; an extra one costs a read. `changed` never blocks, any goroutine may call it, and it does nothing once the watch has ended. Calls coalesce: the host is told at least once after the last call, not once per call, and a slow host never delays the provider. Return when `ctx` ends; return `UNSUPPORTED` for a dimension the provider cannot watch. A nil return before cancellation ends the watch and the host may open it again. A panic in `WatchScopeValues` ends that watch with `INTERNAL` and never the plugin process; the SDK logs only the Go type of the panic and the stack, and sends the host fixed text. The SDK joins the provider on every exit, so a provider that ignores cancellation holds its stream.
- **Negotiation.** `FeatureScopeValuesWatch` (`scopeValuesWatch`) is advertised only for a provider that implements `ScopeValuesWatcher`, which includes `ScopeValuesProvider`, and not when an explicit `FeatureNegotiator` leaves it out. A host built on SDK v0.26.0 or earlier refuses a trait list it does not know and then does not start the plugin, so a plugin states a trait outside the v0.26.0 list (the baseline, which is frozen) only to a host that announced it. `Client.Features` announces by sending the request metadata `omniview-resource-feature-extensions`: a comma-separated list of the trait names it understands, in values of at most 1024 bytes each. A plugin ignores a longer value whole, a name it does not know and a value it cannot read, so an announcement never fails the call. A plugin built before the watch is admitted unchanged by a host that has it, which finds no trait and never opens the watch. A plugin that has the watch works with a host that does not: that host is told the trait list it always was.
- **Host.** Negotiate first, then open one `Client.WatchScopeValues(ctx, route, dimension, changed)` per route and dimension, under the accepted catalog observation that `ScopeValues` uses for that route; the watch is fenced once, when it opens. The callback runs on the stream's goroutine and must not block. Read `ScopeValues` on each call, one read at a time, with one more read if signals arrived meanwhile. A watch that ends because `ctx` did returns `ctx`'s error, so `errors.Is(err, context.Canceled)` holds after a cancel; cancel `ctx` to stop the watch. `UNSUPPORTED` means the plugin does not serve the watch for that dimension: do not retry it. Any other end, whether the stream failed, the provider panicked (`INTERNAL`) or the plugin ended the watch, loses the signal source and not the plugin: read `ScopeValues` again, then reopen with backoff.
- **Wire.** `ResourceAncillary/WatchScopeValues` takes the `AncillaryRequest` of `scopeValues` (operation `watchScopeValues`, route, and the dimension in `type`) and streams `ScopeValuesStreamEvent`, which holds the wire version and nothing else.

### Source-session transport

This SDK uses scoped receive controls from the maintained
[`omniviewdev/grpc-go`](https://github.com/omniviewdev/grpc-go) fork.
Its module path remains `google.golang.org/grpc`.

Go does not inherit dependency replacements. Each application or plugin module
that consumes this SDK must select the same fork in its own root `go.mod`:

```sh
grpc_fork=github.com/omniviewdev/grpc-go
grpc_version=v1.85.2-0.20261226152344-6b9ef6035007
go mod edit \
  "-replace=google.golang.org/grpc=${grpc_fork}@${grpc_version}"
go mod tidy
```

The host and Kubernetes plugin have independent module roots. An unchanged
provider that uses SDK v0.10.0 can retain stock gRPC.

For this SDK, compilation fails without the root replacement because stock
gRPC does not provide the scoped receive APIs.

The controls require native `grpc.Server.Serve`. Configured methods fail with
`FailedPrecondition` under `ServeHTTP`; that transport cannot enforce these
ingress bounds.

A partial message has a five-second deadline. A healthy wait between complete
messages has no partial-read timer. An ordinary message timeout cancels only its
RPC. A physical HTTP/2 DATA frame has a separate absolute five-second deadline;
progress does not extend it. If that frame remains incomplete, the transport
closes the broken connection because HTTP/2 cannot parse another frame through
missing bytes.

Use `IsFatalSourceTransportError` from `pkg/resource/v2/plugin` to identify this
local transport failure. Retire the unhealthy provider transport. Do not infer
the failure from an error message or treat every RPC timeout as connection loss.

### Resource log-session ownership

Use the existing logs capability's `ResourceSessionProvider.CreateResourceSession`,
not a second client registry or custom resource-log tool. Canonical resource data
stays a `Value`; supplied references and routes are validated actual bindings,
not fabricated prerequisites. An explicit route must match the selected
connection metadata; absent metadata does not grant a connection or authority.

`CreateSessionOptions.SessionID` is an optional caller-chosen UUID for acceptance
and cleanup correlation. It grants no authority and does not make creation
idempotent. If an owner supplies an ID, it must close that ID after a failed or
lost acceptance response rather than retrying creation blindly.

The returned session is an acceptance receipt, not native readiness. Admission
inherits creation cancellation; once accepted, producer lifetime is independent
of that initiating RPC. Close, shutdown, or generation retirement cancels the
session and fences late output. The SDK retains the existing native-generation
lease until every native producer actually exits; cancellation alone is not
evidence of drain or permission to destroy an in-use client. Handlers must honor
their accepted context and close native readers so draining can finish.

## Export inventory

The [advanced export inventory](resource-v2-contracts.md#export-inventory) separates provider, host, utility, and transport audiences. Transport framing is not a provider-author API.

## Next steps

- [Add a resource operation](resources.md).
- [Own a native connection lifecycle](connections.md).
- [Expose agent-only work](capabilities.md#agent-only-work).
- Look up [concurrency and ownership](resource-v2-contracts.md#concurrency-and-ownership), [safety ceilings](resource-v2-contracts.md#safety-ceilings-and-exclusions), or [recorded boundary decisions](resource-v2-contracts.md#cleanup-contract-decisions).

## Link keys

Two resources of two plugins that no relationship relates are one thing when both carry a value that identifies it: an ARN, the DNS name of a load balancer, a security group identifier. A plugin declares where such values are in its records, never names another plugin, and a host that keeps history joins the values when it reads. The package [`pkg/link`](../pkg/link) holds what a value is (the kinds, their cardinality, strength and normalizers), the declarations, and the one reader of the keys of a record; [`pkg/link/linktest`](../pkg/link/linktest) holds the check a plugin runs in its own tests and the cases every join must give the same links for.

| Declaration | Where | Wire |
| --- | --- | --- |
| `ResourceType.Keys` (`[]link.KeyField`: kind, path, separator, relationship, and the condition `When`) | the type | field 17 of `ResourceType`; the condition is field 5 of `KeyField`, a `KeyCondition` message |
| `Catalog.KeyKinds` (`[]link.KindSpec`: kinds the plugin adds under its own name) | the catalog | field 6 of `Catalog` |
| `Catalog.ConnectionKeys` (`[]link.ConnectionKey`: what the connection reaches) | the catalog | field 7 of `Catalog` |
| `HistoryPolicy.RecordListings` (a type with no update source is recorded from each list) | the type's history policy | field 3 of `HistoryPolicy` |

They travel under the announced extension feature `linkKeys` (`FeatureLinkKeys`), independent of `historyDeclarations`: `Client` announces it on every call, and a plugin sends the fields only on a call that announced it, so a host built on an SDK that has none of them never receives a field its strict admission would refuse. `contract.ResourceWire` is unchanged. A catalog that carries them is checked as a whole by `ValidateCatalog` (`ValidateKeys`): a path may name a place only, a kind is a core kind or one the plugin adds under its own name, a plugin kind is never sensitive, and a relationship is one of the vocabulary. `ValidateDerivedFactsOf` also refuses a derived link whose target names another provider than the observed object does: what resources of two plugins have in common is a key, never a link one of them names.

A key field may declare a condition, `KeyField.When` (`link.KeyCondition`: a path with no `#`, one to eight texts of one to sixty-four bytes, and whether the text only has to begin with one of them). The field is read only for a record that meets it, as a Service holds the security groups of a load balancer only when its type is `LoadBalancer`; any other record gives no key of the field and counts no value of it as one its kind refuses. The condition came after `linkKeys` and travels under the same feature, so a host built on an SDK from before it, which announces `linkKeys`, refuses a catalog that declares one: its strict admission does not know the field. Move the host and the plugin together. `contract.ResourceWire` is unchanged. The kinds read the forms that bodies carry (the provider ID of a node, an in-tree volume ID, an EFS volume handle, the `dualstack.` alias that Route 53 writes), the identifiers of AWS refuse a value that is not in lower case, and there is no kind of log groups: a log group is held and referred to by its ARN. [`pkg/link`](../pkg/link) lists the surface as `sdk/link@2`.

The core kind `git.commit` (`link.KindGitCommit`) is the full object id of a commit: 40 hex digits, plain, or `sha1:<id>` and `<ref>@sha1:<id>`, as Flux writes a revision (the ref may be empty). An abbreviated id, the 64 digits of a SHA-256 repository (on GitHub a public preview, so its commits get no link) and a chart version are refused, so one field may be declared for sources of every kind.

The CI run or the commit **holds** the key (no `Relationship`); what was made from the commit **refers** to it (with a `Relationship`). A link joins a resource that refers to the resources that hold: two that both hold the value, or both refer to it, are not linked, and nothing says so. Finding by identifier returns holders. A reference links to the first 8 holders, so prefer one holder for each commit. A commit is the same commit in a fork: a link says one commit, not one repository. A SHA-1 checksum has the same shape, so never declare the kind on a checksum or token field.

Fields that carry it: Argo CD `status.sync.revision` and, with several sources, `status.sync.revisions`; Flux `status.lastAppliedRevision`, and for an OCI source, whose `lastAppliedRevision` is a `sha256` digest, `status.lastAppliedOriginRevision`; in Terraform Cloud, `commit-sha` of the `ingress_attributes` of a run's configuration version (`vcs-commit-sha` belongs to a state version, not to a run).

The core kind `git.repository` (`link.KindGitRepository`) is `host/path` of a Git repository: the host in lower case, with no scheme, user, default port, `.git` or trailing slash. It reads URLs of `https`, `http`, `ssh`, `git`, `git+https` and `git+ssh`, the scp form `git@host:owner/app`, and a Terraform module source (`git::`, `//subdirectory`, `?ref=`). A user or password is never kept. `owner/app` with no host, local paths, words and `oci://` references are refused. The path keeps its case except on `github.com`, `gitlab.com` and `bitbucket.org`, which take a name in any case: elsewhere two casings are two values, since a missed link is better than a wrong one.

A query and `//` are read only in a Terraform source: `git::`, or with no scheme in the scp form or on `github.com`, `gitlab.com` or `bitbucket.org`; any other value with one is refused. On those three, `orgs`, `settings`, `groups` and `-` as the first segment are refused. `dl.cloudsmith.io`, whose paths hold tokens, is refused. On `github.com` and `bitbucket.org` the path is an owner and a name; on `gitlab.com` it is two or more segments, up to `/-/`. A segment that looks like a token refuses the value: a known token prefix, a UUID, or 16 or more letters and digits with no separator that change class often. This is a best effort: a random token of 16 letters and digits passes about 1 time in 4, and one of letters only, of digits only or broken up by separators passes too. The value is not sensitive, so declare the kind only on a field that names a Git repository, and never on a Helm repository field.

Known misses, where no link is made: `github.com:owner/app` with no user, `www.github.com`, hosts with no dot (`gitea`, `localhost`), IPv6, unicode hosts (punycode works), `%20` and `+` in paths, Bitbucket Server SSH against HTTPS, casing on `ghe.com`, Codeberg and self-hosted servers, and repositories named by a hash or a UUID.

The record of the repository on its Git host holds it; these refer to it, with a `Relationship`: Flux `GitRepository` `spec.url`; Terraform workspace `vcs-repo.repository-http-url` (`vcs-repo.identifier` is `owner/repository` with no host and gives no key); the image label `org.opencontainers.image.source`. Argo CD `spec.source.repoURL` and `spec.sources.#.repoURL` also name Helm repositories (a source with a `chart`), and a key condition cannot say "no chart", so do not declare the kind on them.

The core kinds `ceph.fsid`, `ceph.host`, `ceph.pool` and `ceph.rbd.image` (`link.KindCephFSID`, `KindCephHost`, `KindCephPool`, `KindCephRBDImage`) join the records of a Ceph cluster across plugins, so that a Ceph plugin and a Proxmox VE plugin that never name each other still link a storage to its pool and a VM to its disk. All four are exclusive and strong.

- `ceph.fsid` is the `fsid` of the cluster, a UUID (`ceph fsid`), written in lower case with hyphens. The Ceph plugin holds it on its connection and on its cluster record, and two connections, or two records, that hold the same fsid are one cluster. A record of another plugin refers to it.
- The other three write `<fsid>/<name…>`, so a pool `rbd` or a host `pve1` of two clusters are two values and never link. A value with no fsid is refused.
- `ceph.pool` is `<fsid>/<pool name>`, in the case of the name. A pool is named by name, not by id. A pool has an id that is never reused and does not change when the pool is renamed (`ceph osd pool rename`), but the storage configuration of Proxmox VE holds only the name, and a plugin that has no call to the cluster cannot find the id. After a rename the storage that holds the old name points at no pool, which is true.
- `ceph.rbd.image` is `<fsid>/<pool>/<image>` or `<fsid>/<pool>/<namespace>/<image>`; the default namespace has no segment. An image is named by pool, namespace and name, not by its image id (the `id` of `rbd info`, which survives `rbd mv`). Proxmox VE has the pool and the namespace in the storage and the image in the volume name (`vm-100-disk-0`), and has no id. `rbd` refuses `/` and `@` in these names, so the parts are unambiguous, and the kind refuses them too. A renamed image is a new value.
- `ceph.host` is `<fsid>/<host>`, where the host is one DNS label in lower case, as `hostname -s` writes it: the CRUSH host bucket takes that name by default (`crush_location`), and a node of Proxmox VE is named after the host name of the machine. A name with a dot is refused and never cut at the first dot, so a bucket named by a fully qualified name makes no key.

The Ceph plugin holds `ceph.host`, `ceph.pool` and `ceph.rbd.image` on its own records. Proxmox VE refers to them from a node, a storage and a guest disk.

- The image is the part of a Proxmox VE volume name after the last `/`. A linked clone is the volume `base-9000-disk-0/vm-101-disk-0`; its key is `<fsid>/<pool>/vm-101-disk-0`. `<fsid>/<pool>/base-9000-disk-0/vm-101-disk-0` is accepted, but it names an image in the namespace `base-9000-disk-0`, which is another thing. The kind cannot detect it. `base-…/` names the parent image.
- These kinds never trim a name; only a lone `ceph.fsid` loses the space around it, as every UUID does. (A key field with a separator trims each item before its kind reads it, as for every kind.) A name with a space at either end, in any position and with any Unicode space (U+00A0, U+0085, U+2003, U+3000), is refused, so `vm-1` and `vm-1 ` are never one key; no space may stand between the fsid and the `/`. The nil UUID and the maximum UUID are not an fsid in any of the four kinds. Invisible characters inside a name stay exact matches, because Ceph permits them.
- Who holds and who refers: only the Ceph plugin holds `ceph.fsid`. A Proxmox VE cluster record refers to it, with a `Relationship` on its key field. A connection key has no `Relationship` and is always held, so a Proxmox VE connection never lists `ceph.fsid`, or it would be merged with the Ceph cluster. Ceph holds host, pool and image; Proxmox VE refers to them. An `rbd` storage names its pool in `pool` and uses `rbd` when it has none; a `cephfs` storage has no `pool` option and makes no `ceph.pool` key. An external cluster has `monhost` in `storage.cfg` and no fsid, so its author must obtain the fsid or write no key.
- One malformed connection key (a kind with a value its normalizer refuses) makes the whole list of connections fail validation, as for every core kind.

A reader built before a core kind refuses a whole catalog, or list of connections, that names it. So a reader names the core kinds it has beyond a frozen sixteen (those of SDK v0.47.0 to v0.72.1), in request metadata that the SDK's client and `AnnounceFeatureExtensions` write, and a plugin, or a host that answers for one, leaves out the keys of the others: from the keys of each type, the connection keys of a catalog, and `Keys` and `SignIn` of a connection. It logs each kind left out once for each reader. A host that answers for a plugin passes on only what it was sent: if its own SDK does not have a kind, a consumer that does gets none of its keys from that host. Move the host to the newer SDK. A plugin declares the kind with no condition on the host's version.

### Connection keys

A connection also holds keys that its plugin reads from its own configuration, without a call to the target, such as the origin and the certificate authority of the API server of a cluster, or the account of a cloud profile. `types.Connection.Keys` (`[]link.ConnectionKey`, JSON `keys`, omitted when empty) lists them with the connection, so they are known while it is not connected; the keys of a catalog (`Catalog.ConnectionKeys`) come in addition once it is connected. Only core kinds may be listed, at most `link.MaxConnectionKeys`, each with a value its kind accepts and no two alike. `link.ValidateConnectionKeys` says which, and `ValidateMetadata` calls it wherever a connection, a list of connections, a status or an overlay is checked: a plugin does not send a key it would be refused, and a host does not take one.

A host that predates the member refuses a connection that has it, and with it every connection of the plugin, because a connection is decoded strictly. So the keys travel under the announced extension feature `connectionKeys` (`FeatureConnectionKeys`), which is not `linkKeys`: a host built on SDK v0.46 announces `linkKeys` and knows no such member. `Client` announces it on every call, and a plugin sends `keys` only on a call that announced it, on every path that carries a connection: the lifecycle calls (`load`, `get`, `stop`, and the statuses of `start`, `check` and `state`) and the ancillary list, native, update and watch calls. A host that did not announce it is sent the same connections without `keys`; the plugin's own connections keep them. `contract.ResourceWire` is unchanged.

The keys are the plugin's, not the host's. `ApplyConnectionOverlay` and `UpdateConnection` discard submitted keys. An override inherits keys only when its private data is nil and its `ID`, `UID` and `Data` match the native profile or, failing that, the previous effective profile. A change of target drops the keys until the plugin lists them again. `UpdateConnection` returns the effective keys.

`link.SPKIDigests` writes the certificates of a PEM bundle as values of `x509.spki`: for each `CERTIFICATE` block that parses, the lower-case hex SHA-256 of its `SubjectPublicKeyInfo`. It returns the first `link.MaxConnectionKeys` distinct values in sorted order, or none when the input exceeds `link.MaxSPKIBundleBytes` (1 MiB). Every plugin that holds a certificate authority as a key hashes it with this function and no other. A cluster whose configuration skips the verification of TLS states no authority, and the pair rule (`link.PairRules`: the authority and the origin of its API server) links it to no cluster.

## Whom an action is for

`Presentation.AgentOnly` offers an action to agents and to no person: a host leaves it, and its preview, out of every menu, button, palette, batch and shortcut. Use it for the finite form of an action that a person has as a stream: an agent is offered no streaming action, and a person would otherwise read two entries for one job.

- An action that no agent would be offered is refused: a hidden or streaming one, one without a `ParamsSchema`, one with `Presentation.Agent` set to `false`, an `open-ui` one, and a connection or plugin action without `Presentation.Agent` set to `true`, which it needs to reach agents at all. `Descriptor.PersonEligible` and `Descriptor.AgentEligible` answer whom an action is for.
- It is no protection. A page of the plugin can still run the action, and a person sees its runs as any other, so give it a label that names the job.
- The member travels only to a host that announced `actionAgentOnly` (`FeatureActionAgentOnly`). A host that predates it is sent the action without it, and offers it to people too. A run that such a host pins to that form is still a run of your declaration.

## What takes an action back

`Descriptor.ReversedBy` names the action of the same type and scope that ends the state that this one left, so that a host can keep what a person left open: `suspend` by `resume`, `cordon` by `uncordon`, and `drain` by `uncordon` too, though that brings no Pod back. It does not mean that the run is undone, and a host never says Undo: after a run that succeeded it shows the opposite's own label, while that action is offered. Name none for scale or edit: they leave no state that another action ends. Both actions are writes. The named one is offered to people (neither hidden nor agent-only), may require input, for which a host opens its form, and names no opposite of its own: only the action that opens a state does.

A `Controller` refuses a registration, and connection or plugin actions, whose opposite is not in the same registration or breaks these rules. A registration from `ResolveRegistration` is never refused for the action that it names, since rights or an optional part can leave an action out: a missing opposite leaves the member, and one that breaks the rules drops the member and keeps the action (`FormState` is treated the same way). A member that its own descriptor cannot carry, on a read, naming itself or not visible text, is a fault of the descriptor like any other: listing the actions of that type fails. Where registrations of one type are merged, an opposite that the merge drops leaves a member that points nowhere, and a host then says nothing; an action that two of them declare differently, such as with two opposites, is itself left out of the catalog. A provider that is not a `Controller` is held only to what one descriptor says. The member travels only to a host that announced `actionReversedBy` (`FeatureActionReversedBy`); an older one is sent the action without it, and a run that it pins to that form is still a run of your declaration.

## What an action's form shows

A host draws a form from `ParamsSchema`. Three members, sent only to a host that announces
`actionFormHints`, let it show more than keys and empty fields. The host announces it itself with `Client.Announce`, as it does
`connectionTarget` and `activityRun`: the SDK does it for no host. A host that does not announce them is
sent the actions without them, and pins a run to what it was sent; any other pin must match the
declaration in full. A pin that states no default is that older form too: it still passes after a plugin
adds a default.

- `SchemaProperty.Title` is the label: one line of plain text of at most 64 bytes. The key stays the
  name on the wire.
- `SchemaProperty.Default` is what the action uses when the property is not sent. It is what runs: the
  SDK's controller puts it in the input of an absent property before it calls the handler, at any depth
  of the objects and lists that were sent. A host shows it and never sends it. **No default stated is
  not `false`, `0` or `""`**: the host shows no value at all. A required property has none, and a
  default satisfies the property's type, enum, bounds and `minLength`. A provider that serves actions
  itself, without the SDK's `Controller`, gets no fill: it applies its own declarations with
  `resourcev2.FillActionDefaults`, the function the controller uses. A host uses it to show what a run
  will be given, with those values marked as defaults, and still sends the input unfilled. The filled
  input has the limits of any input: it is refused when the defaults take it past one. A number's default
  is held to its bounds as the double that a run is given.
- `Descriptor.FormState` names a read that fills the form.

Only an action's descriptor takes titles and defaults. A native query's input schema and a check
param's schema refuse them.

### A field that shows what stands

A parameter of an action that accepts chosen objects (`Accepts`) may say where in such an object the value
that it sets stands now, with `SchemaProperty.Path`: a JSON Pointer (RFC 6901) below the root of the
object's body, such as `/spec/limits/cpu`. An element of a list is named by its index:
`/spec/disruption/budgets/0/nodes`. The host reads the object itself and shows what stands there in the
field. No code of the plugin runs, so the form opens while the plugin sleeps. An index is followed only into a
list of one entry: among several, a host cannot know that it is the one that is meant, and says that it does
not know.

```go
"cpu": {Type: action.SchemaString, Title: "CPU", Path: "/spec/limits/cpu"},
```

- Only a string, number, integer or boolean parameter has a path: not one within an object or a list, and
  none of an action that accepts nothing. It has no `Default`, which would be written over what stands when
  the person leaves the field alone, and it is not in `Required`: a required parameter is sent even when
  nobody touched it, which writes back what stood when the form opened.
- A host shows a value only where it can read one: with several objects chosen, only where all of them
  agree. Where it cannot read, or a value is withheld, it says that it does not know. It never guesses.
- A value of another type is shown as text where the parameter's type can hold it so: the number `1000` in
  a string parameter. Otherwise it is not known.
- A field that the person left alone is not sent, whatever it showed. **A planner reads a parameter that it
  is not sent as "leave it as it is", never as "remove it"**: the person may not have seen what stands.
- A path is one place. It cannot say "the entry that your plan would change": name one only where the plan
  writes that very place.
- Sent only to a host that announces `actionFormPaths`, which the SDK does for every host that has it. An
  older host is sent the action without the paths, and pins a run to what it was sent.

### The read

The named action is declared with the one that names it: a finite read of the same scope, without a
`Confirmation`, with no required input. A plugin that declares otherwise is refused. A host that reads a
list without the read (it resolves one run against a list of one) shows the form with no state and
keeps the action.

Its result is a `resourcev2.FormState`; a handler returns `FormState.Value()` and a host reads it with
`resourcev2.ParseFormState`, against the asking action's `ParamsSchema`. A field may state `current`, a
scalar of the property's own type, `minimum` and `maximum` for a numeric property, `unit` and `setBy`.
A member that is absent is **not known**: a plugin that could not read the autoscaler states no
`minimum`, `maximum` or `setBy`; it does not state the schema's bounds or `0`.

A host runs the read when the form opens and, when the read declares `Follows`, again when what it
follows changes, no sooner than its `MinIntervalMs`; never on a timer. A read that the autoscaler
changes declares the autoscaler's type in `Follows`. And:

1. The state is for one object. A batch is never one read for each object.
2. Closing the form cancels the read.
3. An answer whose read began before the latest change is dropped.
4. An answer never overwrites a field the person has edited.

An empty field shows `current` beside it and sends nothing, so the default applies. Only a required
field is prefilled with `current`, and it is sent.

### Lines about what the action would hit

A read may also answer lines that the form draws beside its fields ("Evicted: 3 Pods"). It declares them in its
`OutputSchema` with `resourcev2.FormFactsSchema`, 1 to 8 in the order they are drawn, each with a key and a title, so
the form has its lines when it opens and nothing moves when the answer comes. The handler gives the same lines as
`FormState.Lines` and answers them by key in `FormState.Facts`: a `Value`, and optionally a `Detail` and a `Tone`
(`error` or `warning`). Use one list for both `FormFactsSchema` and `FormState.Lines`: a handler that leaves out a
declared key, or gives no `Lines`, fails the whole read, its current values too. Every declared line is sent. One that could not be read is `Unknown`, which is its own member
and never a value of zero or none; so is one that is not answered or whose value cannot be drawn (too long, not one line
of plain text, or with the form of a credential), so that a bad line costs itself and nothing else. A host reads the
lines with `resourcev2.ParseFormFacts` and the read's `OutputSchema`, in the declared order, and reads no other. A host
that does not read the titles of a schema draws no lines.

### Example: scale

```go
scale := action.Descriptor{
    ID: "scale", Label: "Scale", Scope: action.ScopeInstance, Effect: action.EffectWrite,
    FormState: "read-scale",
    ParamsSchema: &action.Schema{
        Properties: map[string]action.SchemaProperty{
            "replicas": {Type: action.SchemaInteger, Title: "Replicas", Minimum: action.Number("0")},
        },
        Required: []string{"replicas"},
    },
}
read := action.Descriptor{
    ID: "read-scale", Label: "Read scale", Scope: action.ScopeInstance, Effect: action.EffectRead, Hidden: true,
    Follows: &action.Follows{Self: true, Types: []string{"autoscaling::v2::HorizontalPodAutoscaler"}, Where: action.FollowEverywhere},
}
```

`read-scale` answers, for a Deployment that an autoscaler holds between 2 and 8:

```go
whole := func(n string) *resourcev2.Value { return &resourcev2.Value{Kind: "int64", Int: n} }
return resourcev2.FormState{Fields: map[string]resourcev2.FieldState{"replicas": {
    Current: whole("3"), Minimum: whole("2"), Maximum: whole("8"), Unit: "replicas",
    SetBy: "HorizontalPodAutoscaler web",
}}}.Value()
```

`replicas` is required, so the form opens on 3 and sends what stands in the field. It offers 2 to 8 and
says that the autoscaler sets other values back. With no autoscaler the read states `current` alone.
