package credential

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func (s *pluginServer) Negotiate(_ context.Context, r *pb.Features) (*pb.Features, error) {
	local := s.manager.features
	agreed, err := protocol.Negotiate(protocol.Version, r.GetVersion(), local, features(r.GetFeatures()), nil)
	if err != nil {
		return nil, classError(codes.FailedPrecondition)
	}
	// Commit the intersection but advertise all available roles: the host
	// computes the same intersection from its offer without trusting ours.
	if err = s.agreement.install(agreed); err != nil {
		return nil, err
	}
	return &pb.Features{Version: protocol.Version, Features: offered(local)}, nil
}

func (s *pluginServer) Declarations(context.Context, *pb.Version) (*pb.Inventory, error) {
	return proto.CloneOf(s.manager.inventory), nil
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
	return &pb.Description{Version: protocol.Version, Metadata: toMetadata(meta)}, nil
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
	}
	for _, conn := range result.Connections {
		if len(conn.Slots) > cw.MaxSlots {
			return nil, classError(codes.Internal)
		}
	}
	return &pb.ImportDrafts{Version: protocol.Version, Credentials: convertList(result.Credentials, toDraft),
		Connections: convertList(result.Connections, toConnection)}, nil
}

func (s *pluginServer) Discover(ctx context.Context, r *pb.DiscoveryRequest) (*pb.Candidates, error) {
	issuer, ok := s.manager.issuers[r.GetIssuerId()]
	if !ok {
		return nil, classError(codes.NotFound)
	}
	candidates, err := issuer.Discover(ctx)
	if err != nil {
		return nil, err
	}
	if len(candidates) > cw.MaxCandidates {
		return nil, classError(codes.Internal)
	}
	for _, c := range candidates {
		if c.Metadata.Type != issuer.Produces {
			return nil, classError(codes.Internal)
		}
	}
	return &pb.Candidates{Version: protocol.Version, Candidates: convertList(candidates, toCandidate)}, nil
}

func issuerNeedsHost(d *pb.Issuer) bool {
	return len(d.GetRequires()) != 0 || len(d.GetInteractionKinds()) != 0
}

func (s *pluginServer) Issue(ctx context.Context, r *pb.IssueRequest) (*pb.IssueResult, error) {
	d := s.manager.issuerDeclaration(r.GetIssuerId())
	if d == nil {
		return nil, classError(codes.NotFound)
	}
	ttl, ok := readDuration(r.GetMaxTtl())
	if !ok {
		return nil, classError(codes.InvalidArgument)
	}
	callbacks, err := s.issuerCallbacks(ctx, d, r)
	if err != nil {
		return nil, err
	}
	req := IssueRequest{callbacks: callbacks, IssuerID: d.GetId(), CandidateKey: r.GetCandidateKey(),
		OperationID: r.GetOperationId(), Silent: r.GetSilent(), PendingHandle: r.GetPendingHandle(),
		ProtectedPromptAnswer: r.GetProtectedPromptAnswer(), Target: convertList(r.GetTarget(), fromClaim), MaxTTL: ttl}
	return issueReply(callbacks.invoke(func() (IssueResult, error) {
		return s.manager.issuers[d.GetId()].Issue(ctx, req)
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
	op, err := fromOperation(r)
	if err != nil {
		return nil, err
	}
	op.callbacks, err = s.issuerCallbacks(ctx, d, r)
	if err != nil {
		return nil, err
	}
	return issueReply(op.callbacks.invoke(func() (IssueResult, error) {
		return s.manager.issuers[op.IssuerID].Renew(ctx, op)
	}))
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
	_, err := readResult(s.manager, issuer, lease, received, s.clock.Now(), ttl)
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
	if len(r.GetInputs()) != 0 || len(r.GetProtectedPromptAnswer()) != 0 {
		return nil, classError(codes.InvalidArgument)
	}
	op, err := fromOperation(r)
	if err != nil {
		return nil, err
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
		return nil, classError(codes.Internal)
	}
	return &pb.Observation{Version: protocol.Version, Outcome: string(v.Outcome), ObservedAt: at}, nil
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
