package resourcev2

import (
	"context"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Config composes the optional Controller around required route-qualified Catalog
// discovery. A nil Lifecycle disables managed connections; operation callbacks
// then receive a nil client. Nil operation callbacks leave that operation absent,
// regardless of Controller's Go method set.
//
// NewController shallow-copies Registrations, not their nested scopes or Lifecycle.
// Keep these construction inputs immutable afterward. Callbacks can run
// concurrently, including Catalog and ResolveRegistration for the same route.
// Synchronize captured mutable state and return independently owned results.
// Public error text must be safe for users; keep native diagnostics in
// ResourceOperationError.Err, not its title, message, or suggestions.
type Config[ClientT any] struct {
	// Catalog receives the explicit route. Dynamic providers can use
	// Controller.WithClient inside this handler to discover native types.
	Catalog       func(context.Context, CatalogRequest) (Catalog, error)
	Registrations []Registration[ClientT]
	Lifecycle     *Lifecycle[ClientT]
	// RelatedReads binds fixed owner operations to an already-started client.
	// Nil installs no extension service. Construction copies these declarations.
	RelatedReads []RelatedReadRegistration[ClientT]
	// ConnectionMetadata observes public server facts using an already-started
	// leased client. It must honor cancellation and never return secrets.
	ConnectionMetadata func(context.Context, types.Connection, *ClientT) (ConnectionMetadataUpdate, error)
	// ResolveRegistration optionally supplements static registrations for each
	// discovered type. It must return that exact Type and may restrict Connection
	// to the requested route, never another route. It may run repeatedly and
	// concurrently; returned scopes and action declarations must remain stable
	// during SDK use.
	ResolveRegistration func(context.Context, AccessRoute, string) (Registration[ClientT], error)
	// DynamicSources declares that ResolveRegistration installs source callbacks.
	// Each target still requires catalog and callback admission.
	DynamicSources bool
	// DynamicStreamingActions declares that ResolveRegistration installs StreamAction
	// callbacks, so that feature negotiation states streaming actions before any
	// type has been resolved. Each action still needs catalog admission and a
	// streaming descriptor.
	DynamicStreamingActions bool
	// DynamicActionAccess declares that ResolveRegistration installs ActionAccess
	// handlers, so that feature negotiation states actionAccess before any type has
	// been resolved. A dynamic registration that declares the provider arm, or has a
	// handler, without it is refused. Each action still needs catalog admission and a
	// descriptor that declares the arm.
	DynamicActionAccess bool
	// DynamicActionRevision declares that ResolveRegistration installs types with PinsRevision, so that the controller
	// states FeatureActionRevision before it has resolved one. It needs ResolveRegistration, and a resolved
	// registration that pins without it is refused.
	DynamicActionRevision bool
	// ConnectionFormerIDs states FeatureConnectionFormerIDs. Set it only if every
	// connection the lifecycle lists carries in types.Connection.FormerIDs every id it
	// ever had, or if ids never changed: one missed id can turn a blocked connection
	// into an allowed one. It needs Lifecycle.
	ConnectionFormerIDs bool
	// ConnectionActions declares the actions of a connection: actions with no
	// resource type, discovered for a route and an empty type. Nil declares none.
	ConnectionActions *ConnectionActionRegistration[ClientT]
	// PluginActions declares the actions of the plugin itself: actions with neither
	// a route nor a resource type, discovered for an empty route and an empty type.
	// Nil declares none.
	PluginActions *PluginActionRegistration
	// ErrorClassifier runs after a registration classifier declines the error.
	// Existing typed errors and context cancellation retain their classes.
	ErrorClassifier ErrorClassifier
}

// Registration binds independently optional callbacks to an exact resource type.
// Empty Connection permits any explicitly supplied route, never a default.
// Nil Scope adds no restriction to catalog admission; a nonnil Scope narrows it.
// Overlapping registrations for the same operation are rejected at dispatch.
// A callback alone does not advertise support: the catalog must independently
// declare that operation and scope. Mutate handles only admitted create, update,
// or delete declarations; Source never implies finite read or mutation support.
//
// Callbacks share a leased native client and can run concurrently. Their contexts
// end when the request, controller, or generation ends; do not retain the client
// beyond callback return or synchronously retire its generation. Observe
// cancellation so retirement can drain. With no Lifecycle, the client is nil.
// Finite request containers are borrowed during the call; do not mutate them
// concurrently. Return results that remain stable while SDK validation and
// transport consume them. Source request containers are copied independently
// from retained admission; its emitter remains framework-owned.
type Registration[ClientT any] struct {
	Type        string
	Connection  string
	Scope       QueryScope
	Get         func(context.Context, *ClientT, GetRequest) (Record, error)
	Enumerate   func(context.Context, *ClientT, EnumerateRequest) (SourcePage, error)
	NativeQuery func(context.Context, *ClientT, NativeQueryRequest) (SourcePage, error)
	Mutate      func(context.Context, *ClientT, MutationRequest) (Record, error)
	// MutateDryRun answers a dry run of an admitted create or update: the Record the write
	// would store, with nothing written. A dry run goes here and never to Mutate, so Mutate
	// handles only real writes and needs no DryRun branch. A capability that declares
	// Capability.DryRun needs it, and a registration that has it without Mutate is never
	// reached: it admits nothing.
	MutateDryRun func(context.Context, *ClientT, MutationRequest) (Record, error)
	// MutatePatch applies an admitted field patch to an update, all or none, and returns the
	// Record it stored. A patch goes here and never to Mutate, so Mutate handles whole objects
	// only and needs no Patch branch. A capability that declares Capability.Patch needs it,
	// and a capability that declares Patch and DryRun together also needs MutateDryRun, which
	// then answers a dry run of a patch.
	MutatePatch func(context.Context, *ClientT, MutationRequest) (Record, error)
	Action      func(context.Context, *ClientT, ActionRequest) (Value, error)
	// PreviewAction answers a dry run of the actions whose descriptor declares
	// sdkaction.PreviewDryRun: what Action would change, said without changing it. A
	// descriptor that declares a preview needs it, and an action that declares none is
	// never previewed: the SDK never calls Action for a dry run.
	PreviewAction func(context.Context, *ClientT, ActionRequest) (sdkaction.Preview, error)
	// PinsRevision says that PreviewAction returns the Revision of the object it read, and
	// that Action and StreamAction write nothing and answer CONFLICT when a request's
	// ExpectedRevision is no longer that of the object, checked atomically with the write.
	// The controller states FeatureActionRevision when a registration pins, refuses a
	// request with ExpectedRevision for one that does not, and clears the Revision of its
	// previews. An action of a pinning type that cannot be held to a revision returns no
	// Revision from PreviewAction and answers UNSUPPORTED to a request with
	// ExpectedRevision.
	PinsRevision bool
	// ActionAccess answers the provider arm of availability for the actions whose
	// descriptor declares Availability.Provider: whether the person's own credential
	// allows them. A descriptor that declares the arm needs it, and a registration that
	// has it and declares no arm is refused: a provider is asked only about actions that
	// opted in. It changes nothing.
	ActionAccess func(context.Context, *ClientT, ActionAccessRequest) ([]ActionAccess, error)
	// StreamAction serves the actions whose descriptor is Streaming. It sends events
	// on the framework-owned channel and returns, as StreamingActioner describes. A
	// streaming request to a registration without it is UNSUPPORTED.
	StreamAction func(context.Context, *ClientT, ActionRequest, chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation]) error
	// planAction plans the actions of a connection registration that accept chosen objects.
	planAction func(context.Context, *ClientT, ActionRequest) (ActionPlan, error)
	// Actions declares instance and type actions on this type. Executable actions
	// name the lane served by Action or StreamAction.
	Actions []sdkaction.Descriptor
	// Source supplies a snapshot and subsequent updates.
	Source          func(context.Context, *ClientT, SourceRequest, SourceEmitter) error
	ErrorClassifier ErrorClassifier
	// Create makes one object. It takes the creates of the type away from Mutate. The handler can go on after the call
	// that brought it has ended, for ten minutes. It answers Stored, Going or Finished; Refuse proves that nothing was
	// changed; any other error says that nobody knows.
	Create func(context.Context, *ClientT, WriteRequest) (RunReport, error)
	// CreateFacts is what a person must know before Create. NewController refuses a Create that leaves one unsaid.
	CreateFacts CreateFacts
	withheld    bool // Its Create breaks the rules, so the type has no create at all.
	// ObserveRun reads how a run stands. It changes nothing, whatever it is given, and is called again and again. An
	// empty Handle says that no answer came: look for RunMark, and answer CannotTell where nothing proves it. An error
	// pauses the watch by its class and says nothing of the run. Without it, a create whose answer is lost ends as not
	// known. It needs Lifecycle.Reached: the same handle can name the work of another account.
	ObserveRun func(context.Context, *ClientT, RunRef) (RunReport, error)
}

