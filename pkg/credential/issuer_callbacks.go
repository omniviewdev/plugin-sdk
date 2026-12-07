package credential

import (
	"context"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Input gets the current authorized lease for one declared issuer input. A
// missing binding returns ErrCredentialRequired naming that input; an unknown
// name returns ErrUnknownSlot locally. A finite lease that expires before
// delivery returns ErrLeaseExpired. Access ends with the original Issue call.
func (r IssueRequest) Input(ctx context.Context, name string) (Lease, error) {
	return r.callbacks.input(ctx, name)
}

// Prompt asks the host to present a declared challenge for this issue or
// resume. Silent operations return ErrInteractionRequired without contacting
// the host. Even a presented prompt does not grant permission to issue.
func (r IssueRequest) Prompt(ctx context.Context, p Prompt) (PromptDisposition, error) {
	return r.callbacks.prompt(ctx, p)
}

// Input has the same contract as [IssueRequest.Input] during Renew. During Revoke
// and Observe it works only once the host and plugin negotiated
// credential.lease-inputs.v1, and returns ErrCredentialRequired naming the input
// when the host bound none. Without the extension those operations receive no
// input authority, even for an issuer that declares inputs.
func (r LeaseOperation) Input(ctx context.Context, name string) (Lease, error) {
	return r.callbacks.input(ctx, name)
}

// Prompt has the same contract as [IssueRequest.Prompt] during Renew. Revoke
// and Observe cannot prompt.
func (r LeaseOperation) Prompt(ctx context.Context, p Prompt) (PromptDisposition, error) {
	return r.callbacks.prompt(ctx, p)
}

// A Revoke or Observe never prompts, whatever its silent flag says: it is
// presented to the callback machinery as a silent operation.
type silentCall struct{ issuerCallFrame }

func (silentCall) GetSilent() bool { return true }

// leaseOperationIssuer is the issuer as a Revoke or Observe sees it: its inputs
// and no interaction. Neither can prompt, so neither depends on a peer that
// supports prompts. It shares the declaration's input slots.
func leaseOperationIssuer(d *pb.Issuer) *pb.Issuer {
	return &pb.Issuer{Id: d.GetId(), Requires: d.GetRequires()}
}

// Issue and Renew admit operation-scoped references and an answer. Revoke and
// Observe admit references only after credential.lease-inputs.v1, and never an
// answer. A challenge that produced the answer is not encoded on this request: the
// host must bind it to the outstanding operation and issuer before resuming.
type issuerCallFrame interface {
	proto.Message
	GetOperationId() string
	GetSilent() bool
	GetInputs() []*pb.Source
	GetPendingHandle() []byte
	GetProtectedPromptAnswer() []byte
}

func checkIssuerCall(d *pb.Issuer, r issuerCallFrame) error {
	if len(r.GetInputs()) != 0 && len(d.GetRequires()) == 0 {
		return ErrUnknownSlot
	}
	if len(r.GetProtectedPromptAnswer()) != 0 {
		kinds := d.GetInteractionKinds()
		if r.GetSilent() || len(r.GetPendingHandle()) == 0 ||
			!slices.Contains(kinds, string(KindFormMFA)) && !slices.Contains(kinds, string(KindOpenURL)) {
			return classError(codes.InvalidArgument)
		}
	}
	return nil
}

// A reentrant Get or Prompt may arrive before the primary RPC returns. Admit
// the entire request before publishing any authority; the terminal transport
// independently admits the frame it actually sends. Never hold the pin lock
// across the outbound call or wait for a callback while holding it.
func (p *PluginClient) beginIssuerCall(
	ctx context.Context, m *Manager, d *pb.Issuer, refs []SourceRef, r issuerCallFrame,
	receipt *issuerReceipt,
) (func(), error) {
	if err := checkIssuerCall(d, r); err != nil {
		return nil, err
	}
	if !issuerNeedsHost(d) {
		return nil, nil //nolint:nilnil // No authority to publish or release for a root without interaction.
	}
	if err := ctx.Err(); err != nil {
		return nil, ProviderError(err)
	}
	if !admitFrame(r) {
		return nil, classError(codes.InvalidArgument)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.manager != m || !slices.Contains(p.features, protocol.FeatureHostCallback) ||
		len(d.GetInteractionKinds()) != 0 && !slices.Contains(p.features, protocol.FeaturePrompt) {
		return nil, classError(codes.FailedPrecondition)
	}
	if !p.boundLocked() {
		return nil, classError(codes.Unauthenticated)
	}
	return p.scopes.startOperation(ctx, r.GetOperationId(), d, refs, r.GetSilent(), receipt)
}

// Capture authority independently of the mutable public request. Source bytes
// stay inside this package. The operation lifetime bounds even an author that
// supplies context.Background() or retains a copy of the request.
type issuerCallbacks struct {
	parent context.Context // Original primary RPC, independent of child cancellation propagation.
	life   context.Context
	cancel context.CancelFunc
	client *hostClient
	issuer *pb.Issuer
	inputs []sourceCursor
	id     string
	silent bool
}

func (s *pluginServer) issuerCallbacks(ctx context.Context, d *pb.Issuer, r issuerCallFrame) (*issuerCallbacks, error) {
	if err := checkIssuerCall(d, r); err != nil {
		return nil, err
	}
	var client *hostClient
	if issuerNeedsHost(d) {
		if !s.agreement.has(protocol.FeatureHostCallback) ||
			len(d.GetInteractionKinds()) != 0 && !s.agreement.has(protocol.FeaturePrompt) {
			return nil, classError(codes.FailedPrecondition)
		}
		client = s.manager.callbackClient()
		if client == nil {
			return nil, classError(codes.Unauthenticated)
		}
	}
	// The wire has already bounded this list and refused duplicate names and
	// references. Resolve each actual name against this issuer, not its plugin's
	// consumer slots. Keep one revision high-water mark per input for the call.
	inputs := make([]sourceCursor, len(r.GetInputs()))
	for i, source := range r.GetInputs() {
		slot := declaredSourceSlot(d.GetRequires(), source.GetSlot())
		if slot == nil {
			return nil, ErrUnknownSlot
		}
		inputs[i].slot, inputs[i].ref = slot, source.GetSourceRef()
	}
	life, cancel, err := client.sourceLifetime(ctx, len(inputs), func(i int) []byte { return inputs[i].ref })
	if err != nil {
		return nil, err
	}
	return &issuerCallbacks{parent: ctx, life: life, cancel: cancel, client: client, issuer: d,
		inputs: inputs, id: r.GetOperationId(), silent: r.GetSilent()}, nil
}

// Registration can wait for another receiver reference. Recheck the RPC and
// its admitted bind at native entry, then end authority before converting any
// result, including on refusal or panic.
func (o *issuerCallbacks) invoke(call func() (IssueResult, error)) (IssueResult, error) {
	defer o.cancel()
	if err := checkProtectedDispatch(o.parent); err != nil {
		return nil, err
	}
	return call()
}

// Check both original lifetimes before delivering the result. A joined
// context's cancellation notification can race the callback reply.
func (o *issuerCallbacks) contextError(ctx context.Context) error {
	var err error
	if ctx == nil {
		err = classError(codes.InvalidArgument)
	} else {
		err = ProviderError(ctx.Err())
	}
	if cause := o.parent.Err(); cause != nil {
		err = ProviderError(cause)
	} else if cause = o.life.Err(); cause != nil {
		err = ProviderError(cause)
	}
	if o.client != nil {
		if fence := o.client.generation.check(); fence != nil {
			return fence
		}
	}
	return err
}

func (o *issuerCallbacks) handoff(caller context.Context, release context.CancelFunc) callbackHandoff {
	var primary, shorter <-chan struct{}
	if dispatch, ok := o.parent.(protectedDispatchLifetime); ok {
		primary, shorter = dispatch.original.Done(), dispatch.shorterDone()
	}
	return callbackHandoff{
		release: release, generation: o.client.generation,
		ends:    [4]<-chan struct{}{caller.Done(), o.parent.Done(), o.life.Done(), primary},
		shorter: shorter, cause: func() error { return o.contextError(caller) },
	}
}

func (o *issuerCallbacks) input(ctx context.Context, name string) (Lease, error) {
	if o == nil {
		return Lease{}, ErrUnknownSlot
	}
	if err := o.contextError(ctx); err != nil {
		return Lease{}, err
	}
	for i := range o.inputs {
		cursor := &o.inputs[i]
		if cursor.slot.GetName() == name {
			call, cancel := joinSourceCall(ctx, o.life)
			d := o.handoff(ctx, cancel)
			lease, err := o.client.getLease(call, cursor, d)
			// An issuer input does not confer Invalidate or Watch authority.
			lease.source, lease.receipt = nil, leaseReceipt{}
			return lease, err
		}
	}
	if declaredSourceSlot(o.issuer.GetRequires(), name) == nil {
		return Lease{}, ErrUnknownSlot
	}
	return Lease{}, &FailureError{Kind: ErrCredentialRequired, Slot: name}
}

func (o *issuerCallbacks) prompt(ctx context.Context, p Prompt) (PromptDisposition, error) {
	if o == nil {
		return "", classError(codes.FailedPrecondition)
	}
	if err := o.contextError(ctx); err != nil {
		return "", err
	}
	if o.silent {
		return "", ErrInteractionRequired
	}
	if !slices.Contains(o.issuer.GetInteractionKinds(), string(promptKind(p))) {
		return "", classError(codes.InvalidArgument)
	}
	call, cancel := joinSourceCall(ctx, o.life)
	d := o.handoff(ctx, cancel)
	return o.client.sendPrompt(call, o.id, p, o.issuer.GetRequires(), d)
}
