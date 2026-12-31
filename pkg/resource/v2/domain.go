package resourcev2

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

// ScopeEntry is one literal identity dimension, not a query constraint.
// Empty Value is meaningful only when the declared dimension permits it.
type ScopeEntry struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
}

// ResourceAddress identifies an object independently of the connection used to
// access it. Type and ID are opaque; callers must not parse native syntax from
// them. Authority is host-issued, not a provider's native authority hint.
type ResourceAddress struct {
	Provider  string `json:"provider"`
	Authority string `json:"authority"`
	Type      string `json:"type"`
	// Scope contains each declared identity dimension exactly once. Order does
	// not affect identity; no entries means the type has no identity dimensions.
	Scope []ScopeEntry `json:"scope"`
	ID    string       `json:"id"`
}

// AccessRoute selects a configured connection, not an identity or permission.
// Connection must be explicit; an empty route never selects a default client.
type AccessRoute struct {
	Connection string `json:"connection"`
}

// ResourceReference adds an optional native incarnation observation to identity.
// A nil Incarnation makes no claim about object recreation; it is not a source
// revision or an access route.
type ResourceReference struct {
	Address     ResourceAddress `json:"address"`
	Incarnation *string         `json:"incarnation,omitempty"`
}

// Part names one part of a resource that has no address of its own, such as a
// container of a pod or a condition of a node. Kind and Name are opaque text:
// the SDK never splits, normalizes or case-folds them, and the plugin that owns
// the resource decides what they mean. The one rule the SDK holds them to is
// the one of ValidateSubject: not empty, valid UTF-8 and at most MaxPartTextBytes.
type Part struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Subject names the thing a caller points at: a resource, reached through one
// route, and optionally one Part of it, or the connection itself and no
// resource. Only the address of the Reference is identity (see AddressKey).
// Route says how the resource is reached, as it does for any access route. A nil
// Reference makes the subject connection-wide: it names what Route selects, such
// as the CPU of a whole cluster, has no address and so no AddressKey, and carries
// no Part (see IsConnectionWide). Part narrows what is meant, and a nil Part
// means the whole resource. A nil Reference and a nil Part are omitted from JSON.
// ValidateSubject checks a Subject whole, including the bound of the opaque text
// of its Part. Subject defines no JSON methods, so a type that embeds it keeps
// its own members in the same JSON object, and its Route and Reference keep the
// checks of their own JSON decoding.
type Subject struct {
	Route     AccessRoute        `json:"route"`
	Reference *ResourceReference `json:"reference,omitempty"`
	Part      *Part              `json:"part,omitempty"`
}

// ScopeMatch chooses unrestricted matching or an explicit finite selection for
// one dimension. A zero value is invalid, not an implicit wildcard.
type ScopeMatch string

const (
	// ScopeAny selects every value of one declared query dimension.
	ScopeAny ScopeMatch = "any"
	// ScopeOneOf selects exactly Values; an empty selection matches nothing.
	ScopeOneOf ScopeMatch = "oneOf"
)

// ScopeConstraint selects values within one declared query dimension.
type ScopeConstraint struct {
	Dimension string     `json:"dimension"`
	Match     ScopeMatch `json:"match"`
	// Values must be nil for any and nonnil for oneOf. A nonnil empty selection
	// matches nothing; it must never be widened to any.
	Values *[]string `json:"values,omitempty"`
}

// QueryScope intersects constraints across dimensions. Each declared query
// dimension must appear exactly once, including unrestricted dimensions.
// Nil or empty scope therefore applies only to a type with no query dimensions;
// it does not mean all dimensions. Constraint and selection order is immaterial.
// JSON requires a nonnull array; Go nil scopes serialize as an empty array.
type QueryScope []ScopeConstraint

// Value preserves scalar intent rather than reducing every number to float64.
// Kind is null, bool, string, int64, uint64, double, timestamp, list, or map; the
// zero Value is invalid. Only the selected payload may be populated. Int and Uint
// use canonical decimal strings within their respective 64-bit ranges. Double
// must be finite and preserves negative zero. Timestamp uses UTC RFC3339 with
// nanosecond precision. A selected nil List or Map is an empty container, not null.
// Nested containers remain mutable: copy them before retaining borrowed input
// or sharing values with code that may mutate them.
type Value struct {
	Kind      string           `json:"kind"`
	Bool      bool             `json:"-"`
	String    string           `json:"-"`
	Int       string           `json:"-"`
	Uint      string           `json:"-"`
	Double    float64          `json:"-"`
	Timestamp string           `json:"-"`
	List      []Value          `json:"-"`
	Map       map[string]Value `json:"-"`
}

// Schema dialect identifiers. SDK validation requires only a non-empty dialect;
// the host schema catalog decides which dialects it normalizes.
const (
	DialectJSONSchema202012  = "https://json-schema.org/draft/2020-12/schema"
	DialectJSONSchemaDraft07 = "http://json-schema.org/draft-07/schema#"
	DialectOpenAPI30         = "openapi-3.0"
)

