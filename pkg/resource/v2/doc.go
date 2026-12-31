// Package resourcev2 defines the handwritten, provider-neutral resource API.
// This API is an implementation candidate awaiting public-contract review, not
// an approved contract. Plugin-author guides start at docs/README.md in the SDK
// repository. docs/resource-v2-api.md is the API reference; advanced ownership
// and admission rules live in docs/resource-v2-contracts.md.
//
// # Provider construction
//
// Provider requires only Catalog. Getter, Enumerator, NativeQuerier, Mutator,
// Actioner, connection lifecycle, and ancillary traits are independently optional.
// Method presence does not advertise support: the catalog qualifies each operation
// by type and scope. Create, mutation update, and delete have separate capabilities;
// OperationSourceUpdates declares source-session continuity. AcquireOnConnect
// retains explicit provider policy for supported consumers, not universal eager
// inventory. Controller is optional; it owns one native-client registry and leases.
// The executable examples show catalog-only and get-only composition, controller
// startup/stop, and generation issuance without Controller.
//
// # Identity and admission
//
// A connection is an explicit access route, not resource identity. Only the host
// issues authority; NativeAuthorityHint and Session labels are not grants.
// Callers pin the exact catalog observation used for admission. A matching
// provider/route-qualified pin takes precedence over the default pin, even when
// stale; duplicates fail closed. Pins never authorize work or refresh themselves.
// Custom providers own their source generation and use NewCatalogBindingEpoch
// and BindCatalogRevision; CatalogBindingEpoch is an integration accessor, not
// permission to parse opaque tokens.
//
// ResourceType.Environment optionally declares fingerprints of the target
// itself, each strong or weak, that outlive connection stops, profile edits and
// restarts. NewDurableReference derives a DurableReference from them for
// history and correlation, and SameEnvironment decides when two declarations
// name one environment. They never replace authority, which stays the only
// identity used for authorization, and equal values never permit sharing or
// grant access. A plugin sends them only to a host that announced
// FeatureEnvironmentIdentity.
//
// ResourceType.History and FactField.Track optionally declare what a host that
// keeps resource history may record, so the user never has to maintain a list of
// what is safe: HistoryPolicy marks a type sensitive (its labels and facts are
// never recorded) and lists the label keys whose values are withheld, and Track
// says whether a fact is kept as every change, as its latest value or not at all.
// HistoryPolicy.LabelDisposition and ResourceType.FactTracking give every host the
// same answer, and a plugin that declares nothing gets safe defaults. A plugin
// sends them only to a host that announced FeatureHistoryDeclarations.
//
// ResourceType.AgentValues optionally declares whether AI agents may read the
// values of the type, apart from what history records: hidden, readable, or
// nothing said, when HistoryPolicy.Sensitive decides.
// ResourceType.HiddenFromAgents is the rule every host applies. A plugin sends it
// only to a host that announced FeatureAgentValues.
//
// ResourceType.Presentation optionally declares how a host draws a list and a
// detail of the type from data: column hints, the status word and its roles, the
// conditions, the paths the server owns, a grouping word and whether an unscoped
// list makes sense. It grants no capability. A plugin sends it only to a host that
// announced FeatureTypePresentation (its StatusConditions, the status word from a
// named condition, only to one that also announced FeatureStatusConditions); it is
// not FeaturePresentation, which serves
// the column definitions of the earlier interface.
//
// CatalogRequest observes installed support by default. Refresh explicitly asks
// for eligible discovery; schema acquisition is never catalog readiness work.
// Representation contains only body-format ID and revision for finite and source
// records. SchemaResolver optionally resolves one exact SchemaRequest target.
// Public SchemaDocumentRequest qualifies an exact reference with its target;
// SchemaDocumentProvider remains the trusted held-reference lookup.
// Initial source admission keeps the exact accepted observation. Ongoing fences
// retain the original native epoch and selected operational contract, not global
// catalog revisions, unrelated support, or presentation/schema observations.
//
// # Lifetimes and ownership
//
// Controller owns configured connections and active native generations. Start
// does not follow from discovery or a utility call. WithConnection supplies an
// owned configured-profile snapshot under an active lease; WithClient supplies
// the registered native client. Retirement cancels leased work, waits for it to
// finish, then destroys that client. Callbacks must honor cancellation and must
// not synchronously retire their own leased generation. Independent requests
// can invoke callbacks concurrently; shared native clients require synchronization.
// Do not mutate request/result containers concurrently with SDK use or retain
// callback containers for later mutation. Watch targets and connection snapshots
// have independent ownership; native opaque handles do not become copyable.
//
// Every connection start is bounded by an acquisition deadline: CreateClient and
// OnStart share one budget that begins when CreateClient is called. The budget is
// 60 seconds unless the provider registers ConnectionAcquisitionTimeoutSetting, in
// which case users choose 1-300 whole seconds, applied to the next start; a
// provider whose starts legitimately take longer sets Default on that setting
// before registering it. The bound exists to stop a start hanging forever, not to
// hurry it: interactive credential helpers (SSO, OIDC browser logins, MFA prompts)
// routinely take tens of seconds. When it passes, the start fails with TIMEOUT,
// the pending slot is freed, waiters are released and a later start can succeed. A
// canceled start is released the same way once its callbacks have had a moment to
// return, except one that is still retiring the client of before (AcceptedTarget):
// it is released when that client has ended. The deadline ends when acquisition succeeds; it is never the lifetime of
// the client or its generation context. See Lifecycle for the guarantee when
// CreateClient ignores its context.
// Providers resolve ConnectionAcquisitionTimeout themselves only for other
// acquisition work such as catalog refresh, applying it with context.WithTimeout
// to that work, not the retained client's generation context.
// Earlier caller cancellation/deadlines still win.
// This policy does not schedule requests or know any provider's protocol.
//
// # Public connection facts
//
// Config.ConnectionMetadata optionally observes public server facts with an
// already-started client. Use namespaced keys such as "example.server_version".
// Return success observations with UTC timestamps, unavailable observations with
// safe errors, and explicit removals. Omitted keys retain their previous state.
// Never publish credentials, raw native errors, connection configuration, resource
// inventory, or derived summaries. Sanitize endpoint userinfo, queries, and fragments.
// The SDK detaches values, validates the complete atomic update, and owns revisions,
// freshness, generation fences, and bounded snapshot streams. Get never acquires;
// Refresh never connects. Discovery invalidations must use
// Controller.InvalidateConnectionMetadata rather than independently publish cache
// observations. Concurrent refreshes share work, while invalidations coalesce one
// follow-up pass. Stop cancels acquisition and revokes publication before teardown.
// Consumers negotiate FeatureConnectionMetadata, subscribe before fetching, compare
// revisions numerically within a provider registration, and treat transport loss
// as unknown rather than current proof. Metadata does not grant authorization.
//
// # Scope value changes
//
// ScopeValuesProvider lists the values of a scope dimension once. A
// ScopeValuesWatcher also says when they change: it calls the changed callback it
// is given once its watch is live and after each change, never sends values, and
// the host reads ScopeValues again. Calls coalesce and never block the provider.
// Consumers negotiate FeatureScopeValuesWatch. A plugin states a trait outside the
// list SDK v0.26.0 validates only to a host that announced it, because a host built
// on that release or an earlier one refuses a trait list it does not know, and then
// does not start the plugin.
//
// # Honest results
//
// SourcePage is a finite acquisition page, not a final host query page. Unknown
// counts, partial coverage, unavailable schemas, and source consistency remain
// explicit. Empty oneOf matches nothing, not any scope. Cursors are opaque
// source continuations. Advisory updates provide neither replay continuity nor
// an atomic snapshot/watch handoff. ResourceOperationError public text must be
// safe to expose; raw diagnostics belong in Err and host redaction remains final.
// Generated messages, adapters, and wire validation belong to transport, not
// provider construction. Wire ceilings are safety bounds, not planner budgets or
// promises of history, search, schema normalization, or strong live continuity.
package resourcev2
