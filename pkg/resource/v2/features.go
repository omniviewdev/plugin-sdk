package resourcev2

import (
	"context"
	"slices"
)

// Feature reports availability of an ancillary transport trait, not support for
// a finite operation. Finite support always comes from the qualified catalog.
type Feature string

const (
	// FeatureConnections enables explicit connection lifecycle operations.
	FeatureConnections Feature = "connections"
	// FeatureConnectionReadiness enables nonblocking registered-state inspection.
	FeatureConnectionReadiness Feature = "connectionReadiness"
	// FeatureConnectionBrowser enables native configured-profile discovery.
	FeatureConnectionBrowser Feature = "connectionBrowser"
	// FeatureConnectionOverlay enables replacement of the desired in-memory profile overlay.
	FeatureConnectionOverlay Feature = "connectionOverlay"
	// FeatureScopeValues enables discovery of values for declared scope dimensions.
	FeatureScopeValues Feature = "scopeValues"
	// FeatureScopeValuesWatch enables change signals for the values of a scope dimension.
	FeatureScopeValuesWatch Feature = "scopeValuesWatch"
	// FeaturePresentation enables resource presentation metadata.
	FeaturePresentation Feature = "presentation"
	// FeatureSchemaResolver enables targeted schema resolution.
	FeatureSchemaResolver Feature = "schemaResolver"
	// FeatureSchemaDocuments enables acquisition of shared schema documents.
	FeatureSchemaDocuments Feature = "schemaDocuments"
	// FeatureRelationships announces that the provider declares relationships
	// (GetRelationships). The name is kept for hosts that already read it. A
	// provider no longer resolves links: a host that sent the removed
	// resolveRelationships operation gets UNSUPPORTED.
	FeatureRelationships Feature = "relationships"
	// FeatureHealth enables explicit native health acquisition, not lifecycle readiness.
	FeatureHealth Feature = "health"
	// FeatureActionCatalog enables discovery of available action descriptors.
	FeatureActionCatalog Feature = "actionCatalog"
	// FeatureStreamingActions enables ready-gated action event streams.
	FeatureStreamingActions Feature = "streamingActions"
	// FeatureConnectionMetadata enables public connection facts and refresh.
	FeatureConnectionMetadata Feature = "connectionMetadata"
	// FeatureSourceSessions enables phased source snapshot/update sessions.
	FeatureSourceSessions Feature = "sourceSessions"
	// FeatureDerivedFacts is announced by a host that reads derived facts:
	// ResourceType.Facts and Links, Record.Derived and SourceObservation.Derived.
	// A plugin sends them only on calls that announce it, so a host that predates
	// them never receives fields its strict admission would refuse.
	FeatureDerivedFacts Feature = "derivedFacts"
	// FeatureEnvironmentIdentity is announced by a host that reads environment
	// fingerprints: ResourceType.Environment. A plugin sends them only on calls
	// that announce it, so a host that predates them never receives a field its
	// strict admission would refuse. A host built on an SDK that has them announces
	// it with every call, and a plugin built on one that does not ignores the
	// announcement.
	FeatureEnvironmentIdentity Feature = "environmentIdentity"
	// FeatureHistoryDeclarations is announced by a host that reads history
	// declarations: ResourceType.History and FactField.Track. A plugin sends them
	// only on calls that announce it, so a host that predates them never receives
	// a field its strict admission would refuse, and a host that announces
	// FeatureDerivedFacts alone still receives the facts without their tracking.
	// A host built on an SDK that has them announces it with every call, and a
	// plugin built on one that does not ignores the announcement.
	FeatureHistoryDeclarations Feature = "historyDeclarations"
	// FeatureActionCancellation is stated by a plugin whose SDK serves CancelAction,
	// honours ActionRequest.OperationID and the deadline of an action descriptor, and
	// sends a terminal event after ready. A host that reads action events announces it
	// with every call, and a plugin states it only to a host that announced it, so a
	// host that predates it, which refuses a trait it does not know and does not start
	// the plugin, is never told. A host offers Cancel on an action, and sends an
	// operation ID, only to a plugin that states it.
	FeatureActionCancellation Feature = "actionCancellation"
	// FeaturePreparedActions states that the resource transport verifies both
	// advertised membership and exact scoped admission for pinned actions.
	// A host may skip client discovery only after its peer states this trait.
	FeaturePreparedActions Feature = "preparedActions"
	// FeatureActionReceipts enables affected-resource evidence on action streams.
	// A plugin states it and sends affected events only to a host that announces it.
	// It does not guarantee that a provider reports evidence for any given action.
	FeatureActionReceipts Feature = "actionReceipts"
	// FeatureActivityRun is announced by a host that keeps ActivityPresentation.Run. A plugin sends the
	// member only to a host that announced it: with the call for an action, and once when the host binds the
	// activity reporter. Any other host is sent the rest of the presentation.
	// The host announces it itself, where it takes the run out of what it records: plugin.Client.Announce
	// and activity.RunKeeper. The SDK announces it for no host, and drops a run that comes unasked.
	FeatureActivityRun Feature = "activityRun"
	// FeatureActionPreview is stated by a plugin whose SDK answers a dry run: a request
	// with dry_run set goes to the provider's PreviewAction, never to its Action, and is
	// answered with a Preview. A host that reads previews announces it with every call,
	// and a plugin states it only to a host that announced it, so a host that predates it,
	// which refuses a trait it does not know and does not start the plugin, is never told.
	// A host sends dry_run, and offers a preview, only to a plugin that states it, and only
	// for an action whose descriptor declares preview dryRun: the trait says the plugin can
	// answer a dry run, and the descriptor says which actions it answers for.
	FeatureActionPreview Feature = "actionPreview"
	// FeatureActionRevision is stated by a plugin whose writes can be pinned to the
	// revision of their preview. A host that reads preview revisions announces it with
	// every call: a plugin states it, and puts revision in a preview, only for such a
	// host, since an older one refuses a member it does not know. A host sends
	// ExpectedRevision only to a plugin that states it, which writes nothing and answers
	// CONFLICT when the object is no longer at that revision, checked atomically with the
	// write. A provider of a Controller declares it with Registration.PinsRevision.
	FeatureActionRevision Feature = "actionRevision"
	// FeatureActionAccess is stated by a plugin whose SDK answers the provider arm of
	// availability: whether the person's own credential allows an action. A host that
	// reads the answers announces it with every call, and a plugin states it only to a
	// host that announced it, so a host that predates it is never told. A host asks, with
	// the actionAccess ancillary operation, only a plugin that states it, and only about
	// actions whose descriptor declares Availability.Provider. A plugin that declares the
	// arm and does not implement ActionAccessor fails registration, and the trait is
	// withdrawn from one that lists it without implementing the interface.
	FeatureActionAccess Feature = "actionAccess"
	// FeatureLinkKeys is announced by a host that reads key declarations:
	// ResourceType.Keys, Catalog.KeyKinds, Catalog.ConnectionKeys and
	// HistoryPolicy.RecordListings. A plugin sends them only on calls that announce
	// it, so a host that predates them never receives a field its strict admission
	// would refuse. A host built on an SDK that has them announces it with every
	// call, and a plugin built on one that does not ignores the announcement. A
	// condition on a key (KeyField.When) came after the trait and travels under it,
	// so a host built on an SDK from before the condition refuses a catalog that
	// declares one: a plugin that declares conditions needs a host that reads them.
	FeatureLinkKeys Feature = "linkKeys"
	// FeatureCatalogUnread is announced by a host that reads Catalog.Unread. A plugin
	// sends the member only on calls that announce it, so a host that predates it never
	// receives a field its strict admission would refuse.
	FeatureCatalogUnread Feature = "catalogUnread"
	// FeatureConnectionKeys is announced by a host that reads the keys a connection
	// holds from its configuration: types.Connection.Keys. A plugin sends them only on
	// calls that announce it, whether the call carries a connection, a list of them or
	// the status of one, so a host that predates them never receives a member of a
	// connection that its strict decoder would refuse and loses none of its
	// connections. FeatureLinkKeys is not the same: a host that announces it reads the
	// declarations of a catalog and may still have no such member. A host built on an
	// SDK that has the member announces it with every call, and a plugin built on one
	// that does not ignores the announcement.
	FeatureConnectionKeys Feature = "connectionKeys"
	// FeatureConnectionSignIn is announced by a host that reads how a connection signs
	// in: types.Connection.SignIn. A plugin sends it only on calls that announce it, for
	// the reason that FeatureConnectionKeys gives.
	FeatureConnectionSignIn Feature = "connectionSignIn"
	// FeatureConnectionFormerIDs is announced by a host that reads former ids and
	// stated by a plugin, and a plugin sends neither trait nor member to a host that
	// did not announce it.
	//
	// State it only if every connection the plugin lists carries, in
	// types.Connection.FormerIDs, every id that this same connection ever had: a
	// host that trusts it applies no rule saved for another id, so one missed id
	// can turn a connection that a person blocked into an allowed one. If an id
	// cannot be listed (there are more than types.MaxFormerIDs, or one is too
	// long), do not state the trait. A plugin whose ids never changed states it and
	// lists none.
	FeatureConnectionFormerIDs Feature = "connectionFormerIds"
	// FeatureConnectionTarget is announced by a host that reads what a connection
	// reaches: types.Connection.Target. A plugin sends it only on calls that announce
	// it, for the reason that FeatureConnectionKeys gives. A plugin states nothing
	// for it: a connection with no Target says that it is not known.
	// It asks the host not to go on by itself when the Target changed, so the host announces it with
	// plugin.Client.Announce. The SDK announces it for no host.
	FeatureConnectionTarget Feature = "connectionTarget"
	// FeatureConnectionUnpromptedSignIn is announced by a host that reads which
	// connections share a sign-in that asks nobody: types.Connection.UnpromptedSignIn.
	// A plugin sends it only on calls that announce it, for the reason that
	// FeatureConnectionKeys gives. A plugin states nothing for it. It lets the host
	// start connections by itself, so the host announces it with
	// plugin.Client.Announce. The SDK announces it for no host.
	FeatureConnectionUnpromptedSignIn Feature = "connectionUnpromptedSignIn"
	// FeaturePointReads is announced by a host that reads Dimension.SelectsID and
	// opens point reads (see ScopeForPointRead). A plugin sends the declaration only
	// on calls that announce it, so a host that predates it never receives a field its
	// strict admission would refuse and never builds a point scope. A plugin reads a
	// source opened without the announcement as a collection, whatever its scope, so
	// such a host keeps the enumeration it had. A host built on an SDK that has it
	// announces it with every call and source open. A plugin built on an SDK that does
	// not ignores the announcement and declares no dimension that selects an ID, so the
	// host keeps reading the collection that holds the record.
	FeaturePointReads Feature = "pointReads"
	// FeatureSearchMetadata is announced by a host that reads the words a search matches on a
	// resource type: ResourceType.ShortNames, Categories and Keywords. A plugin sends them only on
	// calls that announce it, so a host that predates them never receives a field its strict
	// admission would refuse. A host built on an SDK that has them announces it with every call. A
	// plugin built on an SDK that does not ignores the announcement and declares none. The keywords
	// of an action descriptor (action.Descriptor.Keywords) are not under it: a descriptor member
	// travels as it always has, so a plugin that declares them needs a host built on this SDK.
	FeatureSearchMetadata Feature = "searchMetadata"
	// FeatureDeletesContents is announced by a host that reads ResourceType.DeletesContents. A plugin sends it only on
	// calls that announce it, so a host that predates it never receives a field its strict admission would refuse.
	FeatureDeletesContents Feature = "deletesContents"
	// FeatureSessionProgress is announced by a host that reads how a port forward stands: the reconnecting
	// and reason of its session. A plugin sends them only on calls that announce it, so a host that predates
	// them never receives a field that it would refuse, and with it all sessions of the plugin.
	FeatureSessionProgress Feature = "sessionProgress"
	// FeatureTypePlural is announced by a host that reads ResourceType.Plural. A plugin sends it only on calls that
	// announce it, so a host that predates it never receives a field its strict admission would refuse.
	FeatureTypePlural Feature = "typePlural"
	// FeatureStreamWriteProof is announced by a host that reads the proof that nothing was written on the error event
	// of an action stream. A plugin sends it only on streams that announce it, so a host that predates it never
	// receives a field its strict admission would refuse.
	FeatureStreamWriteProof Feature = "streamWriteProof"
	// FeatureTypePresentation is announced by a host that reads type presentation:
	// ResourceType.Presentation, the column hints, status roles, conditions and
	// read-only paths of a type, as data. A plugin sends the block only on calls that
	// announce it, so a host that predates it never receives a field its strict
	// admission would refuse. A host built on an SDK that has it announces it with
	// every call, and a plugin built on one that does not ignores the announcement
	// and declares no block, so the host serves no schema list or detail of its types
	// from data. It is not FeaturePresentation, which serves the column definitions
	// of the earlier interface.
	FeatureTypePresentation Feature = "typePresentation"
	// FeatureStatusConditions is announced by a host that reads
	// TypePresentation.StatusConditions. A plugin sends the member only on calls that
	// announce it, so a host that reads type presentation from before the member never
	// receives a field its strict admission would refuse: it is sent the rest of the
	// block and takes the status word from StatusField. A plugin built on an SDK
	// without the member ignores the announcement and declares none.
	FeatureStatusConditions Feature = "statusConditions"
	// FeatureLeavingField is announced by a host that reads TypePresentation.LeavingField. A plugin sends the member
	// only on calls that announce it, so a host from before it is never sent a field its strict admission would refuse.
	FeatureLeavingField Feature = "leavingField"
	// FeatureWrites says that a plugin serves the arm write and ObserveRun, and that a host sends them and reads
	// ResourceType.Writes and types.ConnectionStatus.Place.
	FeatureWrites Feature = "writes"
	// FeatureConditionsWithoutStatus is announced by a host that reads
	// ConditionsHint.WithoutStatus. A plugin sends a hint that says it only on calls that
	// announce it: a host from before the field refuses the whole catalog that carries
	// it, so such a host is sent the block without the conditions.
	FeatureConditionsWithoutStatus Feature = "conditionsWithoutStatus"
	// FeatureActionFormHints is announced by a host that reads SchemaProperty.Title and Default and
	// action.Descriptor.FormState. A plugin sends them only on calls that announce it: a host from before
	// them refuses a catalog that carries one, so it is sent the actions without them.
	// It asks the host to show the defaults that a run fills in, so the host announces it with
	// plugin.Client.Announce. The SDK announces it for no host.
	FeatureActionFormHints Feature = "actionFormHints"
	// FeatureActionAgentOnly is announced by a host that reads action.Presentation.AgentOnly. A plugin sends it only on
	// calls that announce it: a host from before it refuses a catalog that carries one, so it is sent the action
	// without it, and offers it to people too.
	FeatureActionAgentOnly Feature = "actionAgentOnly"
	// FeatureActionReversedBy is announced by a host that reads action.Descriptor.ReversedBy. A plugin sends it only on
	// calls that announce it: a host from before it refuses a catalog that carries one, so it is sent the action
	// without it.
	FeatureActionReversedBy Feature = "actionReversedBy"
	// FeatureActionPlan is announced by a host that asks for the plan of an action that accepts chosen objects
	// (action.Descriptor.Accepts), shows it to a person and writes it. A plugin sends such an action only on calls that
	// announce it: a host from before it is not offered the action, and nothing runs it without a plan. It asks the host
	// to plan, so the host announces it with plugin.Client.Announce. The SDK announces it for no host.
	FeatureActionPlan Feature = "actionPlan"
	// FeatureActionFormPaths is announced by a host that reads SchemaProperty.Path and shows what stands at it in the
	// chosen objects. A plugin sends it only on calls that announce it: a host from before it refuses a catalog that
	// carries one, so it is sent the action without it. The SDK announces it for every host: one that only raised its
	// SDK and shows nothing there leaves the field as empty as before.
	FeatureActionFormPaths Feature = "actionFormPaths"
	// FeatureStartRefusal is announced by a host that reads why a port forward was refused its start: the code of a
	// networker.Reason beside the class of the error. A plugin sends it only on calls that announce it. A host from
	// before it is told the class alone, as it always was.
	FeatureStartRefusal Feature = "startRefusal"
	// FeatureConnectionWait is announced by a host that reads types.ConnectionStatus.WaitsFor. A plugin sends it only
	// on calls that announce it: a host from before it refuses a status that carries one, so it is sent the status
	// without it.
	FeatureConnectionWait Feature = "connectionWait"
	// FeatureConnectionClientID is announced by a host that reads types.ConnectionStatus.ClientID. A plugin sends it
	// only on calls that announce it: a host from before it refuses a status that carries one, so it is sent the
	// status without it.
	FeatureConnectionClientID Feature = "connectionClientId"
	// FeatureConnectionAccepted is announced by a host that keeps the name in NewReplaced with the question it asks a
	// person, and gives it to the start that follows their answer (WithAcceptedTarget). A plugin sends that name only on
	// calls that announce it: a host from before it is sent the plain RESET_REQUIRED. The SDK of a plugin states it by
	// itself, and a host sends an accepted name only to a plugin that states it: one from before it refuses the field.
	// It asks the host to hold the connection until a person answered, so the host announces it with
	// plugin.Client.Announce. The SDK announces it for no host.
	// A plugin with its own ConnectionLifecycle in place of the Controller states it too, and has to do what the
	// Controller does: a start that carries a name joins no client that was made without it.
	FeatureConnectionAccepted Feature = "connectionAccepted"
	// FeatureAgentValues is announced by a host that reads
	// ResourceType.AgentValues. A plugin sends the member only on calls that
	// announce it, so a host that predates it never receives a field its strict
	// admission would refuse; such a host may hide nothing by type. A plugin built
	// on an SDK without the member declares none. The SDK announces it for every host:
	// a host that forgot to would never learn that a type is to be hidden from agents.
	// A host that lets agents read applies ResourceType.HiddenFromAgents.
	FeatureAgentValues Feature = "agentValues"
	// FeatureMutationDryRun is stated by a plugin whose SDK reads MutationRequest.DryRun
	// and Capability.DryRun, and refuses a dry run, before its provider is called, for a
	// capability that does not declare it. A host that reads capabilities with the flag
	// announces it with every call, and a plugin states it, and sends the flag in its
	// catalog, only to a host that announced it, so a host that predates it, which refuses
	// a trait it does not know and does not start the plugin, is never told. A host sends
	// DryRun only to a plugin that states it and only for a create or update capability
	// that declares DryRun: a plugin on an SDK from before the field ignores an unknown
	// dry_run on the wire and performs the write, so the host never sends one to it. A
	// catalog that declares Capability.DryRun needs the plugin to state the trait, or the
	// catalog is refused.
	FeatureMutationDryRun Feature = "mutationDryRun"
	// FeatureMutationPatch is stated by a plugin whose SDK reads MutationRequest.Patch
	// and Capability.Patch, delivers a patch to PatchMutator and never to Mutate, and
	// refuses a patch, before its provider is called, for a capability that does not
	// declare it. A host that reads capabilities with the flag announces it with every
	// call, and a plugin states it, and sends the flag in its catalog, only to a host
	// that announced it, so a host that predates it is never told. A host sends Patch
	// only to a plugin that states it and only for an update capability that declares
	// Patch: a plugin on an SDK from before the field refuses an unknown patch field
	// on the wire, or reads an update with no input as a write of nothing, so the host
	// never sends one to it. A catalog that declares Capability.Patch needs the plugin
	// to state the trait, or the catalog is refused. A host that cannot send a patch
	// offers whole-object edits only.
	FeatureMutationPatch Feature = "mutationPatch"
)

