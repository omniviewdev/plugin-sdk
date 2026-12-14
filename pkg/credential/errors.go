package credential

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// RequirementError is an actionable credential failure, never provider prose. Use
// errors.Is on a host error. Use FailureError when a slot or suggestion is needed.
type RequirementError uint8

const (
	// ErrInteractionRequired requests sign-in; no slot means the issuer itself.
	ErrInteractionRequired RequirementError = iota + 1
	// ErrCredentialRequired requires an eligible binding. Always name its slot in FailureError.
	ErrCredentialRequired
	// ErrAccessRequired means a grant or approval is needed. A suggestion grants nothing.
	ErrAccessRequired
)

// Error returns the fixed credential reason, never a provider message.
func (k RequirementError) Error() string {
	switch k {
	case ErrInteractionRequired:
		return cw.ReauthenticationRequired
	case ErrCredentialRequired:
		return cw.CredentialRequired
	case ErrAccessRequired:
		return cw.AccessRequired
	default:
		return "invalid credential failure"
	}
}

// IssuerRef suggests a declared issuer. Both names are public identifiers;
// the host must verify the suggestion independently before presenting it.
type IssuerRef struct{ Plugin, Issuer string }

// FailureError carries only a reviewed reason. A named slot must be an input
// in the affected issuer's Requires declaration. An undeclared slot makes the
// whole detail inadmissible; it never redirects the failure to the issuer itself.
// Only ErrAccessRequired may suggest an issuer; that suggestion is not
// authority. Never place provider text, material or opaque handles here.
type FailureError struct {
	Kind            RequirementError
	Slot            string
	SuggestedIssuer *IssuerRef
}

// Error returns only the fixed reason.
func (e *FailureError) Error() string {
	if e == nil {
		return RequirementError(0).Error()
	}
	return e.Kind.Error()
}

// Unwrap allows errors.Is to match the reason even when a slot is present.
func (e *FailureError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Kind
}

// GRPCStatus reports only the admitted class. Peer text is never retained.
func (e *FailureError) GRPCStatus() *status.Status {
	if e == nil {
		return status.New(codes.Internal, "")
	}
	return status.New(e.Kind.grpcCode(), "")
}

func (k RequirementError) grpcCode() codes.Code {
	switch k {
	case ErrAccessRequired:
		return codes.PermissionDenied
	case ErrInteractionRequired, ErrCredentialRequired:
		return codes.Unauthenticated
	default:
		return codes.Internal
	}
}

// ErrInvalidMaterial rejects a schema value or import document without naming it.
var ErrInvalidMaterial = errors.New("invalid credential material")

// ErrInvalidParameters rejects issuer parameter values without naming them: an
// undeclared name, a missing required parameter or a value that is empty, over
// its limit or not one line of printable text. An issuer may return it for a
// combination of values it cannot accept.
var ErrInvalidParameters = errors.New("invalid credential issuer parameters")

// errInvalidAudience is why Issue or Renew fails, toward a host which negotiated credential.audience.v1,
// when IssuedLease.Target is not one the peers admit: more than 32 claims, a repeated claim, a kind other
// than [ClaimOrigin] or a value which is not an origin in canonical form (see [Origin]). It is not
// exported because no one can match it: the SDK raises it after the issuer returned, and nothing but the
// class crosses to the host, which receives DataLoss, the class it gives a reply it cannot accept. The
// plugin refuses every other lease it will not deliver with the same class. Toward any other host the
// audience is omitted, whatever it holds, and the issuance proceeds.
var errInvalidAudience = errors.New("invalid credential audience")

// errInvalidRevocationHandle is why Issue or Renew fails, toward a host which negotiated
// credential.revocation-handle.v1, when an issued lease does not say how it is revoked in the way the peers
// admit: an issuer which declares revocation returned neither a handle nor IssuedLease.Unrevocable, both, or
// a handle over 512 bytes, or an issuer which does not returned either. It is not exported for the reason
// errInvalidAudience is not: the SDK raises it after the issuer returned, and nothing but the DataLoss class
// crosses to the host. Toward any other host both are omitted, whatever they hold, and the issuance proceeds.
var errInvalidRevocationHandle = errors.New("invalid credential revocation handle")

