package credential

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"

	"github.com/omniviewdev/plugin-sdk/internal/credentialgen"
	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// SourceRef names one binding of one profile incarnation or one issuer input
// of one attempt. Never reuse, persist or render Ref. Revoke it before making
// profile replacement visible. Callers must not mutate Ref during an RPC.
type SourceRef struct {
	protectedRendering
	Slot string
	Ref  []byte `json:"-"`
}

// Callers bound the list before allocating its wire representation.
func sourceFrames(refs []SourceRef) []*pb.Source {
	return convertList(refs, func(r SourceRef) *pb.Source { return &pb.Source{Slot: r.Slot, SourceRef: r.Ref} })
}

// AttachSources replaces the complete binding for the next native generation.
// Empty sources clears it. Revisions must increase; references must be fresh.
// The host still owns authorization, fencing and the native stop/restart. No
// resource configuration or existing client's source is silently changed.
// Stopping and restarting an unchanged connection preserves its binding and
// observed lease revisions. Never reset a connection ID's revision during the
// bind. Revoke refs before removing/replacing the profile and wait for the fresh
// set's acknowledgement before starting. An unknown result may have applied:
// revoke those refs and send a higher revision, even for a recreated profile.
func (p *PluginClient) AttachSources(
	ctx context.Context, connection string, revision uint64, sources []SourceRef,
) (err error) {
	g, finish, err := p.beginSourceSet(ctx, connection, revision, sources)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			finish(false)
			err = callbackDeliveryError(ctx, g, err)
		}
	}()
	_, err = p.rpc.AttachSources(ctx, &pb.SourceSet{Version: contract.CredentialWire, ConnectionId: connection,
		BindingRevision: revision, Slots: sourceFrames(sources)})
	if err = callbackDeliveryError(ctx, g, err); err != nil {
		return err
	}
	return g.commit(func() {
		finish(true)
		committed = true
	})
}

func (p *PluginClient) beginSourceSet(
	ctx context.Context, connection string, revision uint64, sources []SourceRef,
) (*bindGeneration, func(bool), error) {
	p.mu.RLock()
	m := p.manager
	agreed := slices.Contains(p.features, protocol.FeatureSlots) &&
		slices.Contains(p.features, protocol.FeatureHostCallback)
	p.mu.RUnlock()
	if m == nil || !agreed {
		return nil, nil, classError(codes.FailedPrecondition)
	}
	g := p.currentBind()
	if err := g.check(); err != nil {
		return nil, nil, err
	}
	if !validSourceSet(connection, revision, len(sources)) {
		return nil, nil, classError(codes.InvalidArgument)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, ProviderError(err)
	}
	var finish func(bool)
	var err error
	if fence := g.commit(func() {
		finish, err = p.scopes.stageSources(connection, revision, sources, m.inventory.GetSlots())
	}); fence != nil {
		return nil, nil, fence
	}
	return g, finish, err
}

func validSourceSet(connection string, revision uint64, count int) bool {
	return connection != "" && len(connection) <= cw.MaxConnectionIDBytes && utf8.ValidString(connection) &&
		revision != 0 && count <= cw.MaxSources
}

func (s *pluginServer) AttachSources(ctx context.Context, r *pb.SourceSet) (*pb.Version, error) {
	if r.GetVersion() != contract.CredentialWire ||
		!validSourceSet(r.GetConnectionId(), r.GetBindingRevision(), len(r.GetSlots())) {
		return nil, classError(codes.InvalidArgument)
	}
	store := s.manager.sources
	if store == nil {
		return nil, classError(codes.FailedPrecondition)
	}
	client := s.manager.callbackClient()
	if client == nil {
		return nil, classError(codes.Unauthenticated)
	}
	refs, err := store.bindings(r.GetSlots())
	if err != nil {
		return nil, err
	}
	if err = store.attach(ctx, client, r.GetConnectionId(), r.GetBindingRevision(), refs); err != nil {
		return nil, err
	}
	return versionFrame(), nil
}

type slotBinding struct {
	slot     *pb.Slot
	ref      []byte
	revision sourceProgress
}

type attachedSources struct {
	ctx    context.Context
	cancel context.CancelFunc
	client *hostClient
	refs   []slotBinding
}

type sourceEntry struct {
	revision uint64
	set      *attachedSources
}

// All access to entries is serialized by the *same* registry lock as native
// generation creation. No reverse lock order, native callback or RPC here.
type sourceStore struct {
	registry resourcev2.Provider
	slots    []*pb.Slot
	publish  func(string, func()) bool
	entries  map[string]sourceEntry
}

// sourceBinder is the static binder named by the plugin's consumer marker.
type sourceBinder struct{} //nolint:unused // Named by the marker's type argument.

// BindSources is reached only through credentialgen. It reaches any value that
// embeds the plugin, so a decorating wrapper is bound as the plugin itself is.
func (sourceBinder) BindSources(consumer, host any) { //nolint:unused // Named by the marker's type argument.
	provider, _ := host.(resourcev2.Provider)
	if p, ok := consumer.(interface{ bindCredentialSources(resourcev2.Provider) }); ok {
		p.bindCredentialSources(provider)
	}
}

// bindCredentialSources is internal SDK registration wiring, reached only through
// credentialgen. Call only before Serve. A nil provider uninstalls this
// capability from its previous registry.
func (p *Plugin) bindCredentialSources(provider resourcev2.Provider) {
	if p.Impl == nil {
		return
	}
	if old := p.Impl.sources; old != nil {
		credentialgen.Bind(old.registry, nil)
		p.Impl.sources = nil
	}
	if len(p.Impl.inventory.GetSlots()) == 0 {
		return
	}
	store := &sourceStore{registry: provider, slots: p.Impl.inventory.GetSlots()}
	store.publish = credentialgen.Bind(provider, store)
	if store.publish != nil {
		p.Impl.sources = store
	}
}