// SchemaBinding distinguishes known absence from failed schema acquisition.
// Available schemas require a revision, dialect, and exactly one inline Document
// or DocumentRef. Absent schemas have no document binding. Unavailable schemas
// cannot carry inline documents and must not be reported as absent.
// Revisions are opaque equality observations, never object identity.
type SchemaBinding struct {
	State    string  `json:"state"`
	Revision *string `json:"revision,omitempty"`
	Dialect  string  `json:"dialect,omitempty"`
	// Root is a local RFC6901 URI-fragment pointer; empty selects the whole
	// document. Resolving it never implies external document acquisition.
	Root        string                   `json:"root,omitempty"`
	DocumentRef *SchemaDocumentReference `json:"documentRef,omitempty"`
	Document    json.RawMessage          `json:"document,omitempty"`
	// UnavailableReason is an optional reviewed ErrorCode, not native diagnostic
	// text, and is valid only in the unavailable state.
	UnavailableReason *string `json:"unavailableReason,omitempty"`
}

// SchemaDocumentReference names one exact bounded document held for a demanded target.
type SchemaDocumentReference struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
}

// SchemaDocument is a bounded raw schema shared by reference across bindings.
// Document is not normalized; its mutable bytes must remain stable during use.
type SchemaDocument struct {
	Reference SchemaDocumentReference `json:"reference"`
	Dialect   string                  `json:"dialect"`
	Document  json.RawMessage         `json:"document"`
}

// Representation identifies one body format. Revision tracks that format's
// contract independently of schema observations, records, and catalogs.
type Representation struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
}

// Dimension declares a required identity or query coordinate. AllowEmpty permits
// the literal empty string; it does not permit omitting the coordinate.
//
// SelectsID marks the query dimension whose values are the native IDs of the
// type's records: a oneOf of one value on it names the record whose address ID is
// that value. A source whose scope names one record this way is a point read (see
// PointReadAddress). Only a query dimension declares it, never an identity one, at
// most one per type, and every identity dimension of the type is then also a query
// dimension, so that the scope carries the whole address. A plugin that declares it
// filters the dimension in Enumerate and Source like any other, and serves Get. A
// plugin sends it only to a host that announced FeaturePointReads.
type Dimension struct {
	Name       string `json:"name"`
	AllowEmpty bool   `json:"allowEmpty"`
	SelectsID  bool   `json:"selectsId,omitempty"`
}

// Operation names independently admitted capabilities, not required methods.
// Advertising one operation never implies support for another.
type Operation string

const (
	// OperationEnumerate advertises scoped native enumeration, not final host query membership.
	OperationEnumerate Operation = "enumerate"
	// OperationGet advertises acquisition of one exact canonical reference.
	OperationGet Operation = "get"
	// OperationNativeQuery advertises provider-native query execution.
	OperationNativeQuery Operation = "nativeQuery"
	// OperationCreate admits only the create mutation verb.
	OperationCreate Operation = "create"
	// OperationMutationUpdate admits only the update mutation verb.
	OperationMutationUpdate Operation = "mutationUpdate"
	// OperationDelete admits only the delete mutation verb.
	OperationDelete Operation = "delete"
	// OperationAction advertises action dispatch; action descriptors define available actions.
	OperationAction Operation = "action"
	// OperationSourceUpdates advertises a source session that follows changes after its snapshot.
	OperationSourceUpdates Operation = "sourceUpdates"
)

// Capability advertises one operation over an explicit query scope. Supporting
// create, update, or delete requires its own declaration even with one Mutator.
type Capability struct {
	Operation Operation  `json:"operation"`
	Scope     QueryScope `json:"scope"`
	// Guarantee declares source update continuity; finite operations leave it empty.
	Guarantee string `json:"guarantee,omitempty"`
	// DryRun says the provider answers a dry run of this create or update on this
	// scope: a MutationRequest with DryRun set returns the record the write would
	// store and writes nothing. Only OperationCreate and OperationMutationUpdate
	// declare it, and a catalog that declares it needs the plugin to state
	// FeatureMutationDryRun. A plugin sends it only to a host that announced that
	// trait, so a host built before it never receives a field its strict admission
	// would refuse. A capability without it is never sent a dry run.
	DryRun bool `budget:"free-when-absent" json:"dryRun,omitempty"`
	// Patch says the provider takes a field patch for this update on this scope: a
	// MutationRequest with Patch set changes the places it names, all or none. Only
	// OperationMutationUpdate declares it, a catalog that declares it needs the plugin
	// to state FeatureMutationPatch, and a provider that declares it implements
	// PatchMutator. Declared beside DryRun on one capability, it also says a dry run
	// of a patch is answered, by MutateDryRun. A capability without it is never sent
	// a patch.
	Patch bool `budget:"free-when-absent" json:"patch,omitempty"`
}

// NativeQueryDescriptor declares one provider-native language and its object input.
// It does not grant query capability or change source-page semantics.
type NativeQueryDescriptor struct {
	Language    string           `json:"language"`
	Description string           `json:"description,omitempty"`
	InputSchema sdkaction.Schema `json:"inputSchema"`
}

