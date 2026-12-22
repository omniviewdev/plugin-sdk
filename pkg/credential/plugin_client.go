package credential

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-plugin"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// All generated client calls cross this one terminal boundary. A trailer is
// local to exactly one Invoke, even when requests on the connection race.
// CredentialPlugin defines no stream; do not expose a raw streaming lane.
type credentialConn struct {
	grpc.ClientConnInterface
	client *PluginClient
}

// Carry the exact declaration admitted by the typed issuer method across
// the generated client. A concurrent refusal and re-pin cannot lend it slots.
type pinnedIssuer struct {
	grpc.EmptyCallOption
	declaration *pb.Issuer
	receipt     *issuerReceipt
}

// Per-call ownership; only the invoking goroutine touches it. Release the
// authority at actual RPC completion, before clocks and synchronous telemetry.
type issuerReceipt struct {
	revoke   context.CancelFunc
	end      func()
	received time.Time
}

func (r *issuerReceipt) close() {
	if r != nil && r.revoke != nil {
		r.revoke()
		r.revoke = nil
	}
	if r != nil && r.end != nil {
		r.end()
		r.end = nil
	}
}

// Negotiation may retire a previously authorized pair. The typed method
// therefore owns span completion, after processing the peer's actual refusal.
type negotiationTrace struct {
	grpc.EmptyCallOption
	span trace.Span
}

func (c *credentialConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	ctx, span := startClientTrace(ctx, method)
	var issuer pinnedIssuer
	for _, opt := range opts {
		switch pin := opt.(type) {
		case pinnedIssuer:
			issuer = pin
		case *negotiationTrace:
			pin.span = span
			return c.invoke(ctx, pinnedIssuer{}, method, args, reply, opts...)
		}
	}
	err := c.invoke(ctx, issuer, method, args, reply, opts...)
	issuer.receipt.close() // Also cover refusals before dispatch.
	finishCredentialSpan(span, err)
	return err
}

func (c *credentialConn) invoke(
	ctx context.Context, issuer pinnedIssuer, method string, args, reply any, opts ...grpc.CallOption,
) error {
	switch method {
	case pb.CredentialPlugin_Negotiate_FullMethodName, pb.CredentialPlugin_Declarations_FullMethodName,
		pb.CredentialPlugin_Discover_FullMethodName:
		// Process metadata needs no authenticated bind.
	case pb.CredentialBinding_Bind_FullMethodName:
		// Verify and pin the actual subchannel before the positive assertion leaves.
		opts = append(opts, grpc.PerRPCCredentials(channelCheck(c.client.capturePrimary)))
	default:
		g := c.client.currentBind()
		if err := g.check(); err != nil {
			return err
		}
		call, cancel := followRetirement(ctx, g.lifetime)
		defer cancel()
		opts = append(opts, grpc.PerRPCCredentials(channelCheck(c.client.checkPrimary)))
		err := c.invokeFrame(call, issuer, method, args, reply, opts...)
		_, err = deliverProtected(g, reply, reply, err)
		return err
	}
	return c.invokeFrame(ctx, issuer, method, args, reply, opts...)
}

func (c *credentialConn) invokeFrame(
	ctx context.Context, issuer pinnedIssuer, method string, args, reply any, opts ...grpc.CallOption,
) error {
	in, ok := args.(proto.Message)
	if !ok || !admitFrame(in) {
		return classError(codes.InvalidArgument)
	}
	admission, verdict := rp.ResponseAdmission()
	var trailer metadata.MD
	opts = append(opts, admission, grpc.Trailer(&trailer),
		grpc.MaxCallRecvMsgSize(cw.MaxFrameBytes), grpc.MaxCallSendMsgSize(cw.MaxFrameBytes))
	err := c.ClientConnInterface.Invoke(ctx, method, args, reply, opts...)
	if r := issuer.receipt; r != nil {
		if r.revoke != nil {
			r.revoke() // Disable this attempt immediately, without waiting for the scope index.
			r.revoke = nil
		}
		if err == nil {
			r.received = c.client.clock.Now()
		}
		r.close() // Index cleanup can block; it cannot move the maximum-TTL receipt horizon.
	}
	if err != nil {
		result := credentialCallError(err, trailer, issuer.declaration.GetRequires())
		if method == pb.CredentialBinding_Bind_FullMethodName {
			return ProviderError(result) // Binding never carries an actionable credential instruction.
		}
		return result
	}
	if verdict() != nil {
		return classError(codes.DataLoss)
	}
	v, ok := reply.(interface{ GetVersion() uint32 })
	if !ok || v.GetVersion() != contract.CredentialWire {
		return classError(codes.FailedPrecondition)
	}
	return nil
}