func declaredSourceSlot(slots []*pb.Slot, name string) *pb.Slot {
	for _, slot := range slots {
		if slot.GetName() == name {
			return slot
		}
	}
	return nil
}

func (s *sourceStore) bindings(frames []*pb.Source) ([]slotBinding, error) {
	if len(frames) > len(s.slots) || len(frames) > cw.MaxSources {
		return nil, classError(codes.InvalidArgument)
	}
	refs := make([]slotBinding, len(frames))
	for i, frame := range frames {
		slot, ref := declaredSourceSlot(s.slots, frame.GetSlot()), frame.GetSourceRef()
		if slot == nil || len(ref) == 0 || len(ref) > cw.MaxHandleBytes {
			return nil, classError(codes.InvalidArgument)
		}
		for j := range i {
			if refs[j].slot == slot || bytes.Equal(refs[j].ref, ref) {
				return nil, classError(codes.InvalidArgument)
			}
		}
		refs[i] = slotBinding{slot: slot, ref: bytes.Clone(ref)}
	}
	return refs, nil
}

func (s *sourceStore) attach(
	ctx context.Context, client *hostClient, id string, revision uint64, refs []slotBinding,
) error {
	if client == nil {
		return classError(codes.Unauthenticated)
	}
	g := client.generation
	callerDone := ctx.Done() // Middleware may supply its own Context implementation.
	var err error
	ok := s.publish(id, func() {
		old := s.entries[id]
		if revision <= old.revision {
			err = classError(codes.FailedPrecondition)
			return
		}
		// Installation takes registry → bind → reference index. A Get commits
		// under progress → bind → reference index; neither takes the other's
		// outer lock or invokes application code while publishing.
		if fence := g.commit(func() {
			select {
			case <-callerDone:
				err = classError(codes.Canceled) // Resolve the caller's precise class outside SDK locks.
				return
			default:
			}
			life, cancel, scopeErr := client.sourceLifetime(g.lifetime, len(refs), func(i int) []byte { return refs[i].ref })
			if scopeErr != nil {
				err = scopeErr
				return
			}
			if old.set != nil {
				old.set.cancel()
			}
			if s.entries == nil {
				s.entries = make(map[string]sourceEntry)
			}
			set := &attachedSources{ctx: life, cancel: cancel, client: client, refs: refs}
			s.entries[id] = sourceEntry{revision: revision, set: set}
		}); fence != nil {
			err = fence
		}
	})
	if !ok {
		err = classError(codes.NotFound)
	}
	return callbackDeliveryError(ctx, g, err)
}

func (s *sourceStore) RetireCredentialSources(id string) {
	if entry := s.entries[id]; entry.set != nil {
		entry.set.cancel()
		// An ID can disappear and return. Keep only its revision high-water
		// mark, not its references, so a replay cannot restore that binding.
		s.entries[id] = sourceEntry{revision: entry.revision}
	}
}

func (s *sourceStore) SnapshotCredentialSources(
	lifetime context.Context, id string,
) func(context.Context, time.Time) context.Context {
	set, slots := s.entries[id].set, s.slots
	return func(acquisition context.Context, startDeadline time.Time) context.Context {
		generation := &generationSources{retirement: rpcLifetime{lifetime}, set: set, slots: slots,
			acquisition: acquisitionLifetime{rpcLifetime{acquisition}, startDeadline}}
		if set != nil {
			generation.live = make([]liveSource, len(set.refs))
			for i := range set.refs {
				b := &set.refs[i]
				generation.live[i] = liveSource{generation: generation,
					cursor: sourceCursor{slot: b.slot, ref: b.ref, sharedRevision: &b.revision}}
			}
		}
		return context.WithValue(acquisition, generationSourcesKey{}, generation)
	}
}

func (*sourceStore) CredentialStartError(err error) error {
	// Another system was found, whatever else is joined to it: the person is asked about it.
	if resourcev2.FoundTarget(err) != "" {
		return err
	}
	// Native errors are not credential RPC results. Leave them untouched,
	// including their identity and any existing resource classification.
	var class classError
	var local SourceError
	var kind RequirementError
	var failure *FailureError
	var encoded classifiedError
	if !errors.As(err, &local) && !errors.As(err, &class) && !errors.As(err, &failure) &&
		!errors.As(err, &kind) && !errors.As(err, &encoded) {
		return err
	}

	// Use the credential classifier's full tree walk and class-only ordering.
	// Never encode an actionable detail or pass provider prose into resources.
	var choice failureChoice
	choice.collect(err)
	code := contextClass(err)
	if code == codes.OK {
		switch {
		case choice.interrupt != codes.OK:
			code = choice.interrupt
		case choice.found && !choice.ambiguous:
			code = choice.kind.grpcCode()
		default:
			code = providerClass(err)
			if local != 0 && code == local.GRPCStatus().Code() {
				return local
			}
		}
	}
	switch code { //nolint:exhaustive // Only interruption and authorization change representation on this lane.
	case codes.Canceled:
		return context.Canceled
	case codes.DeadlineExceeded:
		return context.DeadlineExceeded
	case codes.Unauthenticated:
		return resourcev2.NewError("UNAUTHORIZED", "")
	case codes.PermissionDenied:
		return resourcev2.NewError("FORBIDDEN", "")
	default:
		return classError(code)
	}
}
