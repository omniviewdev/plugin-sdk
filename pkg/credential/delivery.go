package credential

import (
	"bytes"
	"context"
	"maps"
	"reflect"
	"slices"
	"sync"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Keep the current (already sanitized) RPC context, including its trace link and
// deadline. Retirement is another cause of cancellation, not a source of values.
func followRetirement(ctx, lifetime context.Context) (context.Context, context.CancelFunc) {
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		cancel()
	}
	return call, func() { stop(); cancel() }
}

// Delivery order on both transports: release every temporary authority and lock
// before telemetry, which may synchronously call application code. After telemetry
// and conversion, fence the original bind, installation/revision and finite expiry
// against the local clock at the last handoff. A stale error cannot expose a target.
func deliverProtected[T any](g *bindGeneration, wire any, value T, err error) (T, error) {
	return checkedResult(wire, value, g.result(err, nil))
}

func checkedResult[T any](wire any, value T, err error) (T, error) {
	if err != nil {
		wipeProtectedMessage(wire)
		var zero T
		return zero, err
	}
	return value, nil
}

// Bound middleware to one native dispatch per protected RPC. Besides avoiding a
// second issuance, this bounds retained SDK storage to one admitted frame. Seal
// the dispatch even if an interceptor returns without joining its handler.
type middlewareReply struct {
	mu         sync.Mutex
	dispatched bool
	closed     bool
	native     *nativeReply
}

func (m *middlewareReply) dispatch(
	ctx context.Context, in any, next func(context.Context, any) (any, error),
) (any, error) {
	m.mu.Lock()
	if m.dispatched || m.closed {
		m.mu.Unlock()
		return nil, classError(codes.FailedPrecondition)
	}
	m.dispatched = true
	m.mu.Unlock()
	out, err := next(ctx, in)
	if err == nil && !m.keep(captureNativeReply(out)) {
		return nil, classError(codes.FailedPrecondition)
	}
	return out, err
}

func (m *middlewareReply) keep(owned *nativeReply) bool {
	m.mu.Lock()
	live := !m.closed
	if live {
		m.native = owned
	}
	m.mu.Unlock()
	if !live && owned != nil {
		owned.wipe()
	}
	return live
}

// Snapshot only slice headers, never material. The interceptor may replace the
// entire message, swap a map entry, reset a nested protobuf, or return its own
// bytes in an otherwise unchanged SDK object. None of that transfers ownership.
type nativeMaterial struct{ fields, backing Material }

func captureMaterial(fields Material) nativeMaterial {
	return nativeMaterial{fields: fields, backing: maps.Clone(fields)}
}

