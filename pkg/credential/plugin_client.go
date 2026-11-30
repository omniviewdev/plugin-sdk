package credential

import (
	"context"
	"slices"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// All generated client calls cross this one terminal boundary. A trailer is
// local to exactly one Invoke, even when requests on the connection race.
// CredentialPlugin defines no stream; do not expose a raw streaming lane.
type credentialConn struct{ grpc.ClientConnInterface }

// Carry the exact declaration admitted by the typed issuer method across
// the generated client. A concurrent refusal and re-pin cannot lend it slots.
type pinnedIssuer struct {
	grpc.EmptyCallOption
	declaration *pb.Issuer
}

func (c *credentialConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	ctx, span := startClientTrace(ctx, method)
	err := c.invoke(ctx, method, args, reply, opts...)
	finishCredentialSpan(span, err)
	return err
}

func (c *credentialConn) invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	in, ok := args.(proto.Message)
	if !ok || !admitFrame(in) {
		return classError(codes.InvalidArgument)
	}
	admission, verdict := rp.ResponseAdmission()
	var trailer metadata.MD
	opts = append(opts, admission, grpc.Trailer(&trailer),
		grpc.MaxCallRecvMsgSize(cw.MaxFrameBytes), grpc.MaxCallSendMsgSize(cw.MaxFrameBytes))
	if err := c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...); err != nil {
		if failure, admitted := rp.CredentialFailureFromError(err, trailer); admitted {
			for _, opt := range opts {
				if scope, pinned := opt.(pinnedIssuer); pinned {
					return admittedFailure(failure, scope.declaration.GetRequires())
				}
			}
			return admittedFailure(failure, nil)
		}
		return ProviderError(err)
	}
	if verdict() != nil {
		return classError(codes.DataLoss)
	}
	v, ok := reply.(interface{ GetVersion() uint32 })
	if !ok || v.GetVersion() != protocol.Version {
		return classError(codes.FailedPrecondition)
	}
	return nil
}

func (*credentialConn) NewStream(
	context.Context, *grpc.StreamDesc, string, ...grpc.CallOption,
) (grpc.ClientStream, error) {
	return nil, classError(codes.Unimplemented)
}

// gRPC supplies the *actual selected subchannel's* transport auth information
// before transmitting the call. Checking a previous RPC's peer is not enough.
type protectedCall struct{}

func (protectedCall) RequireTransportSecurity() bool { return true }
func (protectedCall) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	info, ok := credentials.RequestInfoFromContext(ctx)
	if !ok || !verifiedPeer(info.AuthInfo) {
		return nil, classError(codes.Unauthenticated)
	}
	return nil, nil //nolint:nilnil // gRPC expects no headers when only transport authentication is required.
}

// PluginClient calls a single plugin process over its go-plugin connection.
// It is safe for concurrent calls. Negotiate first, then pin Declarations to
// the expected installed plugin ID. No bytes are sent by a protected method
// without an authenticated bind. Returned material and private bytes belong
// to the caller, never to a logger, UI, profile or second lease cache.
// The host admits raw replies and checks them against the original call and
// pinned declarations; it does not rely on prior checks inside the plugin.
// A gRPC frame-limit status can report numeric sizes but never payload or
// provider text; PluginClient returns only its ResourceExhausted class.
type PluginClient struct {
	rpc   pb.CredentialPluginClient
	gate  channelGate
	clock timeutil.Clock

	// A refusal retires the agreement and its inventory together. Only calls
	// that started after that refusal may install either one again.
	mu         sync.RWMutex
	generation uint64
	features   []protocol.Feature
	owner      string
	manager    *Manager
}