// ConnectionActionRegistration binds connection-scoped actions, whose requests
// name a route and no target. Discovery answers them for a route and an empty
// type without a catalog pin. A local action requires the route's catalog
// revision and runs under its leased client (nil without Lifecycle).
//
// A descriptor with ConnectionOwner runs only as a delegated finite action.
// Action receives a nil client even with Lifecycle configured. Use
// hostconnections.FromContext(ctx) for the borrowed connection on request.Route.
// The SDK clears request.DelegationToken before dispatch to the handler.
//
// Every descriptor in Actions has connection scope. Action serves executable
// finite actions and StreamAction serves streaming actions. Callbacks follow
// Registration's ownership and concurrency rules.
type ConnectionActionRegistration[ClientT any] struct {
	Actions      []sdkaction.Descriptor
	Action       func(context.Context, *ClientT, ActionRequest) (Value, error)
	StreamAction func(context.Context, *ClientT, ActionRequest, chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation]) error
	// PreviewAction answers a dry run, as Registration's does. A descriptor in Actions
	// that declares sdkaction.PreviewDryRun needs it.
	PreviewAction func(context.Context, *ClientT, ActionRequest) (sdkaction.Preview, error)
	// ActionAccess answers the provider arm of availability, as Registration's does.
	// A descriptor in Actions that declares Availability.Provider needs it.
	ActionAccess func(context.Context, *ClientT, ActionAccessRequest) ([]ActionAccess, error)
	// PlanAction answers what an action that accepts chosen objects (Descriptor.Accepts) would change: the host asks it,
	// shows the answer to a person and, on a yes, writes it. Such an action has no run. The call borrows the owner's
	// connection (hostconnections.FromContext) to read it, and can write nothing through it. A descriptor in Actions
	// that declares Accepts needs it, and a registration that has it and declares none is refused.
	PlanAction func(context.Context, *ClientT, ActionRequest) (ActionPlan, error)
}

