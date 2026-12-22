package credential

import (
	"bytes"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// HostService implements the protected callbacks on one bound plugin channel.
// Callbacks can run concurrently, including while the host awaits an outbound
// call to the same plugin. Never hold a lock needed by a callback across such
// a call. Authorize the process, binding, target and dependencies at each use;
// recheck after upstream work. The SDK's reference check is not a grant.
// Before exposing profile removal or replacement, revoke its refs and deny Get,
// Invalidate and Watch for them. Mint fresh reference bytes for every new
// installation, even for the same slot on the same bind. The SDK checks live
// references, not their history; it cannot enforce this host requirement.
// Contexts carry cancellation, deadlines and trace identity, not ambient values.
// Keep returned lease data immutable; the SDK detaches it before delivery.
//
// Get and Watch take the target the consumer reports it will send the credential
// to (see [WithTarget]): claims, or nil when the consumer reports none, when the
// reference is an issuer input, or when this bind did not negotiate
// credential.target.v1. The SDK has already checked them: at most 32 distinct
// [ClaimOrigin] claims in canonical form (see [Origin]), so compare them byte for
// byte. They are the plugin's own statement, never proof and never a grant. Compare
// them with the target the host authorized for this binding, as the host's policy
// requires, and never widen access from them. The slice is the host's.
type HostService interface {
	// Get returns the current authorized projection, not issuer-private state.
	// Its handle and each parent handle must differ from every active source
	// reference on this bind. A lease cannot be its own parent. A replacement
	// with a different handle or status requires a new revision. The returned
	// value stays the host's: the SDK reads it, sends copies and never retains,
	// mutates or wipes it, so a host may return bytes it still serves from a
	// cache. Implement LeaseReleaser to learn when the SDK has finished with it.
	Get(ctx context.Context, sourceRef []byte, target []Claim) (Lease, error)
	// Invalidate reports exactly the presented handle and revision. A stale
	// rejection must not evict a replacement. Never accept target response text.
	Invalidate(ctx context.Context, sourceRef, leaseHandle []byte, revision uint64, reason RejectionReason) error
	// Watch atomically subscribes and snapshots the current revision/status.
	// Return that snapshot separately from subsequent, strictly newer updates.
	// Recheck live authorization for each update. Replacing or withdrawing the
	// source cancels its subscription: end it with a gRPC PermissionDenied status.
	// The adapter forwards the class it is given, so ErrSourceRetired would reach
	// the plugin as FailedPrecondition, outside the pair its Source documents.
	// Both context cancellation and closing the returned stream must unblock Recv.
	// The SDK buffers at most eight waiting updates. Overflow stops upstream work and ends the RPC with
	// ResourceExhausted once any in-flight send unblocks. Resubscribe for a
	// new snapshot and Get the current material.
	Watch(ctx context.Context, sourceRef []byte, target []Claim) (Replacement, ReplacementStream, error)
	// Prompt presents a challenge only for this authorized interactive issue or
	// renewal. Constrain destinations and verify loopback state at presentation.
	// The host must mint a never-reused operation ID per attempt, including a resume.
	// Return a disposition, never answers, polling secrets or proof of sign-in.
	Prompt(ctx context.Context, operationID string, prompt Prompt) (PromptDisposition, error)
}

// LeaseReleaser is an optional interface of a HostService. It tells the host
// when the SDK has finished with a Lease that Get returned. The SDK cannot wipe
// that value itself: the host may have returned bytes it still serves from a
// cache, and a host cannot otherwise tell when the SDK is done with it.
//
// ReleaseLease is called exactly once for each Get that returned a nil error,
// with the Lease value Get returned (the same backing bytes), after the SDK's
// last read of it. The SDK has copied what it needs by then, so releasing,
// wiping or reusing the value changes nothing that is delivered. Every path ends
// in that one call: the reply is delivered, refused because the SDK does not
// accept the lease, withheld because the bind was fenced or the source was
// withdrawn while the handler ran, or the SDK fails internally. It runs before
// the reply is published, so a host cannot learn from it that delivery happened.
//
// A Get that returned an error is never released, and neither is a callback
// that was refused before it reached Get: the SDK took no value from the host.
// Wipe the value if Get returned a private copy; drop a pin or reference if it
// returned shared bytes. ReleaseLease runs on the goroutine that serves Get,
// with no lock of the SDK held, and may run concurrently with other callbacks.
// A panic in it fails the callback with an internal-class error, and the SDK
// withholds the reply and wipes its own copy.
//
// The SDK finds the hook by a type assertion on the value given to
// ServeCredentials. A wrapper around the service, such as a logging, metrics or
// authorization decorator, must implement ReleaseLease and forward it to the
// service it wraps; otherwise the hook is never called.
type LeaseReleaser interface {
	ReleaseLease(lease Lease)
}

// Lease is the host-authorized material projection for a single revision.
// Its bytes belong to the caller of Source.Get; a lease that a HostService
// returns from Get stays the host's (see LeaseReleaser). Keep handles, parents
// and all material off logs, profiles and UI paths. See Material for rendering
// limits.
type Lease struct {
	protectedRendering
	Type         string
	Issuer       IssuerRef
	Handle       []byte `json:"-"`
	Revision     uint64
	Expiry       Expiry
	RenewAfter   time.Time
	Renewable    bool
	MaxTTL       time.Duration
	Revocation   RevocationClass
	ParentLeases [][]byte `json:"-"`
	Material     Material `json:"-"`

	source  *sourceCursor
	receipt leaseReceipt
}

// Wipe clears the visible material, handle and parent bytes in place and
// resets the lease, including its source provenance. Use only after all
// borrowers finish. Independent copies cannot be erased by this method.
func (l *Lease) Wipe() {
	if l == nil {
		return
	}
	l.Material.Wipe()
	clear(l.Handle)
	for _, handle := range l.ParentLeases {
		clear(handle)
	}
	clear(l.ParentLeases)
	*l = Lease{}
}

// RejectionReason classifies evidence that the admitted target rejected this lease.
type RejectionReason string

// TargetRejected means the target rejected the presented credential, not a
// network failure, anonymous challenge or resource authorization denial.
const TargetRejected RejectionReason = "target-rejected"

// Replacement is a material-free notification. A revision change requires a new Get.
type Replacement struct {
	Revision uint64
	Status   ReplacementStatus
}

// ReplacementStatus describes a credential binding, not native connection readiness.
type ReplacementStatus string

// The complete v1 replacement status vocabulary. Unverified is not revoked.
const (
	StatusUnbound          ReplacementStatus = "UNBOUND"
	StatusIssuing          ReplacementStatus = "ISSUING"
	StatusActive           ReplacementStatus = "ACTIVE"
	StatusNeedsInteraction ReplacementStatus = "NEEDS_INTERACTION"
	StatusPendingApproval  ReplacementStatus = "PENDING_APPROVAL"
	StatusRefreshing       ReplacementStatus = "REFRESHING"
	StatusExpired          ReplacementStatus = "EXPIRED"
	StatusRevoking         ReplacementStatus = "REVOKING"
	StatusRevoked          ReplacementStatus = "REVOKED"
	StatusRevokeUnverified ReplacementStatus = "REVOKE_UNVERIFIED"
)

// ReplacementStream yields ordered notifications to one reader. Recv returns
// io.EOF only on clean completion. Close is idempotent, safe concurrently
// with Recv, and releases the subscription even if the reader stopped early.
type ReplacementStream interface {
	Recv() (Replacement, error)
	Close() error
}

// Prompt is one of the four v1 host challenges. Only a trusted host surface
// may present the permitted fields. Never log or serialize the challenge.
type Prompt interface{ kind() PromptKind }

// DeviceCodePrompt contains the user-facing code, never the issuer's polling secret.
// VerificationURIComplete is optional: the URI that already carries the code (RFC
// 8628 verification_uri_complete), on the origin of VerificationURI. A host opens
// it, and shows the code only for the person to compare; without it the person
// types the code at VerificationURI. A prompt whose two URIs are of different
// origins is refused with InvalidArgument, on the sender and on the host.
type DeviceCodePrompt struct {
	protectedRendering
	VerificationURI         string `json:"-"`
	UserCode                string `json:"-"`
	VerificationURIComplete string `json:"-"`
}

func (DeviceCodePrompt) kind() PromptKind { return KindDeviceCode }

// OpenURLPrompt binds sign-in at an authorized HTTPS origin to a host loopback session.
type OpenURLPrompt struct {
	protectedRendering
	AuthorizationURI string `json:"-"`
	LoopbackSession  string `json:"-"`
}

func (OpenURLPrompt) kind() PromptKind { return KindOpenURL }

// FormPrompt describes trusted-entry fields. It carries no defaults or answers,
// and no presentation: a plugin's text does not reach the host's trusted entry
// surface. A field with a Label, Help, Placeholder, Group, Default, Order or
// Choices is refused with InvalidArgument, on the sender before it is sent and on
// the host which receives it.
type FormPrompt struct {
	protectedRendering
	Fields []Field `json:"-"`
}

func (FormPrompt) kind() PromptKind { return KindFormMFA }

// ApprovalPendingPrompt indicates outstanding approval without disclosing a ticket.
type ApprovalPendingPrompt struct{ protectedRendering }

func (ApprovalPendingPrompt) kind() PromptKind { return KindApprovalPending }

// PromptDisposition acknowledges presentation only. No disposition grants authority.
type PromptDisposition string

// The complete v1 prompt dispositions. Denial and cancellation are not success.
const (
	PromptPresented PromptDisposition = "presented"
	PromptDenied    PromptDisposition = "denied"
	PromptCancelled PromptDisposition = "cancelled"
)

// Normalize only SDK variants. A typed nil or a foreign type embedding a
// variant is not a challenge, even if it promotes a nonempty kind method.
func promptValue(p Prompt) Prompt {
	switch v := p.(type) {
	case DeviceCodePrompt, OpenURLPrompt, FormPrompt, ApprovalPendingPrompt:
		return p
	case *DeviceCodePrompt:
		if v != nil {
			return *v
		}
	case *OpenURLPrompt:
		if v != nil {
			return *v
		}
	case *FormPrompt:
		if v != nil {
			return *v
		}
	case *ApprovalPendingPrompt:
		if v != nil {
			return *v
		}
	}
	return nil
}

func promptKind(p Prompt) PromptKind {
	if v := promptValue(p); v != nil {
		return v.kind()
	}
	return ""
}

func promptFrame(operation string, p Prompt) *pb.PromptRequest {
	r := &pb.PromptRequest{Version: contract.CredentialWire, OperationId: operation}
	switch v := promptValue(p).(type) {
	case DeviceCodePrompt:
		if !sameOrigin(v.VerificationURI, v.VerificationURIComplete) {
			return nil
		}
		r.Kind = &pb.PromptRequest_DeviceCode{DeviceCode: &pb.DeviceCode{
			VerificationUri: v.VerificationURI, UserCode: v.UserCode, VerificationUriComplete: v.VerificationURIComplete}}
	case OpenURLPrompt:
		r.Kind = &pb.PromptRequest_OpenUrl{OpenUrl: &pb.OpenURL{
			AuthorizationUri: v.AuthorizationURI, LoopbackSession: v.LoopbackSession}}
	case FormPrompt:
		if len(v.Fields) > cw.MaxMaterialFields || slices.ContainsFunc(v.Fields, Field.presents) {
			return nil
		}
		r.Kind = &pb.PromptRequest_FormMfa{FormMfa: &pb.Form{Fields: convertList(v.Fields, toField)}}
	case ApprovalPendingPrompt:
		r.Kind = &pb.PromptRequest_ApprovalPending{ApprovalPending: &pb.ApprovalPending{}}
	default:
		return nil
	}
	return r
}

// readPrompt consumes a byte-admitted request. In particular, wire admission
// checks HTTPS shape, control counts, field names and absence of extra data.
func readPrompt(r *pb.PromptRequest) (Prompt, error) {
	switch {
	case r.GetDeviceCode() != nil:
		v := r.GetDeviceCode()
		if !sameOrigin(v.GetVerificationUri(), v.GetVerificationUriComplete()) {
			return nil, classError(codes.InvalidArgument)
		}
		return DeviceCodePrompt{
			VerificationURI: v.GetVerificationUri(), UserCode: v.GetUserCode(),
			VerificationURIComplete: v.GetVerificationUriComplete(),
		}, nil
	case r.GetOpenUrl() != nil:
		v := r.GetOpenUrl()
		return OpenURLPrompt{AuthorizationURI: v.GetAuthorizationUri(), LoopbackSession: v.GetLoopbackSession()}, nil
	case r.GetFormMfa() != nil:
		if slices.ContainsFunc(r.GetFormMfa().GetFields(), fieldPresents) {
			return nil, classError(codes.InvalidArgument)
		}
		return FormPrompt{Fields: convertList(r.GetFormMfa().GetFields(), fromField)}, nil
	case r.GetApprovalPending() != nil:
		return ApprovalPendingPrompt{}, nil
	default:
		return nil, classError(codes.InvalidArgument)
	}
}

// sameOrigin reports whether the complete verification URI of a device-code
// prompt, when there is one, is on the origin of its verification URI: the same
// scheme, host and port, so that the address a host opens is the one it shows.
// Both are HTTPS on the wire, which admits nothing else.
func sameOrigin(verification, complete string) bool {
	if complete == "" {
		return true
	}
	a, errA := url.Parse(verification)
	b, errB := url.Parse(complete)
	return errA == nil && errB == nil && strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) && originPort(a) == originPort(b)
}

