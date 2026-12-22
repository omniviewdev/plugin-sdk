package credential

import (
	"context"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func (s *pluginServer) Negotiate(_ context.Context, r *pb.Features) (*pb.Features, error) {
	offer := features(r.GetFeatures())
	local := s.manager.advertise(offer)
	agreed, err := protocol.Negotiate(contract.CredentialWire, r.GetVersion(), local, offer, nil)
	if err != nil {
		return nil, classError(codes.FailedPrecondition)
	}
	// Commit the intersection but advertise all available roles, and the extensions the
	// host offered: the host computes the same intersection from its offer without
	// trusting ours, and a host which predates an extension is never told its name.
	if err = s.agreement.install(agreed); err != nil {
		return nil, err
	}
	return &pb.Features{Version: contract.CredentialWire, Features: offered(local)}, nil
}

// Declarations are shown only to a host that negotiated every extension they
// use: it cannot read a parameter or the AWS type ID without one, and the pin
// it takes of the inventory is for good. Presentation and the sign-in of an
// issuer are no such extension: a host which did not negotiate
// credential.presentation.v1, or credential.prompt.v1, is shown the same
// declarations without them, exactly what a plugin built before them declared,
// so neither decides whether a plugin loads.
func (s *pluginServer) Declarations(context.Context, *pb.Version) (*pb.Inventory, error) {
	agreed := s.agreement.snapshot()
	if !s.manager.usableWith(agreed) {
		return nil, classError(codes.FailedPrecondition)
	}
	return s.manager.shownTo(agreed), nil
}

func (s *pluginServer) Validate(ctx context.Context, r *pb.TypedMaterial) (*pb.Version, error) {
	if s.manager.typeDeclaration(r.GetTypeId()) == nil {
		return nil, classError(codes.NotFound)
	}
	if err := s.manager.validate(ctx, r.GetTypeId(), r.GetMaterial().GetFields()); err != nil {
		return nil, err
	}
	return versionFrame(), nil
}

func (s *pluginServer) Describe(ctx context.Context, r *pb.TypedMaterial) (*pb.Description, error) {
	id := r.GetTypeId()
	typ, ok := s.manager.types[id]
	if !ok {
		return nil, classError(codes.NotFound)
	}
	if typ.Describe == nil {
		return nil, classError(codes.Unimplemented)
	}
	m := Material(r.GetMaterial().GetFields())
	if s.manager.checkMaterial(id, m) != nil {
		return nil, ErrInvalidMaterial
	}
	if err := checkProtectedDispatch(ctx); err != nil {
		return nil, err
	}
	meta, err := typ.Describe(ctx, m)
	if err != nil {
		return nil, err
	}
	if meta.Type != id {
		return nil, classError(codes.Internal)
	}
	return &pb.Description{Version: contract.CredentialWire, Metadata: toMetadata(meta)}, nil
}

func (s *pluginServer) Import(ctx context.Context, r *pb.ImportRequest) (*pb.ImportDrafts, error) {
	typ, ok := s.manager.types[r.GetTypeId()]
	if !ok {
		return nil, classError(codes.NotFound)
	}
	if typ.Import == nil {
		return nil, classError(codes.Unimplemented)
	}
	req := ImportRequest{Type: typ.ID, Document: r.GetDocument()}
	if err := checkProtectedDispatch(ctx); err != nil {
		return nil, err
	}
	result, err := typ.Import(ctx, req)
	if err != nil {
		return nil, err
	}
	if len(result.Credentials) > cw.MaxImportDrafts || len(result.Connections) > cw.MaxImportDrafts {
		return nil, classError(codes.Internal)
	}
	for _, draft := range result.Credentials {
		if s.manager.checkMaterial(draft.Metadata.Type, draft.Material) != nil {
			return nil, classError(codes.Internal)
		}
		if draft.Metadata.Type == cw.AWSCredentials && !s.agreement.has(protocol.FeatureAWSCredentials) {
			return nil, classError(codes.Internal) // The host cannot read the type ID.
		}
	}
	for _, conn := range result.Connections {
		if len(conn.Slots) > cw.MaxSlots {
			return nil, classError(codes.Internal)
		}
	}
	return &pb.ImportDrafts{Version: contract.CredentialWire, Credentials: convertList(result.Credentials, toDraft),
		Connections: convertList(result.Connections, toConnection)}, nil
}

func (s *pluginServer) Discover(ctx context.Context, r *pb.DiscoveryRequest) (*pb.Candidates, error) {
	issuer, ok := s.manager.issuers[r.GetIssuerId()]
	if !ok {
		return nil, classError(codes.NotFound)
	}
	if err := s.issuerAgreed(s.manager.issuerDeclaration(issuer.ID)); err != nil {
		return nil, err
	}
	candidates, err := issuer.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if len(candidates) > cw.MaxCandidates {
		return nil, classError(codes.DataLoss)
	}
	for _, c := range candidates {
		if c.Metadata.Type != issuer.Produces {
			return nil, classError(codes.DataLoss)
		}
	}
	return &pb.Candidates{Version: contract.CredentialWire, Candidates: convertList(candidates, toCandidate)}, nil
}

func issuerNeedsHost(d *pb.Issuer) bool {
	return len(d.GetRequires()) != 0 || len(d.GetInteractionKinds()) != 0
}

// An issuer whose output or an input is the AWS type is not served to a peer
// that did not negotiate the type: it could not read the ID in its replies.
func (s *pluginServer) issuerAgreed(d *pb.Issuer) error {
	usesAWS := d.GetProduces() == cw.AWSCredentials || slices.ContainsFunc(d.GetRequires(), func(slot *pb.Slot) bool {
		return slices.Contains(slot.GetAccepts(), cw.AWSCredentials)
	})
	if usesAWS && !s.agreement.has(protocol.FeatureAWSCredentials) {
		return classError(codes.FailedPrecondition)
	}
	return nil
}

func (s *pluginServer) Issue(ctx context.Context, r *pb.IssueRequest) (*pb.IssueResult, error) {
	d := s.manager.issuerDeclaration(r.GetIssuerId())
	if d == nil {
		return nil, classError(codes.NotFound)
	}
	if err := s.issuerAgreed(d); err != nil {
		return nil, err
	}
	ttl, ok := readDuration(r.GetMaxTtl())
	if !ok {
		return nil, classError(codes.InvalidArgument)
	}
	parameters, err := issueParameters(d, r)
	if err != nil {
		return nil, err
	}
	callbacks, err := s.issuerCallbacks(ctx, d, r)
	if err != nil {
		return nil, err
	}
	req := IssueRequest{callbacks: callbacks, IssuerID: d.GetId(), CandidateKey: r.GetCandidateKey(),
		OperationID: r.GetOperationId(), Silent: r.GetSilent(), PendingHandle: r.GetPendingHandle(),
		ProtectedPromptAnswer: r.GetProtectedPromptAnswer(), Target: convertList(r.GetTarget(), fromClaim),
		Parameters: parameters, MaxTTL: ttl}
	return issueReply(callbacks.invoke(func() (IssueResult, error) {
		result, issueErr := s.manager.issuers[d.GetId()].Issue(ctx, req)
		return s.withAgreement(d, result, issueErr)
	}))
}

func (s *pluginServer) Renew(ctx context.Context, r *pb.LeaseOperation) (*pb.IssueResult, error) {
	d := s.manager.issuerDeclaration(r.GetIssuerId())
	if d == nil {
		return nil, classError(codes.NotFound)
	}
	if !d.GetRenews() {
		return nil, classError(codes.Unimplemented)
	}
	if err := s.issuerAgreed(d); err != nil {
		return nil, err
	}
	op, err := fromOperation(r)
	if err != nil {
		return nil, err
	}
	op.callbacks, err = s.issuerCallbacks(ctx, d, r)
	if err != nil {
		return nil, err
	}
	return issueReply(op.callbacks.invoke(func() (IssueResult, error) {
		result, renewErr := s.manager.issuers[op.IssuerID].Renew(ctx, op)
		return s.withAgreement(d, result, renewErr)
	}))
}

// withAudience applies the host's agreement to the audience an issuer named, before the result is
// framed. Toward a host which did not negotiate credential.audience.v1 it is dropped, whatever it
// holds, so that host is never sent a field it cannot read and the issuance proceeds as it did before
// audiences existed. Toward one which did, an audience the peers do not admit fails the issuance, with
// the DataLoss class, instead of reaching the host's own check.
func (s *pluginServer) withAudience(result IssueResult, err error) (IssueResult, error) {
	var lease IssuedLease
	switch v := result.(type) {
	case IssuedLease:
		lease = v
	case *IssuedLease:
		if v == nil {
			return result, err
		}
		lease = *v
	default:
		return result, err
	}
	switch {
	case err != nil || len(lease.Target) == 0:
		return result, err
	case !s.agreement.has(protocol.FeatureAudience):
		lease.Target = nil // A copy: the issuer's own value is not changed.
		return lease, nil
	case !admitsTarget(lease.Target):
		return nil, errInvalidAudience
	}
	return result, nil
}

func issueReply(result IssueResult, err error) (*pb.IssueResult, error) {
	if err != nil {
		return nil, err
	}
	return resultFrame(result), nil
}

func (s *pluginServer) admitsLease(issuer *pb.Issuer, in any, lease *pb.IssueResult, received time.Time) bool {
	op, ok := in.(interface {
		GetMaxTtl() *durationpb.Duration
	})
	if !ok {
		return false
	}
	ttl, valid := readDuration(op.GetMaxTtl())
	_, err := readResult(s.manager, issuer, lease, received, s.clock.Now(), ttl,
		s.agreement.has(protocol.FeatureRevocationHandle))
	return valid && err == nil
}

func (s *pluginServer) Revoke(ctx context.Context, r *pb.LeaseOperation) (*pb.Observation, error) {
	return s.observation(ctx, r, true)
}

func (s *pluginServer) Observe(ctx context.Context, r *pb.LeaseOperation) (*pb.Observation, error) {
	return s.observation(ctx, r, false)
}

func (s *pluginServer) observation(ctx context.Context, r *pb.LeaseOperation, revoke bool) (*pb.Observation, error) {
	issuer, ok := s.manager.issuers[r.GetIssuerId()]
	if !ok {
		return nil, classError(codes.NotFound)
	}
	fn := issuer.Observe
	if revoke {
		fn = issuer.Revoke
	}
	if fn == nil {
		return nil, classError(codes.Unimplemented)
	}
	d := s.manager.issuerDeclaration(issuer.ID)
	if err := s.issuerAgreed(d); err != nil {
		return nil, err
	}
	// Inputs need the extension; an answer to a challenge never belongs here: neither can prompt.
	if len(r.GetProtectedPromptAnswer()) != 0 || len(r.GetInputs()) != 0 && !s.agreement.has(protocol.FeatureLeaseInputs) {
		return nil, classError(codes.InvalidArgument)
	}
	// A lease which carries a revocation handle is named by it on these calls, and by nothing else of its own.
	if err := s.admitsLeaseOperation(d, r); err != nil {
		return nil, err
	}
	op, err := fromOperation(r)
	if err != nil {
		return nil, err
	}
	// An issuer with inputs can ask for one whenever the extension is negotiated; the host
	// may have bound none, which Input reports as a missing credential, as for Renew.
	if len(r.GetInputs()) != 0 || s.agreement.has(protocol.FeatureLeaseInputs) && len(d.GetRequires()) != 0 {
		if op.callbacks, err = s.issuerCallbacks(ctx, leaseOperationIssuer(d), silentCall{r}); err != nil {
			return nil, err
		}
		defer op.callbacks.cancel() // Authority ends with this call, however it ends.
	}
	if err = checkProtectedDispatch(ctx); err != nil {
		return nil, err
	}
	v, err := fn(ctx, op)
	if err != nil {
		return nil, err
	}
	at := timestamppb.New(v.ObservedAt)
	if _, valid := observationTime(at); !valid {
		return nil, classError(codes.DataLoss)
	}
	return &pb.Observation{Version: contract.CredentialWire, Outcome: string(v.Outcome), ObservedAt: at}, nil
}

// An absent timestamp is not the Unix epoch, and Go's zero time is not an
// observation. Check the protobuf range before AsTime can normalize bad nanos.
func observationTime(at *timestamppb.Timestamp) (time.Time, bool) {
	if !at.IsValid() {
		return time.Time{}, false
	}
	t := at.AsTime()
	return t, !t.IsZero()
}