// PluginActionRegistration binds plugin-scoped actions, whose requests name
// neither a route nor a target. Discovery answers them
// for an empty route and an empty type. A request is admitted by the action's
// descriptor alone: there is no catalog to pin and no client to lease, so the
// callbacks receive none. Their context ends with the call or the controller.
//
// Every descriptor in Actions has plugin scope. Action serves executable finite
// actions and StreamAction serves streaming actions. Callbacks follow
// Registration's ownership and concurrency rules.
type PluginActionRegistration struct {
	Actions      []sdkaction.Descriptor
	Action       func(context.Context, ActionRequest) (Value, error)
	StreamAction func(context.Context, ActionRequest, chan<- sdkaction.Event[Value, ResourceOperationError, ActivityPresentation]) error
	// PreviewAction answers a dry run, as Registration's does. A descriptor in Actions
	// that declares sdkaction.PreviewDryRun needs it.
	PreviewAction func(context.Context, ActionRequest) (sdkaction.Preview, error)
}

// Lifecycle owns configured profiles and native client generations. When supplied,
// LoadConnections, CreateClient, and DestroyClient are required; other hooks are
// optional. Discovery does not start clients. Connection arguments are independent
// configuration snapshots, not writable registry state.
//
// CreateClient receives a generation context: the initiating request can cancel
// startup until construction finishes, but a successful start outlives that request.
// Stop, reconfiguration, Close, or startup failure cancel the generation.
//
// Acquisition deadline: CreateClient and OnStart together must finish within the
// connection acquisition timeout. The default is 60 seconds. A provider that
// registers ConnectionAcquisitionTimeoutSetting lets users choose 1 to 300 seconds,
// and one whose starts legitimately take longer for everyone sets Default on that
// setting before registering it. A plugin that does not register the setting
// always gets the default. Both hooks receive a context that carries the deadline
// while acquisition runs and is canceled with DeadlineExceeded when it passes. The
// deadline bounds acquisition only: once OnStart returns successfully the
// context reports no deadline and lives until the generation ends. A context
// derived from it reports its parent's deadline, so it follows that change unless
// it sets an earlier deadline of its own. A deadline copied onto the wire while
// acquisition ran does not: a gRPC stream opened in CreateClient or OnStart with
// the hook's context is canceled by its server at the deadline although the start
// succeeded. Open such streams after the start succeeds, or from a context the
// client owns and cancels in DestroyClient. A provider that applies its own
// acquisition timeout in OnStart nests inside this one; the earlier deadline wins,
// so the setting is the upper bound.
// A start slower than the timeout fails with TIMEOUT. When the deadline passes
// the SDK releases the slot, every waiter and the creating StartConnection call
// even if CreateClient or OnStart ignores its context: those callbacks run on a
// goroutine owned by the SDK. The same holds when the generation is canceled (the
// creator cancels, or StopConnection, reconfiguration or Close runs): callbacks
// that honor the cancellation return within moments and their client is torn down
// before the call returns, as for any failed start; callbacks that ignore it are
// abandoned after one second, and the start fails with CANCELLED. A callback that
// ignores its context keeps running until it returns; the SDK cannot stop it. A
// client it returns after the start was abandoned is torn down once (OnStop, then
// DestroyClient) and never becomes usable; the SDK does not call OnStart for it,
// though a callback already inside OnStart at that moment finishes it. A later
// start can begin immediately, so a callback that ignores its context may overlap
// its own earlier call, and OnStop and DestroyClient of a late client may run
// concurrently with the next generation's hooks for the same connection, even
// after Close has returned: state keyed by the connection ID in these hooks must
// tolerate that.
// A nil client with nil error is invalid. Every returned nonnil client is destroyed
// exactly once, including clients returned with an error or rejected by OnStart.
//
// OnStart must finish before leases become usable. Retirement cancels the
// generation, stops watches, and drains leases before OnStop and DestroyClient.
// Cleanup contexts retain values but not the retired context's cancellation or
// deadline; cleanup must terminate without waiting for that cancellation.
// Hooks may run concurrently for different connections and with discovery.
// Do not synchronously reenter inventory mutation from teardown hooks, or acquire
// work on the generation being started or destroyed.
//
// Nil CheckConnection reports local lifecycle state only, not network health.
// A supplied check must return a status bound to the requested connection.
// Hooks do not negotiate live resources, watches, or other optional traits.
type Lifecycle[ClientT any] struct {
	LoadConnections func(context.Context) ([]types.Connection, error)
	CreateClient    func(context.Context, types.Connection) (*ClientT, error)
	DestroyClient   func(context.Context, *ClientT) error
	CheckConnection func(context.Context, types.Connection, *ClientT) (types.ConnectionStatus, error)
	OnStart         func(context.Context, types.Connection, *ClientT) error
	OnStop          func(context.Context, types.Connection, *ClientT) error
	// Reached says which account or cluster the client really reaches, with the credentials that the next request will
	// use: 1 to 128 visible ASCII characters, the same for the same account and different for another, without a
	// secret. It asks the target, and its context ends after 5 seconds. It must hear that: while it works, the
	// connection can neither stop nor start again. A backend without accounts answers an ID that the server gives of
	// itself; if it has none, host and port. Never a URL. The SDK compares it before each create and each look. Nil
	// says that the plugin cannot tell, and the question then says that the account is not checked.
	Reached func(context.Context, *ClientT) (string, error)
}

// ConnectionContextProvider binds utility work to the sole started native-client
// registry without implicitly starting, probing, or selecting a connection.
// WithConnection requires an explicit configured route and a nonnil callback.
// It supplies the actual configured profile snapshot, not caller metadata.
//
// The callback context combines caller and generation cancellation. Retirement
// cancels it and waits for callback return before destroying the native client.
// Do not retain the lease-bound context for unowned background work or retire the
// same generation synchronously inside the callback. Calls may run concurrently.
// A connection lease does not itself authorize canonical resource access.
type ConnectionContextProvider interface {
	WithConnection(context.Context, AccessRoute, func(context.Context, types.Connection) error) error
}

// ConnectionContextConsumer receives the shared registry during SDK capability
// setup, before utility work begins. Bind once rather than creating a second
// resource registry. A source without resource composition may supply its own
// registry. A nil provider means managed connection admission is unavailable;
// selected-connection utility work must not bypass that absence.
type ConnectionContextConsumer interface {
	BindConnectionContextProvider(ConnectionContextProvider)
}