// Negotiate offers the host-supported subset of this cohort's implemented
// roles; material is required. It returns the mutually supported set, not a grant.
// The host drops unoffered roles from the peer's full advertisement; a refusal
// clears both the agreement and the inventory pin.
func (p *PluginClient) Negotiate(ctx context.Context, supported []protocol.Feature) ([]protocol.Feature, error) {
	p.mu.RLock()
	generation := p.generation
	p.mu.RUnlock()
	agreed, err := p.exchangeFeatures(ctx, supported)

	p.mu.Lock()
	defer p.mu.Unlock()
	current := generation == p.generation
	if err == nil && (!current || p.features != nil && !slices.Equal(p.features, agreed)) {
		err = classError(codes.FailedPrecondition)
	}
	if err != nil {
		if current { // A stale reply cannot revive or retire a later handshake.
			p.generation++
			p.features, p.owner, p.manager = nil, "", nil
		}
		return nil, err
	}
	if p.features == nil {
		p.features = slices.Clone(agreed)
	}
	return agreed, nil
}

func (p *PluginClient) exchangeFeatures(ctx context.Context, supported []protocol.Feature) ([]protocol.Feature, error) {
	var local [cw.MaxFeatures]protocol.Feature
	if len(supported) > len(local) {
		return nil, classError(codes.InvalidArgument)
	}
	implemented := [...]protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers, protocol.FeatureSlots,
	}
	// Retain the offer sent on this call, not the caller's slice across the RPC.
	offer := local[:len(supported)]
	for i, f := range supported {
		if !slices.Contains(implemented[:], f) {
			return nil, classError(codes.InvalidArgument)
		}
		offer[i] = f
	}
	r, err := p.rpc.Negotiate(ctx, &pb.Features{Version: protocol.Version, Features: offered(offer)})
	if err != nil {
		return nil, err
	}
	agreed, err := protocol.Negotiate(protocol.Version, r.GetVersion(), offer, features(r.GetFeatures()), nil)
	if err != nil {
		return nil, classError(codes.FailedPrecondition)
	}
	return agreed, nil
}

// Declarations pins and returns an independent copy of the immutable inventory.
// owner is the expected plugin ID from the host's installation, not peer input.
func (p *PluginClient) Declarations(ctx context.Context, owner string) (Inventory, error) {
	if !cw.ValidPluginID(owner) {
		return Inventory{}, classError(codes.InvalidArgument)
	}
	p.mu.RLock()
	generation, features, cached, old := p.generation, p.features, p.manager, p.owner
	p.mu.RUnlock()
	if features == nil {
		return Inventory{}, classError(codes.FailedPrecondition)
	}
	if cached != nil {
		if owner != old {
			return Inventory{}, classError(codes.FailedPrecondition)
		}
		return cached.declarations(), nil
	}
	r, err := p.rpc.Declarations(ctx, versionFrame())
	if err != nil {
		return Inventory{}, err
	}
	m, err := managerFromInventory(owner, r)
	if err != nil {
		return Inventory{}, classError(codes.DataLoss)
	}
	for _, f := range features {
		if !slices.Contains(m.features, f) {
			return Inventory{}, classError(codes.DataLoss)
		}
	}
	p.mu.Lock()
	// Even the same roles in a fresh agreement require a fresh inventory.
	if p.generation != generation ||
		p.manager != nil && (p.owner != owner || !proto.Equal(p.manager.inventory, m.inventory)) {
		p.mu.Unlock()
		return Inventory{}, classError(codes.FailedPrecondition)
	}
	if p.manager == nil {
		p.manager, p.owner = m, owner
	}
	p.mu.Unlock()
	return m.declarations(), nil
}

func (p *PluginClient) inventoryFor(role protocol.Feature, protected bool) (*Manager, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.manager == nil || !slices.Contains(p.features, role) {
		return nil, classError(codes.FailedPrecondition)
	}
	if protected && !p.gate.bound {
		return nil, classError(codes.Unauthenticated)
	}
	return p.manager, nil
}