// FeatureSet lists ancillary traits available on this provider or transport.
// Nil or empty Traits advertises none; duplicates and unknown traits are invalid.
// Callers must not mutate returned Traits concurrently with SDK use.
type FeatureSet struct {
	Traits []Feature `json:"traits"`
}

// Has tests only the advertised trait list. It does not authorize an operation
// or replace scope-qualified catalog admission.
func (f FeatureSet) Has(trait Feature) bool {
	return slices.Contains(f.Traits, trait)
}

// FeatureNegotiator is implemented by the transport client and configurable
// controllers. Hosts call it before optional lifecycle/stream startup. A remote
// client's Go method set is never evidence that its provider supports a trait.
type FeatureNegotiator interface {
	Features(context.Context) (FeatureSet, error)
}

// knownFeatures is every transport trait that this SDK announces or states: the one list that ValidateFeatures reads
// and that the contract index snapshots. The legacy best-effort name is not in it; it is accepted and grants nothing.
//
//nolint:gochecknoglobals // Read-only table.
var knownFeatures = []Feature{
	FeatureConnections,
	FeatureConnectionReadiness,
	FeatureConnectionBrowser,
	FeatureConnectionOverlay,
	FeatureScopeValues,
	FeatureScopeValuesWatch,
	FeaturePresentation,
	FeatureSchemaResolver,
	FeatureSchemaDocuments,
	FeatureRelationships,
	FeatureHealth,
	FeatureActionCatalog,
	FeatureStreamingActions,
	FeatureSourceSessions,
	FeatureDerivedFacts,
	FeatureEnvironmentIdentity,
	FeatureHistoryDeclarations,
	FeatureActionCancellation,
	FeaturePreparedActions,
	FeatureActionReceipts,
	FeatureActivityRun,
	FeatureActionPreview,
	FeatureActionRevision,
	FeatureActionAccess,
	FeatureLinkKeys,
	FeatureConnectionKeys,
	FeatureConnectionSignIn,
	FeatureConnectionFormerIDs,
	FeaturePointReads,
	FeatureSearchMetadata,
	FeatureTypePresentation,
	FeatureStatusConditions,
	FeatureAgentValues,
	FeatureMutationDryRun,
	FeatureMutationPatch,
	FeatureConnectionMetadata,
	FeatureCatalogUnread,
	FeatureConditionsWithoutStatus,
	FeatureActionFormHints,
	FeatureConnectionTarget,
	FeatureConnectionAccepted,
	FeatureConnectionUnpromptedSignIn,
	FeatureDeletesContents,
	FeatureSessionProgress,
	FeatureTypePlural,
	FeatureActionAgentOnly,
	FeatureActionReversedBy,
	FeatureActionFormPaths,
	FeatureActionPlan,
	FeatureStartRefusal,
	FeatureConnectionWait,
	FeatureStreamWriteProof,
	FeatureConnectionClientID,
	FeatureLeavingField,
	FeatureWrites,
}

