package credential

import (
	"context"
	"crypto/sha256"
	"slices"
	"sync"
	"sync/atomic"

	"google.golang.org/grpc/codes"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// A callback can only refer to something this client sent. This index pins the
// declaration for failure and reply admission; it does not supply a host grant.
// Lookups return immutable installation identities. No lock spans an RPC.
type callbackScopes struct {
	mu          sync.RWMutex
	sources     map[[sha256.Size]byte]*scopedRef
	connections map[string]*attachedScope
	operations  map[string]*callbackOperation
}

type scopedRef struct {
	digest      [sha256.Size]byte // Do not retain a second copy of the opaque reference.
	slot        [1]*pb.Slot
	life        context.Context // Shared by exactly one attachment or issuer attempt.
	active      bool
	issuerInput bool // Issue/Renew inputs allow Get, never Watch or Invalidate.
}

type attachedScope struct {
	revision uint64
	refs     []scopedRef
	cancel   context.CancelFunc
	pending  bool
}

type callbackOperation struct {
	issuer *pb.Issuer
	silent bool
	life   context.Context
}

// The parent interrupt closes authority synchronously, even before cancellation
// propagation has woken the native callback. Only its class may cross the wire.
type issuerScopeLifetime struct {
	context.Context
	caller rpcLifetime
	done   <-chan struct{}
	ended  atomic.Bool // Transport receipt closes authority without waiting for index or context cleanup.
}

func (op *issuerScopeLifetime) interrupted() error {
	select {
	case <-op.done:
		if contextClass(op.caller.Err()) == codes.DeadlineExceeded {
			return context.DeadlineExceeded
		}
		return context.Canceled
	default:
		return nil
	}
}

// Called under the index lock: only SDK-owned context state and a captured
// channel, never a caller's context method, clock, or observer.
func scopeActive(life context.Context) bool {
	if op, ok := life.(*issuerScopeLifetime); ok {
		if op.ended.Load() {
			return false
		}
		select {
		case <-op.done:
			return false
		default:
		}
		life = op.Context
	}
	return life.Err() == nil
}

type leaseHandleKeys [1 + cw.MaxParentLeases][sha256.Size]byte

func (keys *leaseHandleKeys) compile(primary []byte, parents [][]byte) bool {
	if len(primary) == 0 || len(primary) > cw.MaxHandleBytes || len(parents) > cw.MaxParentLeases {
		return false
	}
	keys[0] = sha256.Sum256(primary)
	for i, parent := range parents {
		if len(parent) == 0 || len(parent) > cw.MaxHandleBytes {
			return false
		}
		keys[i+1] = sha256.Sum256(parent)
		if keys[i+1] == keys[0] {
			return false
		}
	}
	return true
}

func (s *callbackScopes) admitsHandles(primary []byte, parents [][]byte) bool {
	var keys leaseHandleKeys
	if !keys.compile(primary, parents) {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.permitsHandlesLocked(keys[:1+len(parents)])
}

func (s *callbackScopes) permitsHandlesLocked(keys [][sha256.Size]byte) bool {
	for _, key := range keys {
		if ref := s.sources[key]; ref != nil && scopeActive(ref.life) {
			return false
		}
	}
	return true
}

func compileRefs(refs []SourceRef, declared []*pb.Slot) ([]scopedRef, error) {
	if len(refs) > cw.MaxSources {
		return nil, classError(codes.InvalidArgument)
	}
	out := make([]scopedRef, len(refs))
	for i, ref := range refs {
		if len(ref.Ref) == 0 || len(ref.Ref) > cw.MaxHandleBytes {
			return nil, classError(codes.InvalidArgument)
		}
		slot := declaredSourceSlot(declared, ref.Slot)
		if slot == nil {
			return nil, ErrUnknownSlot
		}
		v := &out[i]
		v.digest, v.slot[0] = sha256.Sum256(ref.Ref), slot
		for j := range i {
			if out[j].digest == v.digest || out[j].slot == v.slot {
				return nil, classError(codes.InvalidArgument)
			}
		}
	}
	return out, nil
}

// Called with the lock held. A ref belonging to a different live installation
// cannot be reused as a connection binding, issuer input, or different slot.
func (s *callbackScopes) reserve(life context.Context, refs []scopedRef, issuerInput bool) error {
	for i := range refs {
		if s.sources[refs[i].digest] != nil {
			return classError(codes.FailedPrecondition)
		}
	}
	if len(refs) != 0 && s.sources == nil {
		s.sources = make(map[[sha256.Size]byte]*scopedRef)
	}
	for i := range refs {
		ref := &refs[i]
		ref.life = life
		ref.issuerInput = issuerInput
		ref.active = issuerInput // Connection sets wait for a successful AttachSources reply.
		s.sources[ref.digest] = ref
	}
	return nil
}

func (s *callbackScopes) forget(refs []scopedRef) {
	for i := range refs {
		delete(s.sources, refs[i].digest)
	}
}

func (s *callbackScopes) forSource(ref []byte) []*pb.Slot {
	if pin := s.lookup(ref, false); pin != nil {
		return pin.slot[:]
	}
	return nil
}

func (s *callbackScopes) lookup(ref []byte, consumerOnly bool) *scopedRef {
	key := sha256.Sum256(ref)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if pin := s.sources[key]; pin != nil && pin.active && (!consumerOnly || !pin.issuerInput) && scopeActive(pin.life) {
		return pin
	}
	return nil
}

func (s *callbackScopes) stillSource(ref []byte, pin []*pb.Slot) bool {
	current := s.forSource(ref)
	return len(current) == 1 && len(pin) == 1 && &current[0] == &pin[0]
}

// Fence the old set before sending. Only a positive reply publishes the new
// one. An uncertain attachment leaves neither set usable through this index;
// retire/drain and attach fresh references at a newer revision before starting.
func (s *callbackScopes) stageSources(
	connection string, revision uint64, refs []SourceRef, slots []*pb.Slot,
) (func(bool), error) {
	pins, err := compileRefs(refs, slots)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.connections[connection]
	if revision == 0 || old != nil && (old.pending || revision <= old.revision) {
		return nil, classError(codes.FailedPrecondition)
	}
	life, cancel := context.WithCancel(context.Background())
	if err = s.reserve(life, pins, false); err != nil {
		cancel()
		return nil, err
	}
	if old != nil {
		if old.cancel != nil {
			old.cancel()
		}
		s.forget(old.refs)
	}
	if s.connections == nil {
		s.connections = make(map[string]*attachedScope)
	}
	set := &attachedScope{revision: revision, refs: pins, pending: true, cancel: cancel}
	s.connections[connection] = set
	return func(success bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !set.pending {
			return
		}
		set.pending = false
		if !success {
			s.forget(set.refs)
			set.refs = nil
			// The plugin may have applied the set and lost the reply. Keep the
			// attempted revision as a tombstone, never either set's authority.
			set.cancel()
			set.cancel = nil
			return
		}
		for i := range set.refs {
			set.refs[i].active = true
		}
	}, nil
}

func (s *callbackScopes) startOperation(
	ctx context.Context, id string, issuer *pb.Issuer, refs []SourceRef, silent bool, receipt *issuerReceipt,
) (func(), error) {
	if len(id) > cw.MaxIDBytes || !cw.ValidText(id) || issuer == nil {
		return nil, classError(codes.InvalidArgument)
	}
	pins, err := compileRefs(refs, issuer.GetRequires())
	if err != nil {
		return nil, err
	}
	parent := rpcLifetime{ctx}
	child, cancel := context.WithCancel(parent)
	life := &issuerScopeLifetime{Context: child, caller: parent, done: ctx.Done()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.operations[id] != nil {
		cancel()
		return nil, classError(codes.FailedPrecondition)
	}
	if err = s.reserve(life, pins, true); err != nil {
		cancel()
		return nil, err
	}
	if s.operations == nil {
		s.operations = make(map[string]*callbackOperation)
	}
	op := &callbackOperation{issuer: issuer, silent: silent, life: life}
	s.operations[id] = op
	if receipt != nil {
		receipt.revoke = func() { life.ended.Store(true) }
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.operations[id] == op {
			cancel()
			delete(s.operations, id)
			s.forget(pins)
		}
	}, nil
}

func (s *callbackScopes) forPrompt(id string, kind PromptKind) *callbackOperation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	op := s.operations[id]
	if op == nil || op.silent || !scopeActive(op.life) || !slices.Contains(op.issuer.GetInteractionKinds(), string(kind)) {
		return nil
	}
	return op
}
