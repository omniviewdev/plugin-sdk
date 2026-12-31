package resourcev2

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	"github.com/omniviewdev/plugin-sdk/internal/credentialgen"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Controller dispatches finite resource operations and source sessions.
// Construct it with NewController; the zero value and nil receiver are not usable.
// Methods require nonnil contexts. Request/result containers remain borrowed
// during SDK use unless a method explicitly returns a connection snapshot.
// Its broad method set does not advertise operations: catalog declarations,
// installed registrations, and ancillary feature negotiation determine support.
//
// The controller owns one configured-client registry. configMu serializes desired
// inventory changes; when both locks are needed, acquire configMu before mu.
// mu protects registry membership, retirement flags and inventory publication.
// Never hold mu while invoking provider callbacks, waiting for readiness or
// leases, or stopping update sources. Inventory teardown still holds configMu:
// callbacks must not reenter inventory mutations.
//
// Lease admission increments users under mu before retirement can begin.
// Retirement marks the slot stopping and cancels its context under mu, then
// waits outside mu for readiness, update sources and all leases before teardown.
// Each lease combines caller, controller and client-generation cancellation and
// releases its user count exactly once. Callbacks must honor cancellation and
// must not synchronously stop or close their own leased generation, or wait for
// an operation that does so. Callbacks may run concurrently across requests and
// connections; shared provider state needs its own synchronization.
type Controller[ClientT any] struct {
	cfg Config[ClientT]
	// connectionActions and pluginActions are the registrations of
	// Config.ConnectionActions and Config.PluginActions in the form dispatch selects:
	// owned copies of the descriptors with the handlers. Nil when none is declared.
	connectionActions *Registration[ClientT]
	pluginActions     *Registration[ClientT]
	ctx               context.Context
	cancel            context.CancelFunc
	mu                sync.Mutex
	configMu          sync.Mutex
	closed            bool
	connections       map[string]types.Connection
	nativeConnections map[string]types.Connection
	overrides         map[string]types.Connection
	disabled          map[string]struct{}
	changing          map[string]bool
	// targets holds, under mu, the last known Target of each listed connection: one that could not be read for a time is
	// compared with what it was before, so that no change of system hides behind the unknown. It is made for the
	// first Target that a plugin states.
	targets     map[string]string
	clients     map[string]*clientSlot[ClientT]
	credentials credentialgen.Provider
	// credentialHook is the module-internal slot for the credential capability.
	credentialHook
	// relatedReaders holds physical native reads, not merely live RPCs. A
	// canceled handler keeps its window's slot until native work returns.
	relatedReaders map[string]struct{}
	// failedStarts retains only safe lifecycle outcome, never clients or errors.
	// Entries are bounded by configured IDs and survive failed-client cleanup.
	failedStarts map[string]bool
	runs         runMemory
	closeOnce    sync.Once
	closeErr     error
	catalogNonce [32]byte
	// catalogChanges counts the changes CatalogChanged told of.
	catalogChanges   atomic.Uint64
	metadata         map[string]*connectionMetadataState[ClientT]
	metadataWatchers map[*metadataWatcher]struct{}
	// acquisitionTimeout resolves the bound on one connection start. It is
	// startAcquisitionTimeout except in tests, which use millisecond bounds.
	acquisitionTimeout func(context.Context) time.Duration
}

type clientSlot[T any] struct {
	connection   types.Connection
	client       *T
	ctx          context.Context
	cancel       context.CancelFunc
	ready        chan struct{}
	err          error
	stopping     bool
	users        sync.WaitGroup
	destroy      sync.Once
	destroyErr   error
	catalogNonce [32]byte
	// id is types.ConnectionStatus.ClientID: random, so that no client of this process or of another has it.
	id          string
	credentials func(context.Context, time.Time) context.Context
	// accepted is the answer of a person that the start of this client carried (AcceptedTarget), empty without one.
	accepted string
	// replaces is the client that this one takes the place of, while that one still ends. Nothing is lent meanwhile.
	// startSlotLocked sets it, and startClient ends it and clears it.
	replaces *clientSlot[T]
	// retireErr is what the teardown of replaces failed with, for who stopped this one meanwhile. It is set before ready.
	retireErr error
}