// KnownFeatures returns every transport trait that this SDK announces or states, in the order of the table. Each call
// returns a new slice.
func KnownFeatures() []Feature { return slices.Clone(knownFeatures) }

// negotiatedFeatures are the traits that a host announces and a plugin states or sends only to a host that announced
// it, as the comment of each says: a host that predates one is never told, and a plugin on a newer SDK works without
// it. The traits of the first transport are not here: every host is told them. The contract index marks these, so a
// check can tell a feature that is lost from a plugin that cannot load.
//
//nolint:gochecknoglobals // Read-only table.
var negotiatedFeatures = []Feature{
	FeatureDerivedFacts,
	FeatureEnvironmentIdentity,
	FeatureHistoryDeclarations,
	FeatureActionCancellation,
	FeatureActionReceipts,
	FeatureActivityRun,
	FeatureActionPreview,
	FeatureActionRevision,
	FeatureActionAccess,
	FeatureLinkKeys,
	FeatureConnectionKeys,
	FeatureConnectionSignIn,
	FeatureConnectionFormerIDs,
	FeaturePointReads,
	FeatureSearchMetadata,
	FeatureTypePresentation,
	FeatureStatusConditions,
	FeatureAgentValues,
	FeatureMutationDryRun,
	FeatureMutationPatch,
	FeatureCatalogUnread,
	FeatureConditionsWithoutStatus,
	FeatureActionFormHints,
	FeatureConnectionTarget,
	FeatureConnectionAccepted,
	FeatureConnectionUnpromptedSignIn,
	FeatureDeletesContents,
	FeatureSessionProgress,
	FeatureTypePlural,
	FeatureActionAgentOnly,
	FeatureActionReversedBy,
	FeatureActionFormPaths,
	FeatureActionPlan,
	FeatureStartRefusal,
	FeatureConnectionWait,
	FeatureStreamWriteProof,
	FeatureConnectionClientID,
	FeatureLeavingField,
	FeatureWrites,
}

