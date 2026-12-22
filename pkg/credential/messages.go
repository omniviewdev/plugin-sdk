package credential

import (
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// convertList is used only after bounding the native list or admitting the wire frame.
func convertList[A, B any](src []A, convert func(A) B) []B {
	if len(src) == 0 {
		return nil
	}
	out := make([]B, len(src))
	for i, v := range src {
		out[i] = convert(v)
	}
	return out
}

func versionFrame() *pb.Version { return &pb.Version{Version: contract.CredentialWire} }
func offered(f []protocol.Feature) []string {
	return convertList(f, func(v protocol.Feature) string { return string(v) })
}
func features(f []string) []protocol.Feature {
	return convertList(f, func(v string) protocol.Feature { return protocol.Feature(v) })
}
func duration(d time.Duration) *durationpb.Duration {
	if d == 0 {
		return nil
	}
	return durationpb.New(d)
}

// AsDuration saturates when protobuf's range exceeds Go's. Do not rewrite a
// TTL or retry interval: reject a value that cannot be exactly represented.
func readDuration(d *durationpb.Duration) (time.Duration, bool) {
	if d == nil {
		return 0, true
	}
	v := d.AsDuration()
	return v, v > 0 && int64(v/time.Second) == d.GetSeconds() && int32(v%time.Second) == d.GetNanos()
}

func toClaim(c Claim) *pb.Claim   { return &pb.Claim{Kind: c.Kind, Value: c.Value} }
func fromClaim(c *pb.Claim) Claim { return Claim{Kind: c.GetKind(), Value: c.GetValue()} }

func toMetadata(m Metadata) *pb.Metadata {
	if len(m.TargetClaims) > cw.MaxClaims {
		return nil // A missing required metadata message fails admission.
	}
	out := &pb.Metadata{TypeId: m.Type, IdentityLabel: m.IdentityLabel, Provenance: m.Provenance,
		TargetClaims: convertList(m.TargetClaims, toClaim)}
	if tier := m.PrivilegeTier; tier != nil {
		out.PrivilegeTier = &pb.PrivilegeTier{Scale: tier.Scale, Ordinal: tier.Ordinal}
	}
	return out
}

func fromMetadata(m *pb.Metadata) Metadata {
	out := Metadata{Type: m.GetTypeId(), IdentityLabel: m.GetIdentityLabel(), Provenance: m.GetProvenance(),
		TargetClaims: convertList(m.GetTargetClaims(), fromClaim)}
	if tier := m.GetPrivilegeTier(); tier != nil {
		out.PrivilegeTier = &PrivilegeTier{Scale: tier.GetScale(), Ordinal: tier.GetOrdinal()}
	}
	return out
}

func toCandidate(c Candidate) *pb.Candidate {
	return &pb.Candidate{IssuerKey: c.Key, Metadata: toMetadata(c.Metadata)}
}
func fromCandidate(c *pb.Candidate) Candidate {
	return Candidate{Key: c.GetIssuerKey(), Metadata: fromMetadata(c.GetMetadata())}
}

func toDraft(d CredentialDraft) *pb.CredentialDraft {
	return &pb.CredentialDraft{LocalKey: d.Key, Metadata: toMetadata(d.Metadata),
		Material: &pb.Material{Fields: d.Material}}
}
func fromDraft(d *pb.CredentialDraft) CredentialDraft {
	return CredentialDraft{Key: d.GetLocalKey(), Metadata: fromMetadata(d.GetMetadata()),
		Material: d.GetMaterial().GetFields()}
}
func toConnection(d ConnectionDraft) *pb.ConnectionDraft {
	return &pb.ConnectionDraft{Plugin: d.Plugin, Label: d.Label, Endpoint: d.Endpoint, SlotDraftKeys: d.Slots}
}
func fromConnection(d *pb.ConnectionDraft) ConnectionDraft {
	return ConnectionDraft{Plugin: d.GetPlugin(), Label: d.GetLabel(), Endpoint: d.GetEndpoint(),
		Slots: d.GetSlotDraftKeys()}
}

func toOperation(r LeaseOperation) *pb.LeaseOperation {
	return &pb.LeaseOperation{Version: contract.CredentialWire, IssuerId: r.IssuerID, OperationId: r.OperationID,
		LeaseHandle: r.LeaseHandle, Revision: r.Revision, IssuerPrivateState: r.IssuerPrivateState,
		Silent: r.Silent, MaxTtl: duration(r.MaxTTL), PendingHandle: r.PendingHandle,
		RevocationHandle: r.RevocationHandle}
}
func fromOperation(r *pb.LeaseOperation) (LeaseOperation, error) {
	ttl, ok := readDuration(r.GetMaxTtl())
	if !ok {
		return LeaseOperation{}, classError(codes.InvalidArgument)
	}
	return LeaseOperation{IssuerID: r.GetIssuerId(), OperationID: r.GetOperationId(), LeaseHandle: r.GetLeaseHandle(),
		Revision: r.GetRevision(), IssuerPrivateState: r.GetIssuerPrivateState(), Silent: r.GetSilent(),
		PendingHandle: r.GetPendingHandle(), ProtectedPromptAnswer: r.GetProtectedPromptAnswer(), MaxTTL: ttl,
		RevocationHandle: r.GetRevocationHandle()}, nil
}

// admitsParameters checks the values of an Issue request against the issuer's
// declared parameters, as both peers do: every name is declared, every required
// parameter is present, and each value is nonempty, one line of printable text
// and within the limit. It never says which name or value failed.
func admitsParameters[V ~string | ~[]byte](d *pb.Issuer, values map[string]V) bool {
	declared := d.GetParameters()
	if len(values) > len(declared) {
		return false
	}
	found := 0
	for _, f := range declared {
		v, present := values[f.GetName()]
		if !present {
			if f.GetRequired() {
				return false
			}
			continue
		}
		found++
		if len(v) == 0 || len(v) > cw.MaxParameterBytes || !cw.ValidText(string(v)) {
			return false
		}
	}
	return found == len(values)
}

// issueParameters admits the parameters an Issue request carries and returns the
// author's copy; nil when it carries none.
func issueParameters(d *pb.Issuer, r *pb.IssueRequest) (map[string]string, error) {
	fields := r.GetParameters().GetFields()
	if !admitsParameters(d, fields) {
		return nil, classError(codes.InvalidArgument)
	}
	var out map[string]string
	if len(fields) != 0 {
		out = make(map[string]string, len(fields))
		for name, v := range fields {
			out[name] = string(v)
		}
	}
	return out, nil
}

// parameterFrame is the wire form of an Issue request's parameter values. With
// none it is nil: an empty message would still be a field that a peer which
// predates parameters refuses.
func parameterFrame(values map[string]string) *pb.Material {
	if len(values) == 0 {
		return nil
	}
	fields := make(map[string][]byte, len(values))
	for name, v := range values {
		fields[name] = []byte(v)
	}
	return &pb.Material{Fields: fields}
}

func toExpiry(e Expiry) *pb.Expiry {
	if at, ok := e.ExpiresAt(); ok {
		return &pb.Expiry{Kind: &pb.Expiry_ExpiresAt{ExpiresAt: timestamppb.New(at)}}
	}
	switch {
	case e.IsStatic():
		return &pb.Expiry{Kind: &pb.Expiry_StaticExpiry{StaticExpiry: &emptypb.Empty{}}}
	case e.IsUnknownUntilRejected():
		return &pb.Expiry{Kind: &pb.Expiry_UnknownUntilRejected{UnknownUntilRejected: &emptypb.Empty{}}}
	default:
		return nil
	}
}

func fromExpiry(e *pb.Expiry) (Expiry, bool) {
	switch k := e.GetKind().(type) {
	case *pb.Expiry_ExpiresAt:
		if k.ExpiresAt != nil && k.ExpiresAt.IsValid() {
			return Until(k.ExpiresAt.AsTime()), true
		}
	case *pb.Expiry_StaticExpiry:
		return Static(), k.StaticExpiry != nil
	case *pb.Expiry_UnknownUntilRejected:
		return UnknownUntilRejected(), k.UnknownUntilRejected != nil
	}
	return Expiry{}, false
}

// issuedFrame is the frame of an issued lease whose audience and revocation statement withAgreement
// already settled: at most 32 claims, and a handle of at most 512 bytes or the statement that the
// lease is unrevocable, and none of them toward a host which did not negotiate the feature.
func issuedFrame(v IssuedLease) *pb.IssueResult {
	p := &pb.Issued{Material: &pb.Material{Fields: v.Material}, Expiry: toExpiry(v.Expiry), Renewable: v.Renewable,
		IssuerPrivateState: v.IssuerPrivateState, MaxTtl: duration(v.MaxTTL), Target: convertList(v.Target, toClaim),
		RevocationHandle: v.RevocationHandle, Unrevocable: v.Unrevocable}
	if !v.RenewAfter.IsZero() {
		p.RenewAfter = timestamppb.New(v.RenewAfter)
	}
	return &pb.IssueResult{Version: contract.CredentialWire, Outcome: &pb.IssueResult_Issued{Issued: p}}
}

func pendingFrame(p Pending) *pb.IssueResult {
	return &pb.IssueResult{Version: contract.CredentialWire, Outcome: &pb.IssueResult_Pending{Pending: &pb.Pending{
		Handle: p.Handle, RetryAfter: duration(p.RetryAfter)}}}
}

func resultFrame(result IssueResult) *pb.IssueResult {
	switch v := result.(type) {
	case IssuedLease:
		return issuedFrame(v)
	case *IssuedLease:
		if v != nil {
			return issuedFrame(*v)
		}
	case Pending:
		return pendingFrame(v)
	case *Pending:
		if v != nil {
			return pendingFrame(*v)
		}
	}
	return nil
}

// readResult checks the producer's declared schema and any requested or issuer
// TTL. The plugin measures TTL from request receipt, before issuer work. The
// host's authoritative remaining-TTL check uses response receipt for start and now.
// It never clamps a result or treats an unbounded expiry as a finite lease.
// handle is whether the peers negotiated credential.revocation-handle.v1: a lease of an issuer
// which declares revocation then states either a revocation handle, which holds no secret of the
// lease's own material, or that it is unrevocable, and any other lease states neither.
func readResult(
	m *Manager, issuer *pb.Issuer, r *pb.IssueResult, start, now time.Time, ttl time.Duration, handle bool,
) (IssueResult, error) {
	if p := r.GetPending(); p != nil {
		after, ok := readDuration(p.GetRetryAfter())
		if !ok || after == 0 || len(p.GetHandle()) == 0 || len(p.GetHandle()) > cw.MaxPendingBytes {
			return nil, classError(codes.DataLoss)
		}
		return Pending{Handle: p.GetHandle(), RetryAfter: after}, nil
	}
	i := r.GetIssued()
	if i == nil || i.GetMaterial() == nil || i.GetRenewable() && !issuer.GetRenews() ||
		len(i.GetIssuerPrivateState()) > cw.MaxPrivateStateBytes ||
		!admitsRevocationState(issuer, handle, i.GetRevocationHandle(), i.GetUnrevocable()) ||
		m.checkMaterial(issuer.GetProduces(), i.GetMaterial().GetFields()) != nil ||
		m.handleHoldsSecret(issuer.GetProduces(), i.GetMaterial().GetFields(), i.GetRevocationHandle()) {
		return nil, classError(codes.DataLoss)
	}
	expiry, ok := fromExpiry(i.GetExpiry())
	if !ok {
		return nil, classError(codes.DataLoss)
	}
	maxTTL, ok := readDuration(i.GetMaxTtl())
	at, finite := expiry.ExpiresAt()
	if !ok || finite && !at.After(now) || ttl > 0 && (!finite || at.After(start.Add(ttl)) || maxTTL > ttl) ||
		maxTTL > 0 && (!finite || at.After(start.Add(maxTTL))) {
		return nil, classError(codes.DataLoss)
	}
	v := Issued(i.GetMaterial().GetFields(), expiry)
	v.Renewable, v.MaxTTL, v.IssuerPrivateState = i.GetRenewable(), maxTTL, i.GetIssuerPrivateState()
	v.RevocationHandle, v.Unrevocable = i.GetRevocationHandle(), i.GetUnrevocable()
	v.Target = convertList(i.GetTarget(), fromClaim)
	if !admitsTarget(v.Target) {
		return nil, classError(codes.DataLoss) // An audience of a kind or spelling the peers do not admit.
	}
	if hint := i.GetRenewAfter(); hint != nil {
		v.RenewAfter = hint.AsTime()
	}
	return v, nil
}