// ResourceType declares identity, query space, formats, and independent support.
// Query-only dimensions cannot be inferred from an object's identity scope.
type ResourceType struct {
	Type        string `json:"type"`
	DisplayName string `json:"displayName"`
	// Description optionally explains the resource type to human or model consumers.
	// It is descriptive metadata, not a capability or execution instruction.
	Description        string           `json:"description,omitempty"`
	IdentityDimensions []Dimension      `json:"identityDimensions"`
	QueryDimensions    []Dimension      `json:"queryDimensions"`
	Representations    []Representation `json:"representations"`
	// DefaultRepresentation is optional catalog selection metadata, not an
	// implicit provider default. When set it must name a declared representation.
	DefaultRepresentation string `json:"defaultRepresentation,omitempty"`
	// ModelRepresentation optionally selects a provider projection for model consumers.
	// It never changes DefaultRepresentation or grants operation capability.
	ModelRepresentation string                  `json:"modelRepresentation,omitempty"`
	NativeQueries       []NativeQueryDescriptor `json:"nativeQueries,omitempty"`
	Capabilities        []Capability            `json:"capabilities"`
	NativeAuthorityHint *NativeAuthorityHint    `json:"nativeAuthorityHint,omitempty"`
	AcquireOnConnect    bool                    `json:"acquireOnConnect"`
	// Facts declares the derived facts observations of this type may carry
	// (SourceObservation.Derived): entity, part and link facts in one namespace.
	// Like Description it is descriptive metadata, not a source contract.
	Facts []FactField `json:"facts,omitempty"`
	// Links declares the DerivedLink relations observations of this type may
	// carry, such as LinkRelationOwns or LinkRelationMemberOf. Each is a
	// relationship of the vocabulary: see RelationshipType.
	Links []string `json:"links,omitempty"`
	// Environment optionally declares fingerprints of the target behind this
	// type, as evidence for history and correlation. It is never authority. A
	// plugin sends it only to a host that announced FeatureEnvironmentIdentity.
	Environment []EnvironmentIdentity `json:"environment,omitempty"`
	// History optionally declares what a host that keeps resource history may
	// record of this type: whether it is sensitive and which label values to
	// withhold. Nil declares nothing, which is safe: see HistoryPolicy. A plugin
	// sends it only to a host that announced FeatureHistoryDeclarations.
	History *HistoryPolicy `json:"history,omitempty"`
	// AgentValues optionally declares whether AI agents may read the values of
	// this type, whatever History records of them. Empty says nothing: see
	// HiddenFromAgents. A plugin sends it only to a host that announced
	// FeatureAgentValues.
	AgentValues AgentValues `budget:"free-when-absent" json:"agentValues,omitempty"`
	// Keys declares the keys the records of this type carry: where each value is in
	// the body and what kind of value it is (package link). A host joins a resource
	// to the resources of other plugins that hold or refer to the same value, so a
	// plugin never names another plugin. A plugin sends it only to a host that
	// announced FeatureLinkKeys.
	Keys []link.KeyField `json:"keys,omitempty"`
	// DeletesContents is true for a type that is a container of separate things that people put there, which deleting one
	// deletes with it: a namespace, a custom resource definition with its objects, a database. It is not for parts an
	// object made itself, such as the pods of a deployment, nor for a type whose delete is refused while it is full. A
	// host asks a person to type a word before such a delete. False means only that nothing was declared, never that a
	// delete is safe. It is descriptive: it grants no capability and changes no delete. A plugin sends it only to a host
	// that announced FeatureDeletesContents.
	DeletesContents bool `budget:"free-when-absent" json:"deletesContents,omitempty"`
	// Plural is what more than one of the type is called, as a person reads it: "Network Policies", "Endpoints". A host
	// uses it where it counts objects of the type. It is at most [MaxPluralBytes] bytes of one line with no control or
	// format character and no space at either end. Empty says nothing: a host then words the count by its own rule. A
	// plugin sends it only to a host that announced FeatureTypePlural.
	Plural string `broken:"dropped" budget:"free-when-absent" json:"plural,omitempty"`
	// Writes is what a create says before anybody presses. The SDK fills it in from the registration. A plugin sends
	// it only to a host that announced FeatureWrites.
	Writes []WriteDeclaration `budget:"free-when-absent" json:"writes,omitempty"`
	// ShortNames are the names a person types for the type, such as "po" for pods: at most 8, each
	// 1 to 16 lowercase letters or digits, none twice. A search matches them as it matches the display
	// name. A plugin sends them only to a host that announced FeatureSearchMetadata.
	ShortNames []string `budget:"free-when-absent" json:"shortNames,omitempty"`
	// Categories are the groups the type belongs to, such as "all": at most 8 keywords (see
	// action.ValidateKeywords). A plugin sends them only to a host that announced FeatureSearchMetadata.
	Categories []string `budget:"free-when-absent" json:"categories,omitempty"`
	// Keywords are other words that find the type: at most 8 keywords (see action.ValidateKeywords). A
	// plugin sends them only to a host that announced FeatureSearchMetadata.
	Keywords []string `budget:"free-when-absent" json:"keywords,omitempty"`
	// Presentation optionally declares how a host draws this type's list and detail
	// from data: column hints, the status word and its roles, the conditions, the
	// paths the server owns, a grouping word and whether an unscoped list makes
	// sense. It is descriptive data like Facts and Keys: it grants no capability
	// and a host runs none of the plugin's code for it. A plugin sends it only to a
	// host that announced FeatureTypePresentation. It is not FeaturePresentation or
	// PresentationProvider, which serve the column definitions of the earlier
	// interface.
	Presentation *TypePresentation `budget:"free-when-absent" json:"presentation,omitempty"`
}