// NegotiatedFeatures returns the traits that are announced before they are stated, in the order of the table. Each
// call returns a new slice.
func NegotiatedFeatures() []Feature { return slices.Clone(negotiatedFeatures) }

// ValidateFeatures rejects duplicate, conflicting, or unknown trait names.
// Unknown traits return UNSUPPORTED; malformed declarations return INVALID_REQUEST.
func ValidateFeatures(f FeatureSet) error {
	seen := make(map[Feature]bool, len(f.Traits))
	for _, feature := range f.Traits {
		if seen[feature] {
			return NewError("INVALID_REQUEST", "duplicate ancillary feature")
		}
		seen[feature] = true
		if !slices.Contains(knownFeatures, feature) {
			return NewError("UNSUPPORTED", "unknown ancillary feature")
		}
	}
	return nil
}

// DetectFeatures derives real optional interfaces unless a configurable provider
// explicitly reports which of its transport traits are installed. A declared
// SchemaResolver, ScopeValuesWatch, ActionPreview, ActionPlan (ActionPlanner), MutationDryRun (DryRunMutator) or
// MutationPatch (PatchMutator) trait whose interface the provider does not implement is withdrawn, and the provider's
// own trait list is never rewritten.
func DetectFeatures(ctx context.Context, p Provider) (FeatureSet, error) {
	if explicit, ok := p.(FeatureNegotiator); ok {
		f, err := explicit.Features(ctx)
		if err != nil {
			return FeatureSet{}, err
		}
		if err := ValidateFeatures(f); err != nil {
			return f, admissionRejected(ctx, "detect_features", err)
		}
		if _, installed := p.(SchemaResolver); !installed {
			f = withoutTrait(f, FeatureSchemaResolver)
		}
		if _, installed := p.(ScopeValuesWatcher); !installed {
			f = withoutTrait(f, FeatureScopeValuesWatch)
		}
		if _, installed := p.(ActionPreviewer); !installed {
			f = withoutTrait(f, FeatureActionPreview)
			f = withoutTrait(f, FeatureActionRevision)
		}
		if _, installed := p.(ActionAccessor); !installed {
			f = withoutTrait(f, FeatureActionAccess)
		}
		if _, installed := p.(DryRunMutator); !installed {
			f = withoutTrait(f, FeatureMutationDryRun)
		}
		if _, installed := p.(PatchMutator); !installed {
			f = withoutTrait(f, FeatureMutationPatch)
		}
		if _, installed := p.(ActionPlanner); !installed {
			f = withoutTrait(f, FeatureActionPlan)
		}
		return f, nil
	}
	f := FeatureSet{Traits: []Feature{}}
	if _, ok := p.(ConnectionLifecycle); ok {
		f.Traits = append(f.Traits, FeatureConnections)
	}
	if _, ok := p.(ConnectionReadinessProvider); ok {
		f.Traits = append(f.Traits, FeatureConnectionReadiness)
	}
	if _, ok := p.(ConnectionBrowser); ok {
		f.Traits = append(f.Traits, FeatureConnectionBrowser)
	}
	if _, ok := p.(ConnectionOverlayProvider); ok {
		f.Traits = append(f.Traits, FeatureConnectionOverlay)
	}
	if _, ok := p.(ScopeValuesProvider); ok {
		f.Traits = append(f.Traits, FeatureScopeValues)
	}
	if _, ok := p.(ScopeValuesWatcher); ok {
		f.Traits = append(f.Traits, FeatureScopeValuesWatch)
	}
	if _, ok := p.(PresentationProvider); ok {
		f.Traits = append(f.Traits, FeaturePresentation)
	}
	if _, ok := p.(SchemaResolver); ok {
		f.Traits = append(f.Traits, FeatureSchemaResolver)
	}
	if _, ok := p.(SchemaDocumentProvider); ok {
		f.Traits = append(f.Traits, FeatureSchemaDocuments)
	}
	if _, ok := p.(RelationshipProvider); ok {
		f.Traits = append(f.Traits, FeatureRelationships)
	}
	if _, ok := p.(HealthProvider); ok {
		f.Traits = append(f.Traits, FeatureHealth)
	}
	if _, ok := p.(ActionCatalog); ok {
		f.Traits = append(f.Traits, FeatureActionCatalog)
	}
	if _, ok := p.(StreamingActioner); ok {
		f.Traits = append(f.Traits, FeatureStreamingActions)
	}
	if _, ok := p.(SourceProvider); ok {
		f.Traits = append(f.Traits, FeatureSourceSessions)
	}
	if _, ok := p.(ConnectionMetadataProvider); ok {
		f.Traits = append(f.Traits, FeatureConnectionMetadata)
	}
	if _, ok := p.(ActionAccessor); ok {
		f.Traits = append(f.Traits, FeatureActionAccess)
	}
	if _, ok := p.(DryRunMutator); ok {
		f.Traits = append(f.Traits, FeatureMutationDryRun)
	}
	if _, ok := p.(PatchMutator); ok {
		f.Traits = append(f.Traits, FeatureMutationPatch)
	}
	return f, nil
}

// withoutTrait returns f without trait, on a copy of the trait list.
func withoutTrait(f FeatureSet, trait Feature) FeatureSet {
	if f.Has(trait) {
		f.Traits = slices.DeleteFunc(slices.Clone(f.Traits), func(t Feature) bool { return t == trait })
	}
	return f
}