func (p *PluginClient) typed(id string, material Material) (*Manager, *pb.TypedMaterial, error) {
	m, err := p.inventoryFor(protocol.FeatureTypes, true)
	if err != nil {
		return nil, nil, err
	}
	if m.typeDeclaration(id) == nil {
		return nil, nil, classError(codes.NotFound)
	}
	if m.checkMaterial(id, material) != nil {
		return nil, nil, classError(codes.InvalidArgument)
	}
	return m, &pb.TypedMaterial{Version: protocol.Version, TypeId: id, Material: &pb.Material{Fields: material}}, nil
}

// Validate checks material against a declared type and its base schemas.
func (p *PluginClient) Validate(ctx context.Context, id string, material Material) error {
	_, r, err := p.typed(id, material)
	if err != nil {
		return err
	}
	_, err = p.rpc.Validate(ctx, r, grpc.PerRPCCredentials(protectedCall{}))
	return err
}

// Describe obtains only metadata for the named declared type. Review it before display.
// Describe checks the material's schema without running native Validate.
// Success does not establish target identity or authorize use.
func (p *PluginClient) Describe(ctx context.Context, id string, material Material) (Metadata, error) {
	m, r, err := p.typed(id, material)
	if err != nil {
		return Metadata{}, err
	}
	if !m.typeDeclaration(id).GetDescribes() {
		return Metadata{}, classError(codes.Unimplemented)
	}
	v, err := p.rpc.Describe(ctx, r, grpc.PerRPCCredentials(protectedCall{}))
	if err != nil {
		return Metadata{}, err
	}
	if v.GetMetadata().GetTypeId() != id {
		return Metadata{}, classError(codes.DataLoss)
	}
	return fromMetadata(v.GetMetadata()), nil
}

// Import sends a protected document to its declared importer. Drafts are not a
// UI preview, a stored credential, a live connection or an authorized binding.
// The SDK checks draft material against its schema without running native
// Validate. Success does not authorize storage or delivery.
func (p *PluginClient) Import(ctx context.Context, r ImportRequest) (ImportResult, error) {
	m, err := p.inventoryFor(protocol.FeatureTypes, true)
	if err != nil {
		return ImportResult{}, err
	}
	t := m.typeDeclaration(r.Type)
	if t == nil {
		return ImportResult{}, classError(codes.NotFound)
	}
	if !t.GetImports() {
		return ImportResult{}, classError(codes.Unimplemented)
	}
	req := &pb.ImportRequest{Version: protocol.Version, TypeId: r.Type, Document: r.Document}
	v, err := p.rpc.Import(ctx, req, grpc.PerRPCCredentials(protectedCall{}))
	if err != nil {
		return ImportResult{}, err
	}
	for _, draft := range v.GetCredentials() {
		if m.checkMaterial(draft.GetMetadata().GetTypeId(), draft.GetMaterial().GetFields()) != nil {
			return ImportResult{}, classError(codes.DataLoss)
		}
	}
	return ImportResult{
		Credentials: convertList(v.GetCredentials(), fromDraft),
		Connections: convertList(v.GetConnections(), fromConnection),
	}, nil
}

func (p *PluginClient) issuer(id string, protected bool) (*Manager, *pb.Issuer, error) {
	m, err := p.inventoryFor(protocol.FeatureIssuers, protected)
	if err != nil {
		return nil, nil, err
	}
	d := m.issuerDeclaration(id)
	if d == nil {
		return nil, nil, classError(codes.NotFound)
	}
	return m, d, nil
}

// Discover returns one bounded, metadata-only snapshot; it neither selects nor issues.
// The host checks the wire candidates it receives, not their representation in the plugin.
// Keys are opaque to the host and meaningful only to the requested issuer.
// The host cannot detect substitution by another issuer producing the same
// type and must return a key only to the issuer it requested.
func (p *PluginClient) Discover(ctx context.Context, issuer string) ([]Candidate, error) {
	_, d, err := p.issuer(issuer, false)
	if err != nil {
		return nil, err
	}
	req := &pb.DiscoveryRequest{Version: protocol.Version, IssuerId: issuer}
	v, err := p.rpc.Discover(ctx, req, pinnedIssuer{declaration: d})
	if err != nil {
		return nil, err
	}
	for _, candidate := range v.GetCandidates() {
		if candidate.GetMetadata().GetTypeId() != d.GetProduces() {
			return nil, classError(codes.DataLoss)
		}
	}
	return convertList(v.GetCandidates(), fromCandidate), nil
}