// originPort is the port of the origin of an HTTPS URL: the one it names, else
// 443, so that the default port written out and left out are one origin (RFC 6454).
func originPort(u *url.URL) string {
	if port := u.Port(); port != "" || !strings.EqualFold(u.Scheme, "https") {
		return port
	}
	return "443"
}

func cloneLeaseMaterial(m Material) Material {
	if m == nil {
		return nil
	}
	out := make(Material, len(m))
	for k, v := range m {
		out[k] = bytes.Clone(v)
	}
	return out
}

// A hint does not imply renewal. A finite TTL requires a finite expiry; a
// scheduling hint cannot extend it. Check the remaining TTL at receipt with
// the caller's clock, not here during representation conversion.
func leaseTimingOK(expiry Expiry, hint time.Time, maxTTL time.Duration) bool {
	at, finite := expiry.ExpiresAt()
	return maxTTL >= 0 && (maxTTL == 0 || finite) && (!finite || hint.IsZero() || !hint.After(at))
}

// Admit the host's result before copying any protected bytes. Nothing in the
// completed protobuf shares mutable storage with the host or its lease cache.
func leaseFrame(l Lease) *pb.LeaseReply {
	if len(l.Material) > cw.MaxMaterialFields || len(l.ParentLeases) > cw.MaxParentLeases ||
		!leaseTimingOK(l.Expiry, l.RenewAfter, l.MaxTTL) {
		return nil
	}
	e := &pb.Envelope{TypeId: l.Type, Issuer: &pb.IssuerRef{Plugin: l.Issuer.Plugin, Issuer: l.Issuer.Issuer},
		LeaseHandle: l.Handle, Revision: l.Revision, Expiry: toExpiry(l.Expiry), Renewable: l.Renewable,
		MaxTtl: duration(l.MaxTTL), RevocationClass: string(l.Revocation), ParentLeases: l.ParentLeases,
		DeliveryMode: "material"}
	if !l.RenewAfter.IsZero() {
		e.RenewAfter = timestamppb.New(l.RenewAfter)
	}
	out := &pb.LeaseReply{Version: contract.CredentialWire, Envelope: e, Material: &pb.Material{Fields: l.Material}}
	if !admitFrame(out) {
		return nil
	}
	e.LeaseHandle = bytes.Clone(l.Handle)
	e.ParentLeases = convertList(l.ParentLeases, bytes.Clone)
	out.Material.Fields = cloneLeaseMaterial(l.Material)
	return out
}