// CatalogRequest observes support through one explicit access route. Refresh
// requests eligible native discovery; ordinary observation performs no native
// discovery or schema acquisition and never starts a connection.
type CatalogRequest struct {
	Route   AccessRoute `json:"route"`
	Refresh bool        `json:"refresh"`
}

// NativeAuthorityHint is nonauthoritative provider metadata. Only the host may
// issue AuthorityID or decide sharing. Equal hints never establish permission.
type NativeAuthorityHint struct {
	Scheme string `json:"scheme"`
	// ID names the native system, such as a cluster by an ID that it keeps itself. It is the same in the next process
	// of the plugin and changes only with the system: a host compares it, and takes another ID of the same Scheme on a
	// connection for another system. Leave the hint out where nothing native says one; never make one up for a process.
	ID         string `json:"id"`
	Continuity string `json:"continuity"`
}

const (
	// ContinuityConnectionLocal makes no identity continuity claim across connections.
	ContinuityConnectionLocal = "connectionLocal"
	// ContinuityStableNative claims native identity continuity; the host still assigns authority.
	ContinuityStableNative = "stableNative"
)

// EnvironmentIdentity is one fingerprint of the real-world target behind a
// route: a fact about the target itself that stays equal while the target is the
// same, whatever connection, profile, credential or process observes it. A type
// declares one or more, because what a caller may read varies with its
// permissions. Two declarations refer to the same environment when they share a
// strong fingerprint (see SameEnvironment).
//
// A fingerprint is evidence for history and correlation only. It is never an
// address component, authority, grant or permission, and equal fingerprints
// never permit sharing a body, cache, grant or projection between routes, or
// grant access to history.
//
// A provider derives it from a fact about the target itself: a Kubernetes
// cluster's kube-system namespace UID or the public key of its root CA, an AWS
// account and region, or a database server's system identifier. It must never
// come from a local path, a profile or connection name, an endpoint URL, or a
// credential. A provider that cannot establish a fact omits it instead of
// guessing.
//
// Scheme names the kind of fact and carries its version, for example
// "kubernetes.namespace-uid.v1". A provider that changes what ID means issues a
// new scheme so histories never merge across meanings. The host partitions
// fingerprints by plugin, so Scheme need only be unique within one provider.
type EnvironmentIdentity struct {
	Scheme string `json:"scheme"`
	ID     string `json:"id"`
	// Strength is EnvironmentStrong or EnvironmentWeak.
	Strength string `json:"strength"`
	// Exclusive declares that one environment has exactly one value of this
	// scheme at a time, so two declarations that carry different values of it are
	// different environments even when they share another strong fingerprint. It
	// is valid only on a strong fingerprint.
	Exclusive bool `json:"exclusive,omitempty"`
}

const (
	// EnvironmentStrong marks a fingerprint that identifies its environment. A
	// provider emits it only when the value is unique to one environment in
	// practice and stable for that environment's life.
	EnvironmentStrong = "strong"
	// EnvironmentWeak marks a correlation hint that unrelated environments may
	// share, or that comes from local configuration. It never identifies.
	EnvironmentWeak = "weak"
)

const (
	// These bound a declaration that every type of a route repeats and that
	// durable stores use as part of a key.
	MaxEnvironmentSchemeBytes = 128
	MaxEnvironmentIDBytes     = 512
	MaxEnvironmentIdentities  = 16
)