// ProviderError discards the native error and all its text and details. It
// preserves cancellation, deadlines and non-OK gRPC classes. Unclassified
// provider failures become Internal. Nil remains nil.
func ProviderError(err error) error {
	if err == nil {
		return nil
	}
	return classError(errorClass(err))
}

type classError codes.Code

func (e classError) Error() string              { return codes.Code(e).String() }
func (e classError) GRPCStatus() *status.Status { return status.New(codes.Code(e), "") }
func (e classError) Is(target error) bool {
	return e == classError(codes.Canceled) && target == context.Canceled ||
		e == classError(codes.DeadlineExceeded) && target == context.DeadlineExceeded
}

func errorClass(err error) codes.Code {
	if code := contextClass(err); code != codes.OK {
		return code
	}
	return providerClass(err)
}

func contextClass(err error) codes.Code {
	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	default:
		return codes.OK
	}
}

func providerClass(err error) codes.Code {
	if errors.Is(err, ErrInvalidMaterial) || errors.Is(err, ErrInvalidParameters) {
		return codes.InvalidArgument
	}
	if errors.Is(err, errInvalidAudience) || errors.Is(err, errInvalidRevocationHandle) {
		return codes.DataLoss
	}
	// Do not invoke err.Error(), including indirectly via status.FromError on
	// a wrapped peer error: it may format protected material or native text.
	if s := firstProviderStatus(err); s != nil {
		if c := s.GRPCStatus().Code(); c > codes.OK && c <= codes.Unauthenticated {
			return c
		}
	}
	return codes.Internal
}

// Keep the anonymous interface's identity for providers with a custom As method.
type grpcStatusProvider = interface{ GRPCStatus() *status.Status }

// Follow errors.As order, but do not let a typed-nil failure mask a sibling.
func firstProviderStatus(err error) grpcStatusProvider {
	for ; err != nil; err = errors.Unwrap(err) {
		if s := nodeProviderStatus(err); s != nil && s != (*FailureError)(nil) {
			return s
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				if s := firstProviderStatus(child); s != nil {
					return s
				}
			}
			break
		}
	}
	return nil
}

func nodeProviderStatus(err error) grpcStatusProvider {
	if s, ok := err.(grpcStatusProvider); ok {
		return s
	}
	if as, ok := err.(interface{ As(any) bool }); ok {
		var s grpcStatusProvider
		if as.As(&s) {
			return s
		}
	}
	return nil
}

// Only an input of the issuer named in this request can be its affected slot.
// Type and metadata calls without an issuer have no such inputs.
func requestIssuer(m *Manager, req any) *pb.Issuer {
	r, ok := req.(interface{ GetIssuerId() string })
	if !ok || m == nil {
		return nil
	}
	return m.issuerDeclaration(r.GetIssuerId())
}

// An absent optional slot targets the issuer itself, never a fallback for an
// explicit target. Check the original slot without rewriting it on either side.
func (k RequirementError) admitsSlot(inputs []*pb.Slot, slot string) bool {
	if slot == "" {
		return k != ErrCredentialRequired
	}
	for _, input := range inputs {
		if input.GetName() == slot {
			return true
		}
	}
	return false
}

// Copy the complete target by value so two independent errors can be compared
// without trusting pointer identity or mixing a reason with a sibling's fields.
type failureTarget struct {
	slot      string
	issuer    IssuerRef
	suggested bool
}

// Only this service's own encoder can produce a status with details.
type classifiedError struct {
	s      *status.Status
	kind   RequirementError
	target failureTarget
}

func (e classifiedError) Error() string              { return e.s.Code().String() }
func (e classifiedError) GRPCStatus() *status.Status { return e.s }

type failureChoice struct {
	kind      RequirementError
	target    failureTarget
	cached    *status.Status
	interrupt codes.Code
	found     bool
	ambiguous bool
}