// Issue obtains an issued result or a private continuation from a root issuer.
// Issued material conforms to the declared schema; the SDK does not run
// native Validate. Success neither verifies the target nor authorizes delivery.
// The host checks remaining TTL on receipt, independently of the plugin's
// local bound from request receipt.
func (p *PluginClient) Issue(ctx context.Context, r IssueRequest) (IssueResult, error) {
	m, d, err := p.issuer(r.IssuerID, true)
	if err != nil {
		return nil, err
	}
	if issuerNeedsHost(d) {
		return nil, classError(codes.FailedPrecondition)
	}
	if len(r.Target) > cw.MaxClaims {
		return nil, classError(codes.InvalidArgument)
	}
	req := &pb.IssueRequest{Version: protocol.Version, IssuerId: r.IssuerID, CandidateKey: r.CandidateKey,
		OperationId: r.OperationID, Target: convertList(r.Target, toClaim), Silent: r.Silent,
		PendingHandle: r.PendingHandle, MaxTtl: duration(r.MaxTTL)}
	v, err := p.rpc.Issue(ctx, req, pinnedIssuer{declaration: d}, grpc.PerRPCCredentials(protectedCall{}))
	if err != nil {
		return nil, err
	}
	received := p.clock.Now()
	return readResult(m, d, v, received, received, r.MaxTTL)
}

// Renew extends the identified lease revision, not a replacement grant.
// As with Issue, the host checks remaining TTL on receipt and checks returned
// material against the schema without native Validate. Success does not
// authorize continued delivery.
func (p *PluginClient) Renew(ctx context.Context, op LeaseOperation) (IssueResult, error) {
	m, d, err := p.issuer(op.IssuerID, true)
	if err != nil {
		return nil, err
	}
	if issuerNeedsHost(d) {
		return nil, classError(codes.FailedPrecondition)
	}
	if !d.GetRenews() {
		return nil, classError(codes.Unimplemented)
	}
	v, err := p.rpc.Renew(ctx, toOperation(op), pinnedIssuer{declaration: d}, grpc.PerRPCCredentials(protectedCall{}))
	if err != nil {
		return nil, err
	}
	received := p.clock.Now()
	return readResult(m, d, v, received, received, op.MaxTTL)
}

// Revoke asks the issuer to revoke this lease. An uncertain result is not confirmation.
func (p *PluginClient) Revoke(ctx context.Context, op LeaseOperation) (Observation, error) {
	return p.observe(ctx, op, true)
}

// Observe asks the issuer about upstream state, never the host's lease cache.
func (p *PluginClient) Observe(ctx context.Context, op LeaseOperation) (Observation, error) {
	return p.observe(ctx, op, false)
}

func (p *PluginClient) observe(ctx context.Context, op LeaseOperation, revoke bool) (Observation, error) {
	_, d, err := p.issuer(op.IssuerID, true)
	if err != nil {
		return Observation{}, err
	}
	fn := p.rpc.Observe
	if revoke {
		fn = p.rpc.Revoke
	}
	if revoke && !d.GetRevokes() || !revoke && !d.GetObserves() {
		return Observation{}, classError(codes.Unimplemented)
	}
	v, err := fn(ctx, toOperation(op), pinnedIssuer{declaration: d}, grpc.PerRPCCredentials(protectedCall{}))
	if err != nil {
		return Observation{}, err
	}
	at, ok := observationTime(v.GetObservedAt())
	if !ok {
		return Observation{}, classError(codes.DataLoss)
	}
	return Observation{Outcome: ObservationOutcome(v.GetOutcome()), ObservedAt: at}, nil
}
