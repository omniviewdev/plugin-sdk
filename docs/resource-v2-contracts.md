# Resource v2 advanced contracts

**Review status:** implementation candidate, not an approved public contract. This document describes current source behavior and caller obligations. It does not approve the admission, lifecycle, overlay, or transport policies identified in [code review](resource-v2-code-review.md) and [specification comparison](resource-v2-spec-review.md).

For a plain-language comparison with the previous resource APIs, start with the [v1-to-v2 overview](sdk-v1-v2-overview.md). Concrete Kubernetes/Helm filenames below are integration landmarks, not required provider contracts; that overview also records remaining genericity limits.

[Documentation home](README.md) · [Quickstart](quickstart.md) · [Resource tasks](resources.md) · [API reference](resource-v2-api.md) · [Connection tasks](connections.md)

Use this page for detailed admission, ownership, lifetime, limits, and pending contract decisions.

## Navigation

- [Responsibilities and source map](#responsibilities-and-source-map)
- [Export inventory](#export-inventory)
- [Construction and examples](#construction-and-examples)
- [Route-qualified admission](#route-qualified-admission)
- [Connection lifecycle and overlays](#connection-lifecycle-and-overlays)
- [Concurrency and ownership](#concurrency-and-ownership)
- [Utility and stream lifetime](#utility-and-stream-lifetime)
- [Results and errors](#results-and-errors)
- [Relationship vocabulary](#relationship-vocabulary)
- [Safety ceilings and exclusions](#safety-ceilings-and-exclusions)
- [Cleanup contract decisions](#cleanup-contract-decisions)

## Responsibilities and source map

| Owner | Responsibility | Source/caller landmarks |
| --- | --- | --- |
| Provider domain | Canonical identity, explicit routes, scoped capabilities, representations, honest source results | SDK `pkg/resource/v2/domain.go`, `ancillary.go`, `ancillary_types.go`, `source.go` |
| Optional controller | One configured inventory and native-client registry; lifecycle, leasing, admission and result fences | SDK `Controller`, `Config`, `Registration`, `Lifecycle`; Kubernetes `pkg/plugin/resource/native_provider.go` constructs it |
| Connection registry | Own actual configured profiles and active generations; utilities share this registry rather than create another | SDK `ConnectionContextProvider`; `pkg/v1/{exec,logs,metric,networker}` consumers |
| Transport | Negotiate features/version, validate raw input before decoding, adapt domain values, preserve classification and readiness | SDK `pkg/resource/v2/plugin`, protobuf adapters, `proto/resource/v2` |
| Host | Authorize invocation, issue authority, capture accepted catalog observations, bind source epochs, redact errors, persist/replay desired overlays | Host `backend/pkg/plugin/resource/{catalog_binding,finite_operations,ancillary_service}.go` |
| Runtime/UI | Select independent catalog capabilities and maintain explicit target context; negotiate optional ancillary features | Host finite/subscription services and resource table consumers |

Kubernetes separates native catalog assembly, presentation, and relationships into `native_catalog_assembly.go`, `native_presentation.go`, and `native_relationships.go`. Helm `register.go` composes handlers; `request.go`, `catalog.go`, `read.go`, and `operations.go` own their respective workflows. These are organization boundaries, not extra registries or interface layers.

## Export inventory

This is an ownership inventory, not blanket approval of every exported declaration. Families below include their request/result values and constants. An exported transport helper is not thereby a provider-author recommendation.

| Audience | Export family | Actual use and boundary |
| --- | --- | --- |
| Provider author | `Provider`; optional `Getter`, `Enumerator`, `NativeQuerier`, `Mutator`, `Actioner`; domain identity/scope/value/catalog/page types | Kubernetes native and Helm providers construct canonical values. No mandatory CRUD, namespace, enumeration, or live source. |
| Provider author | `Config`, `Registration`, `Lifecycle`, `NewController`, `Controller.WithClient` | Kubernetes `native_provider.go` composes native/Helm registrations and the client lifecycle. Custom providers may omit this controller. |
| Provider author | Ancillary provider interfaces, `SourceProvider`, source and action event types | Optional schema, presentation, relationships, health, actions and source sessions; negotiate feature availability remotely. |
| Provider author | `NewCatalogBindingEpoch`, `BindCatalogRevision` | Custom providers issue source/configuration generations; controller users receive binding automatically. See executable example. |
| Provider author / utility integration | `ValueFromNative`, `NativeFromValue`, `JSONToValue`, `TimestampValue`, `ScopeForAddress`, `ScopeForPointRead`, `PointReadAddress`, `AdmitPointRead`, `PointObservations`, `PointChanges`, validation and bounded-size helpers | Preserve exact scalar intent, validate canonical shapes, and bound source pages without protobuf construction. These helpers do not authorize work. |
| Provider author / host integration | `Subject`, `Part`, `ValidateSubject`, `MaxPartTextBytes`, `AddressKey`, `AddressKeyVersion` | A `Subject` points at a resource through a route, with an optional opaque `Part`, or at the connection alone when its `Reference` is nil. `ValidateSubject` checks its shape and bounds the part text; it gives the text no meaning. `AddressKey` is the canonical string of an address with its host-issued authority, for authorization and for identity inside a host window; `DurableAddress.Key` is the one across connections. Neither grants access. |
| Provider author / host integration | `RelationshipType` and its methods, `EdgeDirection`, `ExtractorMethod`, `DerivedLink.Direction`, `ValidateRelationshipCatalog` | One closed vocabulary of relationships, the table of which end records each, and the checks every peer applies. A relationship is meaning only and never grants access. See [relationship vocabulary](#relationship-vocabulary). |
| Provider author / host integration | `ResourceOperationError`, `NewError`, `ErrorClassifier`, `ErrorCode`, `IsErrorCode` | Provider classification crosses transport; host assigns trusted provenance and final public text. |
| Host/integration | `Session`, `WithSession`, `SessionFromContext`; connection copy/config comparison and overlay contracts | Host and SDK utility composition carry diagnostic context and manage configured profiles. Session labels are not authentication. |
| Host/integration | `WithCatalogRevision`, `WithCatalogRevisionForRoute`, observation accessors/checkers, `CatalogBindingEpoch` | Host `finite_operations.go`, `ancillary_service.go`, and `catalog_binding.go` pin admitted observations and detect actual binding changes. |
| Host/integration | `AdmitCatalogOperation`, `ValidateOperationResult`, feature negotiation | Host finite/subscription services reuse domain admission and fence results; remote method sets do not prove support. |
| Utility integration | `ConnectionContextProvider`, `ConnectionContextConsumer`, `WithUtilityConnection` | Existing utility managers bind native work to the sole started registry. Ordinary nonreference utilities do not need fabricated catalogs. |
| Transport only | `ToProto*`/`FromProto*`, wire validation/version/policy helpers, generated protobuf messages | SDK plugin servers/clients and utility adapters. Host subscription equality now uses domain-owned `CanonicalReadTarget`, not protobuf adapters. |

Qualified-observation transport framing and RPC-boundary clearing belong behind SDK internal/transport ownership. Provider code uses validated observation helpers, never binary headers or token parsing. The framing cutover does not remove host epoch inspection or custom-provider generation issuance.

## Construction and examples

[Go package overview](../pkg/resource/v2/doc.go) and [executable examples](../pkg/resource/v2/example_test.go) cover four real API compositions:

1. `ExampleProvider`: catalog-only implementation with no native client or finite methods.
2. `ExampleGetter`: get-only controller with one exact registration, descriptor, host-issued example authority, and accepted revision pin. No enumeration capability is implied.
3. `ExampleLifecycle`: load configured profiles, explicitly start, lease a configured profile, stop, and close.
4. `ExampleNewCatalogBindingEpoch`: immutable custom provider without Controller; issue one actual binding epoch and bind its native metadata revision.

Register a provider through `sdk.RegisterResourcePlugin(plugin, provider)`. The examples deliberately isolate domain construction from plugin process setup. A custom mutable provider must additionally synchronize generation publication, cancel retired work, and fence dispatch/results; issuing a token alone supplies none of those safeguards.

Create/update/delete catalog declarations are independent: `OperationCreate`, `OperationMutationUpdate`, and `OperationDelete`. `MutationRequest.Operation` remains `create`, `update`, or `delete`; admission maps the requested verb to its exact declaration. `OperationSourceUpdates` declares source continuity, not writes. Implementing `Mutator` does not imply all write verbs.

## Route-qualified admission

Connection selects access, not identity. Addresses contain provider, host-issued authority, opaque type, identity scope, and opaque ID. Incarnation and source revision remain optional opaque observations. Neither a native authority hint nor equal hints grant authority or sharing rights. A declared `Environment` (fingerprints of the target) is history and correlation evidence only: it is never part of an address, a `DurableReference` built from it never replaces the host-issued authority for authorization, and equal environments never grant access (see [durable identity](resource-v2-api.md#durable-identity)).

The default and qualified helpers serve different call shapes:

- `WithCatalogRevision` supplies one explicit observation for a single-route source call.
- `WithCatalogRevisionForRoute` supplies an observation keyed by exact provider and route. Use it for a separate read of another route, and optionally for the source itself. Relationship discovery pins the source route only.
- Matching qualified observations take precedence over default observations. A wrong qualified observation cannot fall back to a correct default.
- `QualifiedCatalogRevisionFromContext` never falls back. `CatalogRevisionForRouteFromContext` does. Duplicate qualified entries fail closed, even if their revision strings match; helpers append rather than overwrite. Duplicate lookup yields a present invalid token, and admission rejects it.
- Admission validates the bounded observation set and exact current catalog equality. Missing, malformed, duplicate, or stale required observations return `RESET_REQUIRED`; aggregate excess returns `RESOURCE_LIMIT`. A new cached revision must never silently replace the accepted token.

Pins are observations, not grants. The host must first authorize provider/authority/type/scope/operation. Finite operations, resource ancillary operations and targeted source sessions require accepted observations. Discovery, feature negotiation, connection management, and pin-free native leasing do not. A read of another route cannot borrow the source route's pin.

A native metadata change changes the bound catalog revision but not the source epoch. Replacing/reconfiguring the actual native binding changes its epoch, including A→B→A transitions. Custom providers retain an issued epoch for one actual binding; stateless providers issue one per instance. Never invent a constant epoch or rotate it merely for schema/catalog churn.

`CatalogRequest.Refresh` carries explicit discovery intent through domain, JSON, adapters, and wire. Default requests observe installed support only. Optional schema resolution cannot rotate native catalog identity, authority, or source generations. Explicit refresh errors remain local to that refresh; initial discovery and native identity/scope are still mandatory.

## Connection lifecycle and overlays

Controller is the sole state owner. Configured profiles and registered clients are distinct. Discovery does not start clients, and no operation selects the first active connection implicitly.

- Configured, unstarted profiles report `DISCONNECTED`. Start publishes one pending slot and reports `PENDING` through readiness inspection while construction runs.
- `CreateClient` and optional `OnStart` must finish before the slot becomes usable. Successful startup reports `CONNECTED`, which means registered lifecycle state, not network health. They also share one acquisition deadline (60 s by default, 1-300 s through `ConnectionAcquisitionTimeoutSetting` or its `Default`): on expiry the start fails with `TIMEOUT`, the slot is freed and waiters are released, even when a hook ignores its context. A start whose generation is canceled is released the same way once its hooks have had one second to return, and fails with `CANCELLED`. The deadline never applies to the retained client or generation context. A client a hook returns after its start was abandoned is destroyed without `OnStart`, and its `OnStop` and `DestroyClient` may overlap the next generation of the same connection.
- Startup failure cancels and cleans up the slot. Every nonnil returned client is destroyed exactly once, including failed starts. Safe `FAILED` status survives client cleanup; no client/error diagnostic is retained for that status.
- Explicit retry creates a fresh slot and clears the failure marker. Stop or meaningful configuration replacement also clears it; display-only edits preserve it.
- Stop/configuration retirement/Close prevent new leases, cancel the generation, stop its source sessions, wait for current leases, then invoke `OnStop` and `DestroyClient`. Cleanup uses a context without the retired generation's cancellation; callbacks must not depend on cancellation to end cleanup.
- Unknown profile IDs return `NOT_FOUND`. `GetConnectionStatus` does not wait, start, acquire a resource lease, or probe the network. `CheckConnection` is the separate optional health operation.

The startup creator's request cancellation cancels startup until construction completes. A concurrent waiter canceling its own request does not own the shared slot. Accepted native generation lifetime then belongs to the controller, not the completed start RPC. Request leases combine caller cancellation with generation/controller cancellation; dispatch fences reject retired results even when native callbacks ignore cancellation.

`ApplyConnectionOverlay` replaces the explicit in-memory desired overlay: upserts are manual profiles/overrides, disabled IDs are tombstones, and empty overlay restores native configuration. Native refresh cannot erase overrides or resurrect tombstones. The host owns persistence and startup replay; the SDK does not rewrite native configuration files.

Inventory application stages changed routes, blocks new starts there, cancels/drains old generations, then publishes effective inventory together. Failed teardown or canceled application keeps previous desired inventory, but already retired clients stay retired. Reapplying an earlier overlay does not resurrect old clients or epochs. Display-only changes preserve active clients; ID/UID/data/private client configuration changes retire them. Nil private override data can inherit source-owned credentials only when public client configuration remains unchanged; explicit empty private data clears it. Hosts must not persist native private credentials.

The v2 gRPC overlay request carries private client configuration in an optional
`sensitiveData` field beside each upsert's public connection fields. The client
reads `GetSensitiveData`; the server restores it with `SetSensitiveData` only
after bounded, strict admission. Omission and an explicit empty object retain
their distinct inheritance/clear semantics across the wire. This request-only
field does not change public `Connection` JSON: inventory, status, and watch
serialization still exclude private values. Never copy credentials into `Data`.

Hosts and plugins must both use the private-overlay transport fix. The tagged
v0.12.0 client drops private values during JSON encoding; rebuilding only the
plugin cannot repair that client. A fixed client sending private data to an
older strict server fails admission instead of silently accepting the edit.

## Concurrency and ownership

Controller serializes inventory changes with `configMu`; nested acquisition order is `configMu` then registry `mu`, never the reverse. Registry `mu` protects slot publication, lease admission and retirement. Teardown waits and provider callbacks run outside `mu`. Inventory teardown still holds `configMu` across callbacks: callbacks must not synchronously reenter inventory mutation/refresh. Do not synchronously Stop/Close/reconfigure the same generation from a callback holding its lease: retirement waits for that callback.

Callbacks for different requests, source sessions and connections can run concurrently. Synchronize shared native clients and provider state; callback execution does not imply single-threaded access. Cancellation is cooperative. Native creation, finite work and source callbacks must observe their contexts, and emissions must remain cancellation-aware. A blocked callback can block retirement.

Constructor registration slices are snapshotted shallowly; nested registration scopes/value slices, the Lifecycle object and captured callback state must remain immutable after construction unless the provider synchronizes its own callback state. Do not infer deep ownership from the top-level slice copy.

Controller copies mutable connection configuration at ingress, inventory/status egress and callback/session boundaries. Exported mutable credential containers remain owned even with `json:"-"`; opaque native handles/unexported implementation state retain their deliberate native ownership. Editing a profile snapshot does not apply configuration. Admitted source targets and descriptor containers receive independent snapshots, including provider callback copies, so mutation cannot widen retained admission. General finite request/result containers must not be mutated concurrently with SDK use; produce independently owned results rather than reuse mutable buffers across calls.

Source emitters are framework-owned. A provider emits snapshot observations, a snapshot boundary with coverage and continuity, then changes. Reset and failure are terminal; cancellation ends the session. A `bestEffort` declaration does not promise gap-free continuity.

The host caller must close each `SourceStream` or cancel its opening context when it stops receiving, including on errors. The send-stall watchdog bounds cooperative provider work, not the lifetime of a blocked gRPC `SendMsg` or its RPC handler. Canceling the derived provider context cannot cancel the underlying transport; the handler joins the send before releasing stream ownership. This transport assumes a trusted host that owns cancellation. Less-trusted network receivers require a separate transport termination policy; the watchdog is not an autonomous transport-drain guarantee.

Source snapshots and upserts must match the admitted representation and all catalog-declared identity dimensions. Removals must match the admitted identity and scope. Structural frame validation alone does not establish catalog-bound observation admission.

## Utility and stream lifetime

`WithConnection` requires a configured, already-started native generation and supplies its actual configured-profile snapshot. Metadata is only a selector. `WithClient` exposes the registered native client under a lease; with no lifecycle configured its client is nil. Neither helper probes, implicitly starts, chooses a default connection, or grants resource access.

Reference-bearing exec/log/metric/forwarding work carries actual canonical reference/route and accepted catalog observation, without requiring an unrelated Get. Explicit route-only intent still requires a matching selected configured connection. Ordinary opaque selectors and cluster metrics do not require fabricated references or catalog pins. Body encoding validation alone does not establish connection admission.

Creation/admission and accepted session lifetime differ by utility; do not infer one shared guarantee:

- **Resource forwarding:** caller and generation cancellation remain attached through native creation/readiness. Acceptance retains the exact session's configured-generation lease until close, native completion, or retirement. Completing the initiating RPC does not close an accepted forward.
- **Logs:** `CreateResourceSession` registers a `connecting` session and starts native acquisition asynchronously. Its connection lease covers admission only; the session context is detached from the creation RPC before native handler/resolver readiness. Registry retirement alone does not cancel or await that acquisition. Integrators must explicitly close affected log sessions when retiring a connection, or shut down the log manager. Returning a session is not proof of native readiness. Whether to enforce generation ownership inside this asynchronous engine remains a public-contract review decision.
- **Exec:** its session engine owns accepted-session close and RPC-independent lifetime. Do not infer forwarding's retained-lease implementation merely from the shared resource admission helper.
- **Metrics:** queries, polls, and streams retain their actual request/stream cancellation and owner-scoped subscriptions. Equal local subscription IDs on different connections cannot steal output.

Action streams emit one `ready` after native establishment, optional progress and affected-resource receipts, then one terminal event (`complete`, `error`, `cancelled` or `unknown`). Return setup errors without ready. The catalog admits a stream before its producer runs and does not hold it after that: the producer may write before it is ready. The framework handles producer return separately from channel closure, refuses events after the terminal event, and rejects a successful return without ready. A receipt watermark ends receipt reporting, not the action. See [receipt sequencing](resource-v2-api.md#affected-resource-receipts) and [feature negotiation](resource-v2-api.md#action-feature-negotiation). Remote metric streams also complete open/ready admission before exposing output. A remote client's Go method set does not prove support: use `FeatureNegotiator` before optional ancillary startup.

Scope value watches (`ScopeValuesWatcher`) are admitted once, when they open, with the catalog fence that `ScopeValues` has. A later catalog change does not end one: a signal carries no data, and the host's re-read is admitted afresh. The handler joins the provider on every exit: cancellation reaches the provider's context, and the handler returns only after the provider does, so a provider that ignores cancellation holds its handler. `changed` is one pending signal: it never blocks the provider, a burst of calls is one more frame, and a call after the watch ended does nothing. The provider runs on a goroutine of its own that no stream interceptor covers, so the handler recovers its panic and ends the watch with `INTERNAL` and fixed text, after delivering a signal that was pending; the panic value is never sent or logged, only its Go type and the stack. The SDK adds no timer, so a host that must bound a silent watch sets its own.

Action parameter and output schemas require unique names in each `required` list, including nested object schemas. Nil or empty lists impose no required fields. A required name need not appear in `properties`; that JSON Schema behavior remains valid. Duplicate names fail descriptor validation with `INVALID_REQUEST` before publication.

## Results and errors

- **Schema:** `available` requires revision, dialect, and exactly one inline document or document reference. `absent` has no document binding. `unavailable` is acquisition failure, not absence; it cannot include inline document. Optional unavailable reason is a reviewed machine code, never diagnostics. Bindings carry no validation claims; the host schema catalog decides dialect support, normalization, and validation, and JSON `validation`/`unvalidated` members are rejected as unknown fields. Dialect constants `DialectJSONSchema202012`, `DialectJSONSchemaDraft07`, and `DialectOpenAPI30` name the host-normalized dialects; SDK validation requires only a non-empty dialect. Roots are local RFC6901 URI-fragment pointers; for JSON Schema dialects an empty root selects the whole document; `DialectOpenAPI30` roots MUST name a `#/components/schemas/<name>` entry. No implicit external IO or normalization occurs.
- **Representation:** one `Representation{ID, Revision}` body-format reference serves finite and compact source records. Canonical Get requests and read targets select a format explicitly. Hosts may resolve an omitted UI choice only from `DefaultRepresentation` before dispatch. Schema availability/revision never enters data provenance.
- **Targeted schemas:** optional `SchemaResolver.ResolveSchema(ctx, SchemaRequest)` returns one `SchemaBinding`. Exactly one explicit current representation or exact auxiliary resource/key/revision is required. `AuxiliarySchemaTarget.Key` is 1–256 UTF-8 bytes without control characters. Missing optional support is unsupported enrichment, not absence. Providers supply neither editor model URIs nor file matches.
- **Coverage:** `complete` has no limitations; `partial` and `unknown` require a reason and retain path limitations. Each `Paths` entry is an RFC6901 JSON pointer that starts with `/` and names a limited body subtree; other forms fail with `INVALID_REQUEST`. Failed/denied discovery is an error, not empty complete coverage.
- **Count:** `unknown` has no value; `exact`/`estimate` use canonical unsigned decimal strings. Unknown is not zero and page length is not automatically total count.
- **Cursor:** optional opaque source continuation, not a host query cursor or portable source identity. Preserve source semantics; never fabricate continuity or silently reuse a cursor across changed targets/generations.
- **Scope:** valid empty `oneOf` matches nothing, including query-only dimensions. It is neither invalid nor `any`; adapters must return an honest empty page without broad native acquisition. Query-only dimensions cannot be inferred narrow from identity alone.
- **Page:** `SourcePage` is bounded finite acquisition, with explicit coverage, consistency and optional source revision. It does not promise snapshot/watch cutover or final query planning.

`ResourceOperationError` carries reviewed C02 classification. `Title`, `Message`, and `Suggestions` must be public-safe when providers construct them. `NewError` places its detail directly in public-facing `Message`; never pass raw native error strings, credentials, URLs or private configuration. Put raw native diagnostics in `Err`, excluded from JSON and reachable through `Unwrap`. `Error()` serializes only classification/public text, not `Err`. Host redaction and canonical AppError provenance remain authoritative.

**What crosses the transport.** The resource provider server sends the classification and `Message`: `Message` rides in the gRPC status as a `LocalizedMessage` detail (locale `en`) beside the `ErrorInfo` that carries the class, and `ResourceDomainError` restores it as `Message`. It crosses only for a reviewed class, only when it is valid UTF-8 and at most `plugin.MaxErrorMessageBytes` (2048) bytes; otherwise the class arrives without a sentence. `Title`, `Suggestions` and `Err` never cross, and the status text stays fixed. A reader that does not know the detail skips it, and a reader of a provider built on an older SDK gets an empty `Message`, so the detail needs no wire-version change: it is not a field of a resource message. The sibling services that share `ResourceRPCError` (resource exec, host connections) still send the classification only. The sentence is the provider's assertion: the host redacts it, bounds it again, and decides which classes may show it.

**Field map.** `ResourceOperationError.Fields` maps a place in the input of a failed action or mutation to one public sentence. A key is a JSON Pointer (RFC 6901), 1 to 256 bytes; a value is 1 to 200 bytes; both are valid UTF-8 with no control character (NUL, newline, tab, DEL, the C1 range); at most 32 entries (`plugin.MaxErrorFields`, `MaxErrorFieldKeyBytes`, `MaxErrorFieldValueBytes`). It rides in the same gRPC status as a `BadRequest` detail (one `FieldViolation` per entry, `Field` the key and `Description` the sentence, sorted by key). The map is a second channel for the same kind of text as `Message`, so it crosses only when a sentence is actually carried: a missing, over-long or invalid `Message` takes the map with it, a typed `PROVIDER_ERROR` never carries one, and the reader drops a map that has no carried sentence beside it. A map over any bound, with a repeated key, a control character or a key that is not a JSON Pointer is dropped whole, never cut, and the class and `Message` still arrive. The reader finds the first `BadRequest` detail in the raw status and refuses to decode one over the encoded bound; a first detail that is malformed or over a bound means no map, and a later detail never takes its place. Like the sentence it is no field of a resource message, so it needs no wire-version change: an older reader skips the detail and an older provider sends none. Streaming action error events do not carry it.

**Size of an error status.** The largest status an error can carry (32 entries of a 256-byte key and a 200-byte value, and a 2,048-byte sentence) is 17,151 bytes encoded. gRPC sends it base64-encoded in the `grpc-status-details-bin` trailer: 22,868 bytes, about 22 KiB. The SDK sets no header limit, so gRPC-Go's default holds (16 MiB for the header list, client and server). A transport in between that limits the header list to 8 KiB would lose the whole status, class included, not only the map; a test crosses the largest status over a real connection. Providers that expect such a hop should keep the map short.

`IsErrorCode` defines accepted vocabulary; unknown errors/codes fall back to `INTERNAL`. Cancellation/deadline remain `CANCELLED`/`TIMEOUT`. Classifiers may decline with nil; registration classifier precedes controller classifier, while existing typed errors and cancellation retain classification. Denial, internal and unknown failures never become trusted host recovery instructions merely because providers supplied text.

## Relationship vocabulary

`RelationshipType` is closed: the core types and a plugin's own `<plugin>.<name>`, as [the API reference](resource-v2-api.md#relationships) lists them. A relationship is semantics. It does not authorize following the link, reading its target, or widening a route or scope binding; target admission is unchanged.

A host that reads relationships from a plugin:

- Reads which end records a relationship from `RelationshipType.HolderDirection` and `RelationshipDescriptor.HeldBySource`, and keeps no table of its own.
- Calls `ValidateRelationshipCatalog` on the descriptors it gathered from all the types of a plugin before it relies on the direction of a plugin relation. A host also checks that the prefix of a plugin relation is the plugin's own ID; the SDK checks the form only.
- Takes a derived link as stated. The observed object holds it, and `DerivedLink.Direction` says whether that object is the origin or the destination, so a host never infers the end from the relation. A link names the relationship and the target; it is not a descriptor and carries no extractor.
- Treats a `Derived` that fails `ValidateDerivedFacts` as absent and keeps the observation; the SDK does the same before it sends or after it reads one.

Renaming a relation a plugin emits is a break of the resource wire, as `contract.ResourceWire` `5` was: a peer that still sends the old name would have its links dropped without a word, so the versions refuse each other instead. An optional field that travels only under an announced extension feature is not a break.

## P07/C04 schema ownership cutover

This contract supersedes earlier P07/C04 schema-bearing operational representations and global-catalog source-lifetime coupling. It does not relax their authorization, canonical identity, native epoch, continuity, schema/privacy, scalar, raw-wire, completeness, ownership, or memory requirements.

- Required connection readiness comprises authenticated native generation, bounded discovery, effective scope, native identity, and admitted support. Schema acquisition is optional demand, never a startup wrapper or all-catalog enrichment pass.
- Initial finite/source dispatch keeps exact catalog observation. Ongoing `SourceOperationalContractEqual` compares the selected type, format ID/revision, operation/scope, relevant dimensions, native identity hint, and update guarantee. `CheckSourceCatalog` also compares the originally accepted `CatalogBindingEpoch`; it never acquires a fresh epoch to bless old work. Global revisions, presentation, and unrelated support are not lifetime fences.
- Partial discovery cannot establish removal or authorize unobserved operations. Unknown selected support returns unavailable rather than complete-empty support or replacement authority. Confirmed selected withdrawal and native retarget/disconnect/reconfiguration remain fail closed.
- Schema bindings and demanded documents live only on optional target entries. Keep one host normalizer/store and exact target-to-document association. Current-schema-dependent authoring/privacy fails closed when enrichment is insufficient; independently authorized raw data remains usable.
- Internal `GetSchemaDocument(ctx, route, exactRef)` only reads held demanded references. Host/broker `SchemaDocumentRequest{Request, Reference}` independently admits current principal/grant, route/type/target, and exact resolved reference, with final generation/access checks. A digest or shared group/version document is never a grant.
- This cutover shipped on resource wire `3`. The current resource wire is `5`; incompatible resource cohorts fail explicitly, without schema-claim stripping or shape fallback. Removed tags and names remain reserved. The callback broker and resource-aware exec/log/metric/forwarding lanes retain separate wire version `2`; the process/lifecycle protocol remains `1`.

## Safety ceilings and exclusions

Candidate policy `omniview.resource-wire-policy.v1` bounds frames at 32 MiB, bodies at 16 MiB, semantic value depth at 64, nodes at 262144, fields at 1048576 and source pages at 256 records. Aggregate frame/page budgets apply before generated decoding; record limits do not multiply aggregate allowance. Protobuf-tree, JSON-tree and semantic-value depth checks are separate boundaries, not interchangeable traversal counters. Qualified observations have 4096-byte individual revision and conservative 32 KiB aggregate limits; targets are bounded at 256. Metric lanes separately bound used-ID tombstones at 4096 and retained admission metadata at 32 MiB.

Schema documents and raw byte slices consume byte budgets, not one field per byte.
JSON and protobuf schema admission retain the 16 MiB document limit and the 32 MiB message limit.

String-only metadata maps avoid reflective key/value copies without changing
UTF-8, quoted-JSON byte, field, node or depth admission budgets.
Semantic collections still consume their existing field and node budgets.

Raw protobuf admission and direct adapter admission bound protobuf message depth at 208, counting the root at zero and including wrappers. Semantic Value depth remains 64, counting the root Value at zero. Map entries, list containers, and enclosing RPC messages therefore do not consume the semantic Value depth budget. The independent protobuf node, field, and byte limits remain in force.

These are candidate safety ceilings, not latency promises, planner budgets, or approved product policy. Hosts may lower effective limits. The separate predicate/projection policy remains 64 KiB. `ValueWireSize` and `RecordWireSize` support bounded source construction without allocating transport messages.

Domain admission uses typed traversal for `Value` trees to avoid repeated reflection field discovery and tag parsing. This is not a validation bypass: inactive payload fields and containers still consume the same budgets and receive the same checks, in declaration order. Generic metadata traversal remains reflective. Changes to the `Value` layout must also update `metadataBudget.valueFields` and its budget-boundary tests.

History ingestion/storage, search, timeline, universal planning, schema normalization (P07), and strong P05 source continuity are excluded. Advisory updates never claim replay, gap-free delivery, or atomic snapshot/live handoff. Domain documentation does not turn excluded engines into implicit requirements or completion claims.

## Cleanup contract decisions

The lint cleanup preserves the candidate resource API and its pending acceptance status. It does not consolidate admission contexts, change asynchronous log-generation ownership, or approve transport ceilings. The following boundary changes are explicit:

- SDK lifecycle registration rejects a positive protocol version above `math.MaxInt32` by panicking before registration, rather than truncating its wire value. Nonpositive configured versions still select the current protocol default.
- Settings `GetIntSlice` returns `ErrSettingTypeMismatch` when a `uint64` element exceeds the platform's maximum `int`; it no longer wraps that element into a negative value.
- Internal catalog observation sizing rejects counts and individual fields that cannot fit the framing format's unsigned 16-bit lengths, even if a caller supplies wider custom limits. Rejection occurs before frame allocation. The normal resource-domain limits are unchanged.
- Fake-terminal cleanup and failed real-terminal construction attempt every owned descriptor close and return joined failures. An accepted real terminal still closes both descriptors and returns the first failure. `FindFreeTCPPort` reports failure to close its temporary listener instead of claiming that the selected port was released.
- Stream completion recognizes wrapped `io.EOF`. Invalid internal RPC dispatch types return classified errors rather than unchecked assertion panics; this does not relax wire or domain admission.

The lint cleanup moved `command.ProviderImpl`'s method to `command.Provider`. The later action cutover removed the standalone command capability entirely. Use [connection- or plugin-scoped actions](resource-v2-api.md#action-scopes-lanes-events-and-cancellation) for provider work without a resource type. Both network provider interfaces remain exported with their existing method sets.

Metric enum adapters retain their existing integer-to-`int32` conversion: unknown values within the wire range survive, and wider integers truncate. Cleanup does not claim that metadata validation rejects unknown enum values. Successful absence remains distinct from an empty health result; disabled telemetry still returns `(nil, nil)`.