func (*credentialConn) NewStream(
	context.Context, *grpc.StreamDesc, string, ...grpc.CallOption,
) (grpc.ClientStream, error) {
	return nil, classError(codes.Unimplemented)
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
	rpc      pb.CredentialPluginClient
	bindRPC  pb.CredentialBindingClient
	primary  *grpc.ClientConn
	observer *dialObserver
	broker   *plugin.GRPCBroker
	clock    timeutil.Clock
	scopes   callbackScopes
	lifetime context.Context // go-plugin cancels this when the process exits

	// A refusal retires the agreement and its inventory together. Only calls
	// that started after that refusal may install either one again.
	mu         sync.RWMutex
	generation uint64
	features   []protocol.Feature
	owner      string
	manager    *Manager
	binding    *hostBinding // nil until the single attempt; protected by mu
	fenced     bool         // Fence ran before any bind attempt: this client never binds; protected by mu

	// The binding ServeCredentials established, set once under mu and read
	// without it by BindDone. Nil until then and after a failed bind.
	bound atomic.Pointer[hostBinding]
}

// Negotiate offers the host-supported subset of this cohort's implemented
// roles; material is required. It returns the mutually supported set, not a grant.
// The host drops unoffered roles from the peer's full advertisement; a refusal
// clears both the agreement and the inventory pin.
func (p *PluginClient) Negotiate(ctx context.Context, supported []protocol.Feature) ([]protocol.Feature, error) {
	p.mu.RLock()
	generation := p.generation
	p.mu.RUnlock()
	var receipt negotiationTrace
	agreed, err := p.exchangeFeatures(ctx, supported, &receipt)
	err = p.settleOffer(generation, agreed, err)
	if receipt.span != nil {
		finishCredentialSpan(receipt.span, err)
	}
	if err == nil {
		p.mu.RLock()
		current := p.generation == generation
		p.mu.RUnlock()
		if !current {
			err = classError(codes.FailedPrecondition)
		}
	}
	if err != nil {
		return nil, err
	}
	return agreed, nil
}

func (p *PluginClient) settleOffer(generation uint64, agreed []protocol.Feature, err error) error {
	p.mu.Lock()
	current := generation == p.generation
	if err == nil && (!current || p.features != nil && !slices.Equal(p.features, agreed)) {
		err = classError(codes.FailedPrecondition)
	}
	if err != nil {
		var retire *hostBinding
		if current { // A stale reply cannot revive or retire a later handshake.
			retire = p.binding
			if retire != nil {
				retire.gen.retire() // Fence even delayed local conversion before publishing the refusal.
			}
			p.generation++
			p.features, p.owner, p.manager = nil, "", nil
		}
		p.mu.Unlock()
		if retire != nil {
			retire.stop() // Cancel outstanding watches and calls without holding the inventory lock.
		}
		return err
	}
	if p.features == nil {
		p.features = slices.Clone(agreed)
	}
	p.mu.Unlock()
	return nil
}

func (p *PluginClient) exchangeFeatures(
	ctx context.Context, supported []protocol.Feature, receipt *negotiationTrace,
) ([]protocol.Feature, error) {
	var local [cw.MaxFeatures]protocol.Feature
	if len(supported) > len(local) {
		return nil, classError(codes.InvalidArgument)
	}
	implemented := [...]protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers, protocol.FeatureSlots,
		protocol.FeatureHostCallback, protocol.FeaturePrompt, protocol.FeatureTarget, protocol.FeatureAudience,
		protocol.FeatureParameters, protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials,
		protocol.FeaturePresentation, protocol.FeatureRevocationHandle,
	}
	// Retain the offer sent on this call, not the caller's slice across the RPC.
	offer := local[:len(supported)]
	for i, f := range supported {
		if !slices.Contains(implemented[:], f) {
			return nil, classError(codes.InvalidArgument)
		}
		offer[i] = f
	}
	r, err := p.rpc.Negotiate(ctx, &pb.Features{Version: contract.CredentialWire, Features: offered(offer)}, receipt)
	if err != nil {
		return nil, err
	}
	agreed, err := protocol.Negotiate(contract.CredentialWire, r.GetVersion(), offer, features(r.GetFeatures()), nil)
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
	// The plugin's claim must follow from its declarations, and its declarations must
	// not use an extension that was not negotiated: this host cannot read it.
	for _, f := range features {
		if !m.implies(f) {
			return Inventory{}, classError(codes.DataLoss)
		}
	}
	if !m.usableWith(features) {
		return Inventory{}, classError(codes.DataLoss)
	}
	// Presentation is no condition of loading, but it is never sent unasked: a plugin which
	// describes itself beyond the agreement is refused, as for any extension.
	if m.presents && !slices.Contains(features, protocol.FeaturePresentation) {
		return Inventory{}, classError(codes.DataLoss)
	}
	// Nor is the sign-in of an issuer, which only a host that presents prompts is shown.
	if m.signsIn && !slices.Contains(features, protocol.FeaturePrompt) {
		return Inventory{}, classError(codes.DataLoss)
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
	if protected && !p.boundLocked() {
		return nil, classError(codes.Unauthenticated)
	}
	return p.manager, nil
}