// credentialHook embeds a private slot; only the module-internal credential
// capability can reach it. Its binder is chosen at compile time.
type credentialHook = credentialgen.Slot[credentialBinder]

// credentialBinder reaches the controller's unexported bind function for the
// credentialgen seam. It is zero-size, so installing it allocates nothing.
type credentialBinder struct{}

// credentialBinding is satisfied by every Controller instantiation.
type credentialBinding interface {
	bindCredentials(credentialgen.Provider) credentialgen.Publisher
}

// BindCredentials is reached only through credentialgen.
func (credentialBinder) BindCredentials(host any, provider credentialgen.Provider) credentialgen.Publisher {
	c, ok := host.(credentialBinding)
	if !ok {
		return nil
	}
	return c.bindCredentials(provider)
}

// bindCredentials installs the optional credential-generation hook; nil
// uninstalls it. The returned publisher shares the generation registry lock and
// must only update local SDK state. A controller without managed clients
// installs no hook. Only the module-internal credentialgen seam calls it, before
// serving.
func (c *Controller[T]) bindCredentials(provider credentialgen.Provider) credentialgen.Publisher {
	if c.cfg.Lifecycle == nil {
		return nil
	}
	c.credentials = provider
	if provider == nil {
		return nil
	}
	return func(id string, publish func()) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if _, ok := c.connections[id]; !ok || c.closed || c.changing[id] {
			return false
		}
		publish()
		return true
	}
}

// NewController constructs the optional controller without starting connections.
// It copies the registration slice and the action descriptors of every
// registration, but retains nested registration scopes, lifecycle configuration
// and callback-owned state. Callers must keep these retained inputs immutable
// after construction; callbacks remain responsible for synchronizing their own
// mutable implementation state.
// Catalog is required. A nonnil Lifecycle requires load, create, and destroy
// callbacks; dynamic source and streaming action declarations require
// ResolveRegistration. ConnectionActions and PluginActions must declare valid
// descriptors of their own scope, with a handler for each executable lane. Invalid
// construction inputs return an error and no controller. Connections remain
// absent until explicitly loaded/applied, and unstarted until explicitly started.
func NewController[T any](cfg Config[T]) (*Controller[T], error) {
	if cfg.Catalog == nil {
		return nil, NewError("INVALID_REQUEST", "Catalog handler is required.")
	}
	if cfg.Lifecycle != nil &&
		(cfg.Lifecycle.LoadConnections == nil || cfg.Lifecycle.CreateClient == nil || cfg.Lifecycle.DestroyClient == nil) {
		return nil, NewError("INVALID_REQUEST", "Lifecycle requires load, create, and destroy handlers.")
	}
	if cfg.ConnectionMetadata != nil && cfg.Lifecycle == nil {
		return nil, NewError("INVALID_REQUEST", "Connection metadata requires client lifecycle.")
	}
	if cfg.DynamicSources && cfg.ResolveRegistration == nil {
		return nil, NewError("INVALID_REQUEST", "Dynamic sources require an exact registration resolver.")
	}
	if cfg.DynamicStreamingActions && cfg.ResolveRegistration == nil {
		return nil, NewError("INVALID_REQUEST", "Dynamic streaming actions require an exact registration resolver.")
	}
	if cfg.DynamicActionAccess && cfg.ResolveRegistration == nil {
		return nil, NewError("INVALID_REQUEST", "Dynamic provider access requires an exact registration resolver.")
	}
	if cfg.DynamicActionRevision && cfg.ResolveRegistration == nil {
		return nil, NewError("INVALID_REQUEST", "Dynamic action revisions require an exact registration resolver.")
	}
	if cfg.ConnectionFormerIDs && cfg.Lifecycle == nil {
		return nil, NewError("INVALID_REQUEST", "Former connection IDs require a connection lifecycle.")
	}
	for _, r := range cfg.Registrations {
		if r.Type == "" {
			return nil, NewError("INVALID_REQUEST", "Registration requires an exact type.")
		}
		if r.Scope != nil {
			if err := ValidateScope(r.Scope); err != nil {
				return nil, err
			}
		}
		if err := validateWrites(r, cfg.reaches()); err != nil {
			return nil, err
		}
		for _, other := range cfg.Registrations {
			if err := effectsMeet(r, other); err != nil {
				return nil, err
			}
		}
		if err := validateAuthoredActionCatalog(r.Actions, sdkaction.ScopeType); err != nil {
			return nil, err
		}
		if err := validateNamedActions(r.Actions); err != nil {
			return nil, err
		}
		if err := validateActionPreviews(r.Actions, r.PreviewAction != nil); err != nil {
			return nil, err
		}
		if err := validateActionAccess(r.Actions, r.ActionAccess != nil); err != nil {
			return nil, err
		}
	}
	cfg.Registrations = append([]Registration[T](nil), cfg.Registrations...)
	for i := range cfg.Registrations {
		cfg.Registrations[i].Actions = cloneActionDescriptors(cfg.Registrations[i].Actions)
	}
	var connectionActions, pluginActions *Registration[T]
	var err error
	if cfg.ConnectionActions != nil {
		if connectionActions, err = connectionActionRegistration(cfg.ConnectionActions); err != nil {
			return nil, err
		}
	}
	if cfg.PluginActions != nil {
		if pluginActions, err = pluginActionRegistration[T](cfg.PluginActions); err != nil {
			return nil, err
		}
	}
	reads, err := prepareRelatedReads(cfg.RelatedReads, cfg.Lifecycle != nil)
	if err != nil {
		return nil, err
	}
	cfg.RelatedReads = reads
	nonce, err := newCatalogNonce()
	if err != nil {
		return nil, err
	}
	controller := &Controller[T]{
		cfg:               cfg,
		connectionActions: connectionActions,
		pluginActions:     pluginActions,
		connections:       make(map[string]types.Connection),
		nativeConnections: make(map[string]types.Connection),
		overrides:         make(map[string]types.Connection),
		disabled:          make(map[string]struct{}),
		changing:          make(map[string]bool),
		clients:           make(map[string]*clientSlot[T]),
		failedStarts:      make(map[string]bool),
		metadata:          make(map[string]*connectionMetadataState[T]),
		metadataWatchers:  make(map[*metadataWatcher]struct{}),

		acquisitionTimeout: startAcquisitionTimeout,
	}
	// Close owns cancellation after construction; the controller outlives this call.
	//nolint:gosec // G118: Close cancels the owned controller lifetime.
	controller.ctx, controller.cancel = context.WithCancel(context.Background())
	controller.catalogNonce = nonce
	credentialgen.Install(&controller.credentialHook, controller)
	return controller, nil
}

