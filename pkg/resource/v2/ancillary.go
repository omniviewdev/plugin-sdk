package resourcev2

import (
	"context"
	"errors"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// ConnectionBrowser supplies connection UI workflows independently of finite
// resource operations. It does not imply ConnectionLifecycle or automatically
// start clients. Lists and watch events describe inventory, not selected access.
//
// Calls and watches may run concurrently; synchronize shared state. Honor request
// cancellation and make watch sends cancellation-aware. The caller owns the
// watch channel: send snapshots and return, never close it. Do not mutate returned
// or sent containers while the receiver consumes them. Nil slices are empty
// inventories, not discovery failures; return an error for failed discovery.
// Public error fields must be safe for display; raw diagnostics belong in
// ResourceOperationError.Err. Remote callers must negotiate optional features
// rather than infer support from a transport client's static method set.
type ConnectionBrowser interface {
	ListConnections(context.Context) ([]types.Connection, error)
	UpdateConnection(context.Context, types.Connection) (types.Connection, error)
	DeleteConnection(context.Context, string) error
	WatchConnections(context.Context, chan<- []types.Connection) error
}

// ScopeValuesProvider optionally discovers values for a named query dimension
// on an explicit route. Discovery does not authorize or constrain acquisition;
// catalogs and request admission remain authoritative. Namespaces are one
// Kubernetes dimension, never a universal requirement.
//
// A nil slice is an empty discovery result, not a wildcard or failure. Calls may
// overlap other provider work: honor cancellation, synchronize shared state, and
// return stable result containers. Errors follow Provider's public-safe contract.
type ScopeValuesProvider interface {
	ScopeValues(context.Context, AccessRoute, string) ([]string, error)
}

// ScopeValuesWatcher optionally tells the host that the values of a scope
// dimension changed on an explicit route, so it reads ScopeValues again. It is an
// invalidation signal, never a second copy of the list: ScopeValues stays the one
// source of truth, with its admission and its limits, so a watcher is also a
// ScopeValuesProvider.
//
// WatchScopeValues blocks until ctx ends or the watch cannot continue. It returns
// ctx's error on cancellation; a nil return before that ends the watch, and the
// host may open it again. changed belongs to the caller: it never blocks, any
// goroutine may call it, and once the watch has ended it does nothing. Calls
// coalesce: the host is told at least once after the last call, not once per
// call, and a slow host never delays the provider. Call changed once the watch is
// live, and again after each change, once ScopeValues returns the new values. The
// host reads on every signal, so the first call is its read after the
// subscription and a change that lands in between is not lost; a missing call
// leaves a stale list, an extra one costs a read.
//
// Return UNSUPPORTED for a dimension the provider cannot watch, as ScopeValues
// does. When the SDK serves the watch to a host, a panic in it ends the watch with
// INTERNAL and not the plugin process. Release native watches before returning.
// Calls may overlap, one per host subscription: synchronize shared state. Errors
// follow Provider's public-safe contract. Remote callers must negotiate
// FeatureScopeValuesWatch rather than infer support from a transport client's
// static method set.
type ScopeValuesWatcher interface {
	ScopeValuesProvider
	WatchScopeValues(ctx context.Context, route AccessRoute, dimension string, changed func()) error
}

// PresentationProvider supplies optional grouping and display metadata for an
// explicit route and type. It does not advertise finite resource capabilities
// or replace the canonical catalog. Empty groups may be returned as a nil slice;
// failure to acquire metadata must be an error, not fabricated empty success.
// Calls may run concurrently. Honor cancellation and return stable, independently
// owned containers; errors follow Provider's public-safe contract.
type PresentationProvider interface {
	GetResourceGroups(context.Context, AccessRoute) ([]ResourceGroup, error)
	GetResourceDefinition(context.Context, AccessRoute, string) (ResourceDefinition, error)
}

// SchemaResolver resolves one explicitly selected representation or auxiliary
// resource schema. It never enumerates schema bindings or selects a default
// representation. Absence of this optional interface means unsupported enrichment.
// Calls may run concurrently; honor cancellation and return stable, independently
// owned bindings. Schema resolution does not grant resource or document access.
type SchemaResolver interface {
	ResolveSchema(context.Context, SchemaRequest) (SchemaBinding, error)
}

// SchemaDocumentProvider resolves an explicit schema-document reference without
// implicit external loading or normalization by the SDK. The returned document
// must retain the exact requested reference. Return acquisition errors rather
// than a zero document; public error text must not disclose private source URLs
// or diagnostics. Calls may run concurrently; honor cancellation and return
// independently owned, stable document containers.
// This provider-only lookup is not a public document grant. Public consumers
// independently admit a target-qualified SchemaDocumentRequest.
type SchemaDocumentProvider interface {
	GetSchemaDocument(context.Context, AccessRoute, SchemaDocumentReference) (SchemaDocument, error)
}

// RelationshipProvider declares optional relationships. The host's extractor
// reads the declarations; the provider does not resolve links.
//
// A nil descriptor slice is an empty result, not an acquisition failure.
// Calls may overlap: honor cancellation and synchronize shared state. Errors
// follow Provider's public-safe contract.
type RelationshipProvider interface {
	GetRelationships(context.Context, AccessRoute, string) ([]RelationshipDescriptor, error)
}

// HealthProvider optionally derives health from the supplied resource body and
// fetches bounded native resource events. Neither method implies Getter support,
// network connection health, or advisory watch continuity.
//
// GetHealth may return nil, nil when no health value is available. A nil event
// slice is empty; acquisition failures must return errors. A positive event limit
// bounds returned count; zero does not remove the SDK's finite event ceiling.
// Calls may run concurrently: honor cancellation, synchronize shared state, and
// do not mutate borrowed body containers. Return stable results and public-safe
// errors as described by Provider.
type HealthProvider interface {
	GetHealth(context.Context, GetRequest, Value) (*ResourceHealth, error)
	GetResourceEvents(context.Context, GetRequest, uint32) ([]ResourceEvent, error)
}

// ActionCatalog lists optional actions of the scope its arguments name: an explicit
// route and resource type give the instance and type actions of that type, a route
// and an empty type the connection actions of that route, and an empty route and
// an empty type the actions of the plugin itself. A type needs a route.
// Connection declarations require no catalog pin; the route can belong to
// another plugin. Descriptors do not implement execution: Actioner or
// StreamingActioner and admission are independently required. Admission is the
// exact catalog capability for an instance or type action, the route's catalog
// revision for a local connection action, the host's binding for a delegated
// action, and the advertised descriptor alone for a plugin action. A nil slice
// means action metadata is unknown; a nonnil empty slice advertises no actions.
// Return an error for failed discovery. Calls may run concurrently; honor
// cancellation, return stable containers, and keep error text public-safe.
type ActionCatalog interface {
	GetActions(context.Context, AccessRoute, string) ([]sdkaction.Descriptor, error)
}

// StreamingActioner supplies independently optional action execution with native
// readiness. The framework owns the event channel and completion; producers send
// events and return, never close the channel. Emit exactly one ready event after
// native establishment, then optional progress and affected-resource receipt
// events, then exactly one terminal event (complete, error, cancelled or
// unknown) and return. Only progress and a terminal event may follow a receipt
// watermark. The transport sends receipts only to callers that announce
// FeatureActionReceipts. If the producer returns without a terminal event, the
// transport uses the return and context to choose an outcome:
// complete for a nil return, cancelled when the host cancelled the action,
// error with TIMEOUT at the descriptor's deadline, and the classified error for any
// other return while its context is live. Establishment failure returns an error
// without ready; success without ready is invalid. The accepted catalog revision
// admits the action until its ready event has been sent: a catalog that changes later
// ends neither the action nor its events.
//
// Honor cancellation for establishment, event sends, and teardown: the context
// ends when the host cancels the action, at the descriptor's deadline, and when
// the call or its generation ends. It also ends when the host reads the terminal
// event: the host's client leaves there, which ends the call. A producer that
// still has work to do after it sent the terminal event, such as releasing a
// native watch, must not run it on that context but on one derived with
// context.WithoutCancel. Calls may run concurrently; synchronize shared state and
// do not mutate request or event containers while the framework consumes them.
// Return public-safe errors. A streaming implementation does not require
// Actioner, but still requires exact action admission. Remote callers negotiate
// FeatureStreamingActions; a transport client's static Go method set alone is not
// evidence of support.
type StreamingActioner interface {
	StreamAction(context.Context, ActionRequest, chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation]) error
}

// ActionCanceller cancels the action a plugin runs under an OperationID, on either
// lane. It is implemented by the SDK's transport client and answered by the SDK's
// server for every provider, which implements nothing: a streaming action ends
// with a cancelled event, a finite action with a CANCELLED error. found is false
// when no action is running under the ID, either because it has not registered yet
// or because it has returned and its outcome is on its way; that is no error. A
// plugin that does not state FeatureActionCancellation does not serve it.
type ActionCanceller interface {
	CancelAction(ctx context.Context, operationID string) (found bool, err error)
}

// ActionStopRequested reports whether the context of an action, or one derived from it, ended because the host asked
// to stop the action with CancelAction. It is false while the context is live and for every other end: the deadline,
// a host that went away, a connection that closed, or a host that stops an action by ending the call. Work that must
// outlive a lost host can go on there, on a context of its own (context.WithoutCancel, which loses this answer).
func ActionStopRequested(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), actionoutcome.ErrStopRequested)
}