// Catalog describes support observed through the requested route. Revision is
// an opaque observation used for admission, not an authorization credential.
// Failed or denied discovery is an error, not an empty complete catalog.
type Catalog struct {
	Provider string         `json:"provider"`
	Types    []ResourceType `json:"types"`
	Revision string         `json:"revision"`
	Coverage Coverage       `json:"coverage"`
	// KeyKinds declares the kinds of key this provider adds to the core kinds of
	// package link, under its own name. A provider cannot declare a kind sensitive.
	// A plugin sends it only to a host that announced FeatureLinkKeys.
	KeyKinds []link.KindSpec `json:"keyKinds,omitempty"`
	// ConnectionKeys declares the keys that identify what the connection this
	// catalog is for reaches: its cluster, its account. A plugin sends it only to a
	// host that announced FeatureLinkKeys.
	ConnectionKeys []link.ConnectionKey `json:"connectionKeys,omitempty"`
	// Unread names the types that the provider could not read, as selectors of package typeselect. Whether a type is
	// there has three answers: in Types it is, also when a selector matches it; else, matched by Unread, it is not
	// known; else it is not. It does not change Coverage: a catalog is complete but for what Unread names.
	//
	// There are at most MaxCatalogUnread selectors of at most 256 bytes without control or format characters, sorted and
	// none twice; a provider with more states "*". ValidateAuthoredCatalog holds an author's tests to that. A live
	// catalog is not refused for this member, unless a selector is not valid UTF-8, as no text of a catalog may be: the
	// SDK sorts it and drops repeats as it sends it, and states "*" for a list it cannot repair; a host that is sent such
	// a list reads "*" and counts it in Dropped.
	//
	// Unread is part of what a catalog says, so a change of it changes Revision. The SDK's Controller binds it into the
	// revision it gives; a provider of its own writes its revision and has this duty itself. A plugin sends the member
	// only to a host that announced FeatureCatalogUnread.
	Unread []string `budget:"free-when-absent" json:"unread,omitempty"`
	// Dropped counts the declarations that a host dropped while it read this catalog, because they broke a rule, by
	// the member that held them. A decoder sets it; a plugin never does, and it is never encoded. See
	// [DroppedDeclarations].
	Dropped DroppedDeclarations `json:"-"`
}

// DroppedDeclarations counts, by member, what a host dropped from a catalog it read instead of refusing the catalog.
// A host keeps the catalog and the type that held the declaration, reads the declaration as absent, and can report
// the count. The zero value says nothing was dropped.
type DroppedDeclarations struct {
	// Presentation is the number of types whose ResourceType.Presentation broke a rule and was dropped. The rules
	// are those of [TypePresentation.Validate], which an author is held to strictly (see [ValidateAuthoredCatalog]).
	Presentation int
	// Plural is the number of types whose ResourceType.Plural broke a rule and was dropped.
	Plural int
	// Unread is 1 when Catalog.Unread broke a rule and was read as "*".
	Unread int
}

// MaxCatalogUnread is the most selectors that Catalog.Unread holds.
const MaxCatalogUnread = 64

// ReadTarget binds a scoped acquisition to an explicit route and host authority.
// Representation must already be resolved from catalog metadata; empty is invalid.
// Scope selects query dimensions, not merely the dimensions present in identity.
type ReadTarget struct {
	Route          AccessRoute `json:"route"`
	Provider       string      `json:"provider"`
	Authority      string      `json:"authority"`
	Type           string      `json:"type"`
	Scope          QueryScope  `json:"scope"`
	Representation string      `json:"representation"`
}

// GetRequest selects one reference through a route, with an explicit body format.
// Request containers are borrowed for the call; retaining or mutating them
// requires an independent copy.
type GetRequest struct {
	Route          AccessRoute       `json:"route"`
	Reference      ResourceReference `json:"reference"`
	Representation string            `json:"representation"`
}

// EnumerateRequest asks for one finite source page, not a subscription or a
// host-planned query result. A valid empty oneOf must return an empty page.
type EnumerateRequest struct {
	Target   ReadTarget `json:"target"`
	PageSize uint32     `json:"pageSize"`
	// Cursor is nil for an initial acquisition. A nonnil source token is opaque
	// and must not be reused after the target or source generation changes.
	Cursor *string `json:"cursor,omitempty"`
}

// NativeQueryRequest passes an explicitly named native query language and typed
// query value. Native query interpretation never broadens the admitted Target.
// Cursor has the same source-local lifetime as EnumerateRequest.Cursor.
type NativeQueryRequest struct {
	Target   ReadTarget `json:"target"`
	Language string     `json:"language"`
	Query    Value      `json:"query"`
	PageSize uint32     `json:"pageSize"`
	Cursor   *string    `json:"cursor,omitempty"`
}

// Coverage states known acquisition limitations, not operation success alone.
// Complete forbids Paths and Reason. Partial and unknown require a public-safe
// Reason; preserve any reported path limitations rather than claiming completeness.
// Each Paths entry is an RFC6901 JSON pointer into the record body that starts
// with "/" and names a LIMITED subtree; empty Paths on partial or unknown
// coverage means the limitation is not localized.
type Coverage struct {
	Kind   string   `json:"kind"`
	Paths  []string `json:"paths"`
	Reason string   `json:"reason,omitempty"`
}

// Count distinguishes unknown cardinality from an observed zero. Unknown requires
// nil Value; exact and estimate require a canonical unsigned 64-bit decimal string.
// A page's record count does not by itself establish total source cardinality.
type Count struct {
	Kind  string  `json:"kind"`
	Value *string `json:"value,omitempty"`
}