// Reading timing constraints never takes ownership of the envelope. Both the
// sender and receiver reject a hint or TTL they cannot represent exactly.
func readLeaseTiming(e *pb.Envelope) (Expiry, time.Time, time.Duration, bool) {
	expiry, valid := fromExpiry(e.GetExpiry())
	var hint time.Time
	if h := e.GetRenewAfter(); h != nil {
		hint = h.AsTime()
		if !h.IsValid() || hint.IsZero() {
			return Expiry{}, time.Time{}, 0, false
		}
	}
	ttl, ok := readDuration(e.GetMaxTtl())
	return expiry, hint, ttl, valid && ok && leaseTimingOK(expiry, hint, ttl)
}

// readLease converts an independently byte-admitted reply. Do not discard a
// delivery constraint or silently saturate a protobuf TTL to a Go duration.
// Transfer the fresh decoder-owned bytes rather than retaining a second copy.
func readLease(r *pb.LeaseReply) (Lease, error) {
	e := r.GetEnvelope()
	if r.GetVersion() != contract.CredentialWire || r.GetMaterial() == nil || e.GetDeliveryMode() != "material" ||
		e.GrantId != nil || len(e.GetPrincipalChain()) != 0 || e.Tenant != nil || len(e.GetScope()) != 0 ||
		e.GetHolderBinding() != nil {
		return Lease{}, classError(codes.DataLoss)
	}
	expiry, hint, ttl, ok := readLeaseTiming(e)
	if !ok {
		return Lease{}, classError(codes.DataLoss)
	}
	l := Lease{
		Type: e.GetTypeId(), Issuer: IssuerRef{Plugin: e.GetIssuer().GetPlugin(), Issuer: e.GetIssuer().GetIssuer()},
		Handle: e.GetLeaseHandle(), Revision: e.GetRevision(), Expiry: expiry, RenewAfter: hint,
		Renewable: e.GetRenewable(), MaxTTL: ttl, Revocation: RevocationClass(e.GetRevocationClass()),
		ParentLeases: e.GetParentLeases(), Material: r.GetMaterial().GetFields()}
	e.LeaseHandle, e.ParentLeases, r.Material.Fields = nil, nil, nil
	return l, nil
}