// agrees reports whether the negotiated agreement includes the feature.
func (p *PluginClient) agrees(f protocol.Feature) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Contains(p.features, f)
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
	return m, &pb.TypedMaterial{
		Version: contract.CredentialWire, TypeId: id, Material: &pb.Material{Fields: material},
	}, nil
}

// Validate checks material against a declared type and its base schemas.
func (p *PluginClient) Validate(ctx context.Context, id string, material Material) error {
	_, r, err := p.typed(id, material)
	if err != nil {
		return err
	}
	g := p.currentBind()
	_, err = p.rpc.Validate(ctx, r)
	_, err = deliverProtected(g, nil, struct{}{}, err)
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
	g := p.currentBind()
	v, err := p.rpc.Describe(ctx, r)
	if err == nil && v.GetMetadata().GetTypeId() != id {
		err = classError(codes.DataLoss)
	}
	var meta Metadata
	if err == nil {
		meta = fromMetadata(v.GetMetadata())
	}
	return deliverProtected(g, v, meta, err)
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
	req := &pb.ImportRequest{Version: contract.CredentialWire, TypeId: r.Type, Document: r.Document}
	g := p.currentBind()
	v, err := p.rpc.Import(ctx, req)
	if err != nil {
		return deliverProtected(g, v, ImportResult{}, err)
	}
	for _, draft := range v.GetCredentials() {
		if m.checkMaterial(draft.GetMetadata().GetTypeId(), draft.GetMaterial().GetFields()) != nil ||
			draft.GetMetadata().GetTypeId() == cw.AWSCredentials && !p.agrees(protocol.FeatureAWSCredentials) {
			return deliverProtected(g, v, ImportResult{}, classError(codes.DataLoss))
		}
	}
	result := ImportResult{Credentials: convertList(v.GetCredentials(), fromDraft),
		Connections: convertList(v.GetConnections(), fromConnection)}
	return deliverProtected(g, v, result, nil)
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
	req := &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: issuer}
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

// Issue obtains an issued result or a private continuation from a declared issuer.
// Issued material conforms to the declared schema; the SDK does not run
// native Validate. Success neither verifies the target nor authorizes delivery.
// The host checks remaining TTL on receipt, independently of the plugin's
// local bound from request receipt.
func (p *PluginClient) Issue(ctx context.Context, r IssueRequest) (IssueResult, error) {
	m, d, err := p.issuer(r.IssuerID, true)
	if err != nil {
		return nil, err
	}
	if len(r.Target) > cw.MaxClaims || len(r.Inputs) > cw.MaxParentLeases || !admitsParameters(d, r.Parameters) {
		return nil, classError(codes.InvalidArgument)
	}
	req := &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: r.IssuerID, CandidateKey: r.CandidateKey,
		OperationId: r.OperationID, Target: convertList(r.Target, toClaim), Silent: r.Silent,
		PendingHandle: r.PendingHandle, MaxTtl: duration(r.MaxTTL), Inputs: sourceFrames(r.Inputs),
		ProtectedPromptAnswer: r.ProtectedPromptAnswer, Parameters: parameterFrame(r.Parameters)}
	g := p.currentBind()
	var receipt issuerReceipt
	receipt.end, err = p.beginIssuerCall(ctx, m, d, r.Inputs, req, &receipt)
	if err != nil {
		return nil, err
	}
	defer receipt.close() // Includes a panic or pre-dispatch client refusal.
	v, err := p.rpc.Issue(ctx, req, pinnedIssuer{declaration: d, receipt: &receipt})
	return p.issuedResult(g, m, d, v, receipt.received, r.MaxTTL, err)
}