// Record carries one map-root body with explicit identity, representation, and
// coverage provenance. Return independently owned mutable containers; do not
// reuse backing maps, slices, or schema bytes while a caller may consume them.
type Record struct {
	Reference      ResourceReference `json:"reference"`
	Body           Value             `json:"body"`
	Representation Representation    `json:"representation"`
	Coverage       Coverage          `json:"coverage"`
	// SourceRevision optionally observes native content state. Nil makes no
	// revision claim; a token is opaque and is neither identity nor incarnation.
	SourceRevision *string `json:"sourceRevision,omitempty"`
	// Derived carries facts the provider derived from the native object while
	// it built this record (see FactExtractor). A source observation built from
	// the record carries them. Nil means none.
	Derived *DerivedFacts `json:"derived,omitempty"`
}

// SourcePage is a bounded acquisition page, never a final host query page.
// Empty Records alone does not establish complete coverage or a zero total.
// Providers must preserve explicit coverage and consistency even for empty pages.
type SourcePage struct {
	Records []Record `json:"records"`
	// NextCursor is nil when no continuation is offered. Nonempty tokens retain
	// native source semantics, not portable host-query or continuity semantics.
	NextCursor *string  `json:"nextCursor,omitempty"`
	Count      Count    `json:"count"`
	Coverage   Coverage `json:"coverage"`
	// Consistency is bestEffort or pointInTime. Neither establishes an atomic
	// transition from this finite page to advisory updates.
	Consistency    string  `json:"consistency"`
	SourceRevision *string `json:"sourceRevision,omitempty"`
}

// MutationRequest selects create, update, or delete. Catalog admission maps
// update to OperationMutationUpdate.
// Its mutable input is borrowed for the call, not transferred to the provider.
type MutationRequest struct {
	Route     AccessRoute       `json:"route"`
	Reference ResourceReference `json:"reference"`
	Operation string            `json:"operation"`
	// Input is the whole object of a create or update. An update that carries a Patch
	// carries no Input: it is the zero Value, and a request has one of the two, never both.
	Input Value `json:"input,omitzero"`
	// ExpectedRevision optionally carries a native optimistic-write observation;
	// nil requests no such precondition. It is not a catalog admission pin.
	ExpectedRevision *string `json:"expectedRevision,omitempty"`
	// DryRun asks for the record the write would store, and writes nothing: the
	// answer is that Record, with no receipt. Only create and update take it. A
	// plugin on an SDK from before the field ignores it and performs the write, so
	// the SDK sends it only to a plugin that states FeatureMutationDryRun, and
	// admission refuses it, before the provider is called, for a capability that
	// does not declare Capability.DryRun.
	DryRun bool `budget:"free-when-absent" json:"dryRun,omitempty"`
	// Patch changes the places it names in the stored object, all or none, instead of
	// replacing the whole object: at most MaxPatchChanges changes, update only, and
	// never beside an Input. A plugin on an SDK from before the field refuses it, or
	// reads an update with no Input as a write of nothing, so the SDK sends it only
	// to a plugin that states FeatureMutationPatch, and admission refuses it, before
	// the provider is called, for a capability that does not declare Capability.Patch.
	// It is delivered to PatchMutator.MutatePatch and never to Mutate; with DryRun it
	// is delivered to MutateDryRun, for a capability that declares both. See FieldChange.
	Patch []FieldChange `budget:"free-when-absent" json:"patch,omitzero"`
}

// TypeActionTarget selects a resource type without inventing an object identity.
// Authority is host-issued; Scope selects declared query dimensions.
type TypeActionTarget struct {
	Provider  string     `json:"provider"`
	Authority string     `json:"authority"`
	Type      string     `json:"type"`
	Scope     QueryScope `json:"scope"`
}

// ActionRequest invokes an independently declared named operation on one of four
// targets, which Scope tells apart: an instance action names a Reference, a type
// action a TypeTarget, a connection action only its Route, and a plugin action
// neither a target nor a route. Input preserves canonical Value scalar kinds and
// remains borrowed for the call.
type ActionRequest struct {
	// Route is the explicit connection of an instance, type or connection action.
	// A plugin action has no connection: its Route is empty.
	Route AccessRoute `json:"route"`
	// Reference names the object of an instance action; it is zero for the others.
	Reference ResourceReference `json:"reference"`
	// TypeTarget names the type of a type action; it is nil for the others.
	TypeTarget *TypeActionTarget `json:"typeTarget,omitempty"`
	Action     string            `json:"action"`
	Input      Value             `json:"input"`
	// ExpectedDescriptor retains an advertised action observation across transport.
	// Nil supplies no expectation; replacement metadata requires rediscovery.
	ExpectedDescriptor *sdkaction.Descriptor `json:"expectedDescriptor,omitempty"`
	// OperationID names this run for ActionCanceller: empty, or 1 to 64 of
	// [A-Za-z0-9._-]. A host sets it, to its own task ID, for an action it runs as an
	// operation of a plugin that states FeatureActionCancellation. It is empty for
	// calls the host does not track and for a plugin without the trait, which
	// refuses it. The SDK server registers the run under it, on either lane;
	// a provider implements nothing for it.
	OperationID string `json:"operationId,omitempty"`
	// ExpectedRevision is the Revision of the preview that a person saw. The plugin writes
	// nothing and answers CONFLICT when the object is no longer at it. A host sets it only
	// for a plugin that states FeatureActionRevision. Nil pins nothing.
	ExpectedRevision *string `budget:"free-when-absent" json:"expectedRevision,omitempty"`
	// Chosen are the objects a person chose for an action that accepts them, each with its incarnation, on the
	// connection Route names: 1 to MaxChosen of them, and exactly one where the action takes one. A planner is given
	// them; no other call carries them.
	Chosen []ResourceReference `budget:"free-when-absent" json:"chosen,omitempty"`
	// DelegationToken is the host's grant to use the owner's connection for this call. It
	// is required at dispatch, not discovery, for a connection action with a
	// ConnectionOwner. Only the host sets it, after consent. Route then selects the
	// owner's connection. The SDK server binds the borrowed client to the operation
	// context and clears this field before calling the provider. Handlers use
	// hostconnections.FromContext(ctx). The grant has no JSON member.
	DelegationToken DelegationToken `json:"-"`
}

