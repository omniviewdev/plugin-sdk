package plugin

import (
	"context"
	"errors"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const codeUnsupported = "UNSUPPORTED"

// writer is what a provider with writes has. The Controller is one.
type writer interface {
	Write(context.Context, resourcev2.WriteRequest) (resourcev2.RunAnswer, error)
	ObserveRun(context.Context, resourcev2.RunRef) resourcev2.RunAnswer
}

// withoutWrites withholds what a catalog says of writes.
func withoutWrites(out *resourcepb.Response) {
	for _, t := range out.GetCatalog().GetTypes() {
		t.Writes = nil
	}
}

// began reports whether a request brings a run that this process has begun already.
func (s *server) began(r *resourcepb.Request) bool {
	w, ok := s.impl.(interface{ Began(runID string) bool })
	id := r.GetWrite().GetHead().GetRunId()
	return ok && id != "" && w.Began(id)
}

func (s *server) dispatchWrite(ctx context.Context, p *resourcepb.WriteInput) (*resourcepb.Response, error) {
	w, ok := s.impl.(writer)
	if !ok {
		return nil, actionoutcome.MarkRefused(unsupported("writes unsupported"))
	}
	head, err := resourcev2.FromProtoWriteHead(p.GetHead())
	if err != nil {
		return nil, actionoutcome.MarkRefused(err)
	}
	in := resourcev2.WriteRequest{WriteHead: head}
	if input := p.GetInput(); input != nil {
		if in.Input, err = resourcev2.FromProtoValue(input); err != nil {
			return nil, actionoutcome.MarkRefused(err)
		}
	}
	answer, err := w.Write(ctx, in)
	if err != nil {
		return nil, err
	}
	out, err := resourcev2.ToProtoRunAnswer(answer)
	if err != nil {
		return nil, actionoutcome.MarkUnknown(err)
	}
	return &resourcepb.Response{Result: &resourcepb.Response_Run{Run: out}}, nil
}

//nolint:revive // gRPC fixes the signature of a handler.
func observeRunHandler(srv any, ctx context.Context, dec func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	in, method := &resourcepb.ObserveRunRequest{}, resourcepb.ResourceAncillary_ObserveRun_FullMethodName
	e := &envelope{message: in}
	if err := dec(e); err != nil {
		return nil, rpcError(invalid("malformed request"))
	}
	if e.err != nil { // Such as a member that a later version of the host saved.
		return nil, rpcError(e.err)
	}
	serve := func(ctx context.Context, _ any) (any, error) {
		owner := srv.(*ancillaryServer).owner //nolint:errcheck // gRPC gives the server that was registered.
		ctx, err := incomingSession(ctx, owner.settings)
		if err != nil {
			return nil, rpcError(err)
		}
		out, err := owner.observeRun(ctx, in)
		if err != nil {
			return nil, rpcErrorContext(ctx, method, owner.classify(err))
		}
		return out, nil
	}
	if i == nil {
		return serve(ctx, in)
	}
	return i(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: method}, serve)
}

func (s *server) observeRun(
	ctx context.Context,
	in *resourcepb.ObserveRunRequest,
) (*resourcepb.ObserveRunResponse, error) {
	w, ok := s.impl.(writer)
	if !ok {
		return nil, unsupported("writes unsupported")
	}
	ref, err := resourcev2.FromProtoRunRef(in)
	if err != nil {
		return nil, err
	}
	answer, err := resourcev2.ToProtoRunAnswer(w.ObserveRun(ctx, ref))
	return &resourcepb.ObserveRunResponse{Answer: answer}, err
}

// answerOf reads an answer and the record in it. A record that cannot be read costs itself.
func answerOf(p *resourcepb.RunAnswer) (resourcev2.RunAnswer, error) {
	a, raw, err := resourcev2.FromProtoRunAnswer(p)
	if err != nil {
		return a, err
	}
	if len(raw) > 0 {
		record := &resourcepb.Record{}
		if ValidateWire(raw, record.ProtoReflect().Descriptor()) == nil && proto.Unmarshal(raw, record) == nil {
			a.Report.WithRecord(record)
		}
	}
	return a, nil
}

// Write begins a write that the host has saved. An error for which resourcev2.IsWriteRefused is true says that nothing
// was sent; every other error says that nobody knows. It never sends twice.
func (c *Client) Write(ctx context.Context, in resourcev2.WriteRequest) (resourcev2.RunAnswer, error) {
	var none resourcev2.RunAnswer
	features, err := c.negotiateFeatures(ctx)
	if err != nil {
		return none, unsent(err)
	}
	if !features.Has(resourcev2.FeatureWrites) {
		return none, unsent(unsupported("writes unsupported"))
	}
	if !utf8.ValidString(in.Name) { // gRPC would find it, and could not say that nothing was sent.
		return none, unsent(invalid("The name is not valid text."))
	}
	p := &resourcepb.WriteInput{}
	if p.Head, err = resourcev2.ToProtoWriteHead(in.WriteHead); err != nil {
		return none, unsent(err)
	}
	if in.Input.Kind != "" {
		if p.Input, err = resourcev2.ToProtoValue(in.Input); err != nil {
			return none, unsent(err)
		}
	}
	out, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Write{Write: p}})
	if err != nil {
		return none, err
	}
	a, err := answerOf(out.GetRun())
	if err == nil && a.Paused != "" {
		err = errors.New("a write was answered with a pause")
	}
	if err != nil {
		return none, actionoutcome.MarkUnknown(err)
	}
	return a, nil
}

// ObserveRun reads how one run stands. An error is of the call and says nothing of the run: a host reads it as
// PausedNoContact.
func (c *Client) ObserveRun(ctx context.Context, ref resourcev2.RunRef) (resourcev2.RunAnswer, error) {
	var none resourcev2.RunAnswer
	in, err := resourcev2.ToProtoRunRef(ref)
	if err != nil {
		return none, err
	}
	if ctx, err = outgoingSession(c.announced(ctx)); err != nil {
		return none, err
	}
	out := &resourcepb.ObserveRunResponse{}
	e := &envelope{message: out}
	err = c.conn.Invoke(
		ctx,
		resourcepb.ResourceAncillary_ObserveRun_FullMethodName,
		in,
		e,
		grpc.MaxCallRecvMsgSize(MaxWireBytes),
		grpc.MaxCallSendMsgSize(MaxWireBytes),
	)
	if status.Code(err) == codes.Unimplemented { // A plugin that was put back to a release from before writes.
		return resourcev2.RunAnswer{Paused: resourcev2.PausedUnreadable}, nil
	}
	err = domainError(err)
	if resourcev2.ErrorCode(err) == codeUnsupported { // It refuses a member that a later version saved.
		return resourcev2.RunAnswer{Paused: resourcev2.PausedUnreadable}, nil
	}
	if err != nil {
		return none, err
	}
	if e.err != nil {
		return none, e.err
	}
	return answerOf(out.GetAnswer())
}