func sameBacking(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func (m nativeMaterial) retained(fields Material) bool {
	if len(m.backing) != len(fields) {
		return false
	}
	for key, b := range m.backing {
		if value, ok := fields[key]; !ok || !sameBacking(b, value) {
			return false
		}
	}
	return true
}

type nativeReply struct {
	message  proto.Message
	material nativeMaterial
	drafts   []nativeMaterial
	sealed   []byte
	handle   []byte // The revocation handle of an issued lease: a second sealed buffer.
	parents  [][]byte
	// The slice of parent headers, like the original material map, also
	// belongs to the SDK. Drop its entries without visiting replacements.
	parentFields [][]byte
}

func captureNativeReply(out any) *nativeReply {
	switch r := out.(type) {
	case *pb.LeaseReply:
		e := r.GetEnvelope()
		return &nativeReply{message: r, material: captureMaterial(r.GetMaterial().GetFields()),
			sealed: e.GetLeaseHandle(), parents: slices.Clone(e.GetParentLeases()), parentFields: e.GetParentLeases()}
	case *pb.IssueResult:
		if i := r.GetIssued(); i != nil {
			return &nativeReply{message: r, material: captureMaterial(i.GetMaterial().GetFields()),
				sealed: i.GetIssuerPrivateState(), handle: i.GetRevocationHandle()}
		}
		return &nativeReply{message: r, sealed: r.GetPending().GetHandle()}
	case *pb.ImportDrafts:
		return &nativeReply{message: r, drafts: convertList(r.GetCredentials(), func(d *pb.CredentialDraft) nativeMaterial {
			return captureMaterial(d.GetMaterial().GetFields())
		})}
	default:
		return nil // No mutable protected fields.
	}
}

func (n *nativeReply) retained(out any) bool {
	if out != n.message {
		return false
	}
	switch r := out.(type) {
	case *pb.LeaseReply:
		e := r.GetEnvelope()
		return sameBacking(n.sealed, e.GetLeaseHandle()) &&
			slices.EqualFunc(n.parents, e.GetParentLeases(), sameBacking) && n.material.retained(r.GetMaterial().GetFields())
	case *pb.IssueResult:
		if i := r.GetIssued(); i != nil {
			return sameBacking(n.sealed, i.GetIssuerPrivateState()) && sameBacking(n.handle, i.GetRevocationHandle()) &&
				n.material.retained(i.GetMaterial().GetFields())
		}
		return len(n.material.backing) == 0 && sameBacking(n.sealed, r.GetPending().GetHandle())
	case *pb.ImportDrafts:
		if len(r.GetCredentials()) != len(n.drafts) {
			return false
		}
		for i, m := range n.drafts {
			if !m.retained(r.GetCredentials()[i].GetMaterial().GetFields()) {
				return false
			}
		}
		return true
	}
	return false
}

func (n *nativeReply) wipe() {
	n.material.backing.Wipe()
	clear(n.material.fields)
	for _, d := range n.drafts {
		d.backing.Wipe()
		clear(d.fields)
	}
	clear(n.sealed)
	clear(n.handle)
	for _, p := range n.parents {
		clear(p)
	}
	clear(n.parentFields)
	proto.Reset(n.message) // Reset only the SDK root; do not follow middleware's pointers.
}

// A replacement can still borrow a subslice of the abandoned reply. Detach
// only on this exceptional success path, bounding the clone before allocating.
// Do not normalize or trust its fields; the receiver admits the actual wire.
func cloneMiddlewareReply(out any, original proto.Message) (proto.Message, error) {
	m, ok := out.(proto.Message)
	if !ok || original != nil && reflect.TypeOf(m) != reflect.TypeOf(original) {
		return nil, classError(codes.DataLoss)
	}
	if err := replyWireAdmission(m); err != nil {
		return nil, err
	}
	return proto.Clone(m), nil
}

type serverReplyCustody struct {
	out         any
	native      *nativeReply
	intercepted bool
}

func (r *serverReplyCustody) discard() {
	if r.native != nil {
		r.native.wipe()
	} else if !r.intercepted {
		wipeProtectedMessage(r.out)
	}
}

// Detach a live replacement before releasing the native backing it may
// partially reuse. Leave a wholly retained native reply on the zero-copy path.
func (r *serverReplyCustody) prepare() error {
	if issue, ok := r.out.(*pb.IssueResult); ok && !hasIssueOutcome(issue) {
		return classError(codes.DataLoss)
	}
	var original proto.Message
	switch {
	case r.native != nil:
		if r.native.retained(r.out) {
			return nil
		}
		original = r.native.message
	case r.intercepted:
		switch r.out.(type) {
		case *pb.IssueResult, *pb.LeaseReply, *pb.ImportDrafts:
			// No native success. All storage belongs to middleware.
		default:
			return nil
		}
	default:
		return nil
	}
	out, err := cloneMiddlewareReply(r.out, original)
	if r.native != nil {
		r.native.wipe()
	}
	*r = serverReplyCustody{out: out} // Only an unexposed SDK clone remains.
	return err
}

// Metadata middleware retains custody of everything it returns, including a
// wrong-type protected message accompanying an error. Only inspect the concrete
// type and version of a success; the peer still admits its actual wire bytes.
func deliverMetadataReply(method string, out any, err error, span trace.Span, bound func(error) error) (any, error) {
	_, err = (*middlewareReply)(nil).deliver(nil, err, span, func(_ any, result error) error {
		if result == nil && !metadataReplyMatches(method, out) {
			result = classError(codes.Internal)
		}
		if bound != nil {
			return bound(result)
		}
		return result
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func metadataReplyMatches(method string, out any) bool {
	switch r := out.(type) {
	case *pb.Features:
		return method == methodNegotiate && metadataVersionOK(r)
	case *pb.Inventory:
		return method == "Declarations" && metadataVersionOK(r)
	case *pb.Candidates:
		return method == "Discover" && metadataVersionOK(r)
	case *pb.Version:
		return method == "Bind" && metadataVersionOK(r)
	default:
		return false
	}
}

func metadataVersionOK(r interface {
	proto.Message
	GetVersion() uint32
}) bool {
	if r.GetVersion() != protocol.Version {
		return false
	}
	// Marshal appends unknown bytes after the typed fields. Do not allow
	// another version to override the one we checked. Unrelated extensions
	// are the receiving peer's policy; metadata middleware retains custody.
	for b := r.ProtoReflect().GetUnknown(); len(b) != 0; {
		field, _, n := protowire.ConsumeField(b)
		if n < 0 || field == 1 { // Field 1 is version on every v1 reply.
			return false
		}
		b = b[n:]
	}
	return true
}

// With no interceptor the SDK exclusively owns the reply. With an interceptor
// only the captured backing is ours. In particular, an error does not imply
// that its accompanying message belongs to the SDK.
func (m *middlewareReply) deliver(out any, err error, span trace.Span, fence func(any, error) error) (
	reply any, result error, //nolint:nonamedreturns // Recovery fences malformed middleware graphs and exporter panics.
) {
	r := serverReplyCustody{out: out, intercepted: m != nil}
	if m != nil {
		m.mu.Lock()
		r.native, m.native, m.closed = m.native, nil, true
		m.mu.Unlock()
	}
	ended := false
	defer func() {
		if recover() != nil {
			r.discard()
			if !ended {
				finishCredentialSpan(span, classError(codes.Internal))
			}
			reply, result = nil, fence(nil, classError(codes.Internal))
		}
	}()
	if err == nil {
		err = r.prepare()
	}
	// Check even an unchanged native reply: middleware may have consumed
	// its lifetime. Export that class, release all locks, then check again.
	err = fence(r.out, err)
	if err != nil {
		r.discard()
	}
	ended = true
	finishCredentialSpan(span, err)
	if err != nil {
		return nil, fence(nil, err)
	}
	if r.native != nil {
		// Synchronous telemetry can hold the same middleware-visible root.
		err = r.prepare()
	}
	if err = fence(r.out, err); err != nil {
		r.discard()
		return nil, err
	}
	return r.out, nil
}

func serverExpiryError(expiry *pb.Expiry, clock timeutil.Clock) error {
	e, valid := fromExpiry(expiry)
	if !valid {
		return classError(codes.DataLoss)
	}
	if at, finite := e.ExpiresAt(); finite && !at.After(clock.Now()) {
		return ErrLeaseExpired
	}
	return nil
}

// The wire scaffolding was just built by the SDK. Detach only the fields that
// the author could still own, and only after frame admission bounded the copy.
func detachNativeReply(out any) {
	switch r := out.(type) {
	case *pb.IssueResult:
		if issued := r.GetIssued(); issued != nil {
			m := issued.GetMaterial()
			m.Fields = cloneLeaseMaterial(m.GetFields())
			issued.IssuerPrivateState = bytes.Clone(issued.GetIssuerPrivateState())
			issued.RevocationHandle = bytes.Clone(issued.GetRevocationHandle())
		} else if pending := r.GetPending(); pending != nil {
			pending.Handle = bytes.Clone(pending.GetHandle())
		}
	case *pb.ImportDrafts:
		for _, draft := range r.GetCredentials() {
			m := draft.GetMaterial()
			m.Fields = cloneLeaseMaterial(m.GetFields())
		}
		for _, connection := range r.GetConnections() {
			connection.SlotDraftKeys = maps.Clone(connection.GetSlotDraftKeys())
		}
	}
}

// Only detached SDK-owned replies come here. Strings are immutable; discard
// their containers. The mutable material and sealed handles can also be zeroed
// in place. Never wipe the author's original buffers or the host's lease cache.
func wipeProtectedMessage(message any) {
	switch r := message.(type) {
	case *pb.IssueResult:
		Material(r.GetIssued().GetMaterial().GetFields()).Wipe()
		clear(r.GetIssued().GetIssuerPrivateState())
		clear(r.GetIssued().GetRevocationHandle())
		clear(r.GetPending().GetHandle())
	case *pb.ImportDrafts:
		for _, draft := range r.GetCredentials() {
			Material(draft.GetMaterial().GetFields()).Wipe()
		}
	case *pb.LeaseReply:
		e := r.GetEnvelope()
		l := Lease{Handle: e.GetLeaseHandle(), ParentLeases: e.GetParentLeases(), Material: r.GetMaterial().GetFields()}
		l.Wipe()
	}
	if m, ok := message.(proto.Message); ok && m.ProtoReflect().IsValid() {
		proto.Reset(m) // Drop immutable identifiers and dispositions; mutable bytes were erased above.
	}
}