// Delegated reports whether a host request carries a token. It returns false in
// provider code, where only the bound client, not the grant, is available.
func (r ActionRequest) Delegated() bool { return len(r.DelegationToken) != 0 }

// MaxDelegationTokenBytes bounds a delegation token. The host's tokens are 32 bytes; a
// plugin treats one as opaque.
const MaxDelegationTokenBytes = 64

// DelegationToken is the opaque grant of a delegated connection action. It is a bearer
// credential for one call: no formatting, encoding or log of it shows its bytes.
type DelegationToken []byte

const redactedDelegationToken = "[delegation token]"

// String hides the token.
func (DelegationToken) String() string { return redactedDelegationToken }

// GoString hides the token from %#v.
func (DelegationToken) GoString() string { return redactedDelegationToken }

// Format hides the token from every fmt verb, including %x and %v.
func (DelegationToken) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redactedDelegationToken)) }

// LogValue hides the token from structured logs.
func (DelegationToken) LogValue() slog.Value { return slog.StringValue(redactedDelegationToken) }

// MarshalJSON hides the token from JSON.
func (DelegationToken) MarshalJSON() ([]byte, error) { return json.Marshal(redactedDelegationToken) }

// MarshalText hides the token from text encodings.
func (DelegationToken) MarshalText() ([]byte, error) { return []byte(redactedDelegationToken), nil }

// Scope is the scope the request targets: type when it carries a TypeTarget,
// instance when it carries a Reference, connection when it carries neither and
// names a route, and plugin when it carries none of the three. A descriptor
// admits a request only when its Scope is this one. A request that carries both
// targets reports type, and ValidateActionRequest refuses it.
func (r ActionRequest) Scope() sdkaction.Scope {
	switch {
	case r.TypeTarget != nil:
		return sdkaction.ScopeType
	case !zeroReference(r.Reference):
		return sdkaction.ScopeInstance
	case r.Route.Connection != "":
		return sdkaction.ScopeConnection
	default:
		return sdkaction.ScopePlugin
	}
}

// zeroReference reports whether r names no object, as the Reference of an action
// that is not an instance action does.
func zeroReference(r ResourceReference) bool {
	a := r.Address
	return a.Provider == "" && a.Authority == "" && a.Type == "" && a.ID == "" && len(a.Scope) == 0 &&
		r.Incarnation == nil
}

// Provider requires only connection-qualified catalog discovery. Finite
// operations and connection lifecycle are independent optional interfaces.
// Calls may overlap, including across connections. Implementations must observe
// caller cancellation and synchronize shared native state. Request containers
// are borrowed read-only for each call; copy before retaining them. Result
// containers must remain stable for caller use, not be recycled across calls.
// On error, callers discard the accompanying result. Zero-value catalogs, pages,
// records, and Values are not substitutes for a successful empty result.
type Provider interface {
	Catalog(context.Context, CatalogRequest) (Catalog, error)
}

// ImmutableCatalogProvider lets the transport confirm a previous response
// without encoding it again. ImmutableCatalog performs the same live checks
// as Catalog and returns the same result, by pointer. A successful result
// and all its nested storage must remain immutable for its entire lifetime.
// Return a new pointer for any change, even when Revision stays the same.
// The transport still calls the provider on every read. Refresh uses Catalog.
type ImmutableCatalogProvider interface {
	Provider
	ImmutableCatalog(context.Context, CatalogRequest) (*Catalog, error)
}

// Getter supplies point reads only; it does not imply enumeration or live updates.
// Get must return the requested identity and admitted representation or an error.
type Getter interface {
	Get(context.Context, GetRequest) (Record, error)
}

// Enumerator supplies finite, bounded source acquisition when the scoped catalog
// declares enumeration. Return discovery failures as errors, not complete emptiness.
type Enumerator interface {
	Enumerate(context.Context, EnumerateRequest) (SourcePage, error)
}