func (c *failureChoice) add(kind RequirementError, target failureTarget, cached *status.Status) {
	if !c.found {
		c.kind, c.target, c.cached, c.found = kind, target, cached, true
		return
	}
	c.ambiguous = c.ambiguous || c.kind != kind || c.target != target
}

// Stop at each complete instruction; FailureError.Unwrap is for errors.Is,
// not a second instruction. A conflicting branch leaves only the gRPC class.
func (c *failureChoice) takeAction(err error) bool {
	switch e := err.(type) { //nolint:errorlint // errors.As would cross join boundaries.
	case *FailureError:
		if e == nil {
			return true // No instruction on this branch.
		}
		target := failureTarget{slot: e.Slot}
		if i := e.SuggestedIssuer; i != nil {
			target.issuer, target.suggested = *i, true
		}
		c.add(e.Kind, target, nil)
	case RequirementError:
		if e == ErrCredentialRequired { // The bare sentinel is an invalid local instruction.
			e = 0
		}
		c.add(e, failureTarget{}, nil)
	case classifiedError:
		c.add(e.kind, e.target, e.s)
	default:
		return false
	}
	return true
}

func (c *failureChoice) collect(err error) {
	for ; err != nil && !c.takeAction(err); err = errors.Unwrap(err) {
		// A provider can also express interruption as a native gRPC status,
		// including in a branch after two already-conflicting instructions.
		if s, ok := err.(grpcStatusProvider); ok {
			code := s.GRPCStatus().Code()
			if code == codes.Canceled || code == codes.DeadlineExceeded && c.interrupt == codes.OK {
				c.interrupt = code
			}
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				c.collect(child)
			}
			return
		}
	}
}

func serverError(err error, inputs []*pb.Slot) error {
	switch e := err.(type) { //nolint:errorlint // Only an unwrapped SDK class is already sanitized.
	case nil:
		return nil
	case classError:
		if e <= classError(codes.OK) || e > classError(codes.Unauthenticated) {
			return classError(codes.Internal)
		}
		return e
	}
	if code := contextClass(err); code != codes.OK {
		return classError(code)
	}
	var choice failureChoice
	choice.collect(err)
	if choice.interrupt != codes.OK {
		return classError(choice.interrupt)
	}
	if !choice.found || choice.ambiguous {
		return classError(providerClass(err))
	}
	return choice.encode(inputs)
}

func (c *failureChoice) encode(inputs []*pb.Slot) error {
	if c.kind == 0 {
		return classError(codes.Internal)
	}
	target := c.target
	if !c.kind.admitsSlot(inputs, target.slot) {
		return classError(c.kind.grpcCode())
	}
	// The outer middleware normally returns exactly the inner sanitized error.
	// Reuse its encoding only if the actual request still admits its target.
	s := c.cached
	if s == nil {
		f := &pb.CredentialFailure{Code: c.kind.Error(), Slot: target.slot}
		if target.suggested {
			f.SuggestedIssuer = &pb.IssuerRef{Plugin: target.issuer.Plugin, Issuer: target.issuer.Issuer}
		}
		s = status.Convert(rp.CredentialRPCError(f))
		if s.Code() == codes.Internal {
			return classError(codes.Internal)
		}
	}
	return classifiedError{s: s, kind: c.kind, target: target}
}

// The same call's original trailer has already passed raw admission. It cannot
// add an input to the host's independently pinned declaration.
func admittedFailure(f *pb.CredentialFailure, inputs []*pb.Slot) error {
	var kind RequirementError
	switch f.GetCode() {
	case cw.ReauthenticationRequired:
		kind = ErrInteractionRequired
	case cw.CredentialRequired:
		kind = ErrCredentialRequired
	case cw.AccessRequired:
		kind = ErrAccessRequired
	default:
		return classError(codes.Internal)
	}
	slot := f.GetSlot()
	if !kind.admitsSlot(inputs, slot) {
		return classError(kind.grpcCode())
	}
	e := &FailureError{Kind: kind, Slot: slot}
	if i := f.GetSuggestedIssuer(); i != nil {
		e.SuggestedIssuer = &IssuerRef{Plugin: i.GetPlugin(), Issuer: i.GetIssuer()}
	}
	return e
}