// Renew extends the identified lease revision, not a replacement grant.
// As with Issue, the host checks remaining TTL on receipt and checks returned
// material against the schema without native Validate. Success does not
// authorize continued delivery. Renew takes the issuer's private state and never
// a revocation handle: the handle of the lease is the one this renewal returns.
func (p *PluginClient) Renew(ctx context.Context, op LeaseOperation) (IssueResult, error) {
	m, d, err := p.issuer(op.IssuerID, true)
	if err != nil {
		return nil, err
	}
	if !d.GetRenews() {
		return nil, classError(codes.Unimplemented)
	}
	if len(op.Inputs) > cw.MaxParentLeases || len(op.RevocationHandle) != 0 {
		return nil, classError(codes.InvalidArgument)
	}
	req := toOperation(op)
	req.Inputs, req.ProtectedPromptAnswer = sourceFrames(op.Inputs), op.ProtectedPromptAnswer
	g := p.currentBind()
	var receipt issuerReceipt
	receipt.end, err = p.beginIssuerCall(ctx, m, d, op.Inputs, req, &receipt)
	if err != nil {
		return nil, err
	}
	defer receipt.close()
	v, err := p.rpc.Renew(ctx, req, pinnedIssuer{declaration: d, receipt: &receipt})
	return p.issuedResult(g, m, d, v, receipt.received, op.MaxTTL, err)
}

func (p *PluginClient) issuedResult(g *bindGeneration, m *Manager, d *pb.Issuer, v *pb.IssueResult,
	received time.Time, ttl time.Duration, err error,
) (IssueResult, error) {
	var result IssueResult
	if err == nil && len(v.GetIssued().GetTarget()) != 0 && !p.agrees(protocol.FeatureAudience) {
		err = classError(codes.DataLoss) // This host did not negotiate an audience: the plugin may not state one.
	}
	if err == nil {
		result, err = readResult(m, d, v, received, received, ttl, p.agrees(protocol.FeatureRevocationHandle))
	}
	err = g.result(err, func() error {
		if lease, ok := result.(IssuedLease); ok {
			if at, finite := lease.Expiry.ExpiresAt(); finite && !at.After(p.clock.Now()) {
				return ErrLeaseExpired
			}
		}
		return nil
	})
	return checkedResult(v, result, err)
}

// Revoke asks the issuer to revoke this lease. An uncertain result is not confirmation.
// Name the lease as the agreement says. Once the peers negotiated credential.revocation-handle.v1,
// a lease of an issuer which declares revocation is named by the revocation handle the issuer returned
// with it (LeaseOperation.RevocationHandle) and by no private state, so a host which kept only the
// handle can still revoke. Any other lease is named by its private state and carries no handle. A call
// which does not fit is refused with the InvalidArgument class before anything is sent.
func (p *PluginClient) Revoke(ctx context.Context, op LeaseOperation) (Observation, error) {
	return p.observe(ctx, op, true)
}

// Observe asks the issuer about upstream state, never the host's lease cache. It names its lease
// as Revoke does.
func (p *PluginClient) Observe(ctx context.Context, op LeaseOperation) (Observation, error) {
	return p.observe(ctx, op, false)
}

func (p *PluginClient) observe(ctx context.Context, op LeaseOperation, revoke bool) (Observation, error) {
	m, d, err := p.issuer(op.IssuerID, true)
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
	// An answer to a challenge never belongs here, and inputs only after the extension.
	if len(op.ProtectedPromptAnswer) != 0 || len(op.Inputs) > cw.MaxParentLeases ||
		len(op.Inputs) != 0 && !p.agrees(protocol.FeatureLeaseInputs) {
		return Observation{}, classError(codes.InvalidArgument)
	}
	req, call := toOperation(op), pinnedIssuer{declaration: d}
	if !admitsLeaseAddress(d, p.agrees(protocol.FeatureRevocationHandle), req) {
		return Observation{}, classError(codes.InvalidArgument)
	}
	g := p.currentBind()
	if len(op.Inputs) != 0 {
		var receipt issuerReceipt
		req.Inputs = sourceFrames(op.Inputs)
		issuer := leaseOperationIssuer(d) // Neither can prompt, so the interaction kinds do not apply.
		receipt.end, err = p.beginIssuerCall(ctx, m, issuer, op.Inputs, silentCall{req}, &receipt)
		if err != nil {
			return Observation{}, err
		}
		defer receipt.close() // Includes a panic or pre-dispatch client refusal.
		call.receipt = &receipt
	}
	v, err := fn(ctx, req, call)
	var result Observation
	if err == nil {
		at, ok := observationTime(v.GetObservedAt())
		if !ok {
			err = classError(codes.DataLoss)
		} else {
			result = Observation{Outcome: ObservationOutcome(v.GetOutcome()), ObservedAt: at}
		}
	}
	return deliverProtected(g, v, result, err)
}