// NativeQuerier is independent of Enumerator. Native query support still requires
// a matching scoped catalog capability and explicit representation provenance.
type NativeQuerier interface {
	NativeQuery(context.Context, NativeQueryRequest) (SourcePage, error)
}

// Mutator is optional. Each supported verb still needs its own scope-qualified
// catalog capability; implementing this interface does not imply CRUD support.
type Mutator interface {
	Mutate(context.Context, MutationRequest) (Record, error)
}

// DryRunMutator answers a dry run of a create or update: the Record the write would
// store, with nothing written. It is optional, beside Mutator, and a dry run is
// delivered to it and to nothing else: the SDK never calls Mutate with a request that
// has DryRun set, so no provider has to remember a branch in its ordinary write.
// A capability may declare Capability.DryRun only for a provider that implements it.
type DryRunMutator interface {
	MutateDryRun(context.Context, MutationRequest) (Record, error)
}

// PatchMutator applies a field patch to an update: it changes the places the patch
// names in the stored object, all or none, and returns the Record the write stored.
// It is optional, beside Mutator, and a patch is delivered to it and to nothing else:
// the SDK never calls Mutate with a request that has Patch set, so no provider has to
// remember a branch in its whole-object update. A capability may declare
// Capability.Patch only for a provider that implements it. A provider that declares a
// dry run of a patch (Capability.DryRun and Capability.Patch together) answers it in
// MutateDryRun.
type PatchMutator interface {
	MutatePatch(context.Context, MutationRequest) (Record, error)
}

// Actioner supplies finite named actions. An interface implementation alone does
// not advertise action capability or establish permission to invoke an action.
type Actioner interface {
	Action(context.Context, ActionRequest) (Value, error)
}

// ActionPreviewer answers a dry run of a finite action: what running it would change,
// said without changing it. It is optional and independent of Actioner, and it is the
// only way a dry run reaches a provider: the SDK never calls Action for one, so a
// plugin that does not honour a dry run cannot be made to write by one. A request names
// the action as a run does, and PreviewAction is called only for an action whose
// descriptor declares sdkaction.PreviewDryRun, under the same admission as a run.
//
// An implementation changes nothing, not even to take a lock another run would wait
// for, and is declared only when the backend honours a dry run: a backend that ignores
// one would perform the change. It returns what stops the run as Blockers of the
// Preview, not as an error, and an error only when it cannot say. Calls may run
// concurrently; honor cancellation and keep error text public-safe, as for Actioner.
type ActionPreviewer interface {
	PreviewAction(context.Context, ActionRequest) (sdkaction.Preview, error)
}

// ActionPlanner plans the actions that accept chosen objects. A provider that states FeatureActionPlan implements it,
// as Controller does.
type ActionPlanner interface {
	PlanAction(context.Context, ActionRequest) (ActionPlan, error)
}

// ConnectionLifecycle is independent of finite operations and best-effort
// updates. Strong source continuity remains owned by the P05 SourceSession.
// Configured profiles and started native clients are distinct: discovery and
// GetConnection do not implicitly start clients. Implementations must honor caller
// cancellation and own the mutable configuration returned to callers independently.
// CheckConnection may probe native health; readiness inspection is separate.
type ConnectionLifecycle interface {
	LoadConnections(context.Context) ([]types.Connection, error)
	GetConnection(context.Context, string) (types.Connection, error)
	StartConnection(context.Context, string) (types.ConnectionStatus, error)
	StopConnection(context.Context, string) (types.Connection, error)
	CheckConnection(context.Context, string) (types.ConnectionStatus, error)
}

// ConnectionReadinessProvider reports only registered native lifecycle state.
// It never creates a client, probes network health or acquires a resource lease.
type ConnectionReadinessProvider interface {
	GetConnectionStatus(context.Context, string) (types.ConnectionStatus, error)
}

// Closer releases provider-owned lifetime state. Callers must not assume closing
// an individual request closes the provider or its accepted sessions.
type Closer interface{ Close() error }

// Session holds diagnostic and route context. RequesterID is never a grant.
// Connection may be nil when no profile is selected. Values and PluginConfig are
// borrowed references, not immutable snapshots or SDK-enforced synchronization.
type Session struct {
	Connection   *types.Connection
	PluginConfig pkgsettings.Provider
	RequestID    string
	RequesterID  string
	PluginID     string
	Values       map[string]any
}
type sessionKey struct{}

// WithSession stores diagnostic context without cloning mutable session members.
// Callers must keep shared members stable or synchronize their access.
func WithSession(ctx context.Context, session Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, session)
}

// SessionFromContext returns the stored session and whether one exists. Its
// pointer, map, and provider members retain the ownership passed to WithSession.
func SessionFromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	return s, ok
}

// TimestampValue constructs an exact timestamp without floating-point seconds.
func TimestampValue(t time.Time) Value {
	return Value{Kind: valueKindTimestamp, Timestamp: t.UTC().Format(time.RFC3339Nano)}
}