func (c *Controller[T]) classify(r *Registration[T], err error) (out error) {
	if err == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			out = actionoutcome.Preserve(err, NewError("INTERNAL", "Provider error classifier panicked."))
		}
	}()
	// What was found keeps its sentence (see ErrorCode).
	if FoundTarget(err) == "" && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return &ResourceOperationError{Code: ErrorCode(err), Err: err}
	}
	var typed *ResourceOperationError
	if errors.As(err, &typed) {
		return err
	}
	if r != nil && r.ErrorClassifier != nil {
		if out := r.ErrorClassifier.ClassifyError(err); out != nil {
			return actionoutcome.Preserve(err, out)
		}
	}
	if c.cfg.ErrorClassifier != nil {
		if out := c.cfg.ErrorClassifier.ClassifyError(err); out != nil {
			return actionoutcome.Preserve(err, out)
		}
	}
	return err
}

// guardContext converts a provider panic into INTERNAL, records it on the
// caller's span and classifies the result. Call it directly from the deferred statement.
func (c *Controller[T]) guardContext(ctx context.Context, operation string, r **Registration[T], err *error) {
	if recovered := recover(); recovered != nil {
		guardPanic(ctx, operation, recovered)
		*err = NewError("INTERNAL", "Provider handler panicked.")
	}
	*err = c.classify(*r, *err)
}

// guardWrite is guardContext for a handler that writes: one that panicked may have written.
func (c *Controller[T]) guardWrite(ctx context.Context, operation string, r **Registration[T], err *error) {
	if recovered := recover(); recovered != nil {
		guardPanic(ctx, operation, recovered)
		*err = actionoutcome.MarkUnknown(NewError("INTERNAL", "Provider handler panicked."))
	}
	*err = c.classify(*r, *err)
}

// refusedUnasked marks the error of a write whose handler was never asked: nothing was written. It is deferred after
// the guard, so that it runs before it.
func refusedUnasked(asked *bool, err *error) {
	if *err != nil && !*asked {
		*err = actionoutcome.MarkRefused(*err)
	}
}

var (
	_ Provider                    = (*Controller[struct{}])(nil)
	_ ConnectionLifecycle         = (*Controller[struct{}])(nil)
	_ ConnectionReadinessProvider = (*Controller[struct{}])(nil)
	_ Closer                      = (*Controller[struct{}])(nil)
)

// Features reports installed ancillary implementations rather than Controller's
// static method set. Wrappers with additional native traits extend this result.
// An empty Traits slice means no optional ancillary implementation is installed,
// not lack of finite catalog support. This method does not start or probe clients.
func (c *Controller[T]) Features(ctx context.Context) (FeatureSet, error) {
	if err := ctx.Err(); err != nil {
		return FeatureSet{}, c.classify(nil, err)
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return FeatureSet{}, NewError("CANCELLED", "Provider is closed.")
	}
	features := FeatureSet{Traits: []Feature{}}
	if c.cfg.ResolveRegistration != nil { // It may install a Create. The catalog says for which types.
		features.Traits = append(features.Traits, FeatureWrites)
	}
	if c.cfg.Lifecycle != nil {
		features.Traits = append(
			features.Traits,
			FeatureConnections,
			FeatureConnectionReadiness,
			FeatureConnectionOverlay,
		)
	}
	if c.cfg.ConnectionFormerIDs {
		features.Traits = append(features.Traits, FeatureConnectionFormerIDs)
	}
	if c.cfg.ConnectionMetadata != nil {
		features.Traits = append(features.Traits, FeatureConnectionMetadata)
	}
	actionCatalog := c.cfg.ResolveRegistration != nil
	streamingActions := c.cfg.DynamicStreamingActions
	actionAccess := c.cfg.DynamicActionAccess
	// A resolver may install MutateDryRun or MutatePatch on a type no registration names yet. The
	// traits say the SDK gates a dry run and a patch; the catalog's Capability.DryRun and
	// Capability.Patch say which verbs answer one.
	mutates := c.cfg.ResolveRegistration != nil
	patches := mutates
	pins := c.cfg.DynamicActionRevision
	for _, registration := range c.cfg.Registrations {
		if registration.Create != nil && !features.Has(FeatureWrites) {
			features.Traits = append(features.Traits, FeatureWrites)
		}
		actionCatalog = actionCatalog || len(registration.Actions) != 0
		streamingActions = streamingActions || registration.StreamAction != nil
		actionAccess = actionAccess || registration.ActionAccess != nil
		pins = pins || registration.PinsRevision
		mutates = mutates || registration.MutateDryRun != nil
		patches = patches || registration.MutatePatch != nil
	}
	for _, registration := range []*Registration[T]{c.connectionActions, c.pluginActions} {
		if registration != nil {
			actionCatalog = actionCatalog || len(registration.Actions) != 0
			streamingActions = streamingActions || registration.StreamAction != nil
			actionAccess = actionAccess || registration.ActionAccess != nil
		}
	}
	if c.connectionActions != nil && c.connectionActions.planAction != nil {
		features.Traits = append(features.Traits, FeatureActionPlan)
	}
	if actionAccess {
		features.Traits = append(features.Traits, FeatureActionAccess)
	}
	if pins {
		features.Traits = append(features.Traits, FeatureActionRevision)
	}
	if mutates {
		features.Traits = append(features.Traits, FeatureMutationDryRun)
	}
	if patches {
		features.Traits = append(features.Traits, FeatureMutationPatch)
	}
	if actionCatalog {
		features.Traits = append(features.Traits, FeatureActionCatalog)
	}
	if streamingActions {
		features.Traits = append(features.Traits, FeatureStreamingActions)
	}
	sources := c.cfg.DynamicSources
	for _, registration := range c.cfg.Registrations {
		if handles(registration, OperationEnumerate) || handles(registration, OperationNativeQuery) ||
			handles(registration, OperationSourceUpdates) {
			sources = true
			break
		}
	}
	if sources {
		features.Traits = append(features.Traits, FeatureSourceSessions)
	}
	return features, nil
}

var _ FeatureNegotiator = (*Controller[struct{}])(nil)

var _ ConnectionOverlayProvider = (*Controller[struct{}])(nil)
