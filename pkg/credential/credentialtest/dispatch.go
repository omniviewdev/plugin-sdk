package credentialtest

import (
	"context"

	"google.golang.org/grpc"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// admitted is a unary server interceptor on the mounted plugin's primary gRPC server. It runs
// after the plugin admitted a frame (authenticated bind, strict admission, decoding) and before
// any author code, so it is the evidence that an operation reached the plugin. The host's intent
// to send is not: a cancellation can still stop the frame leaving. It records the Call and marks
// the attempt's operation ID, so a caller can tell an attempt which never arrived (nothing was
// spent) from one which did, whatever its result. Every refusal before the wire (an undeclared
// issuer or type, an unsupported renewal or revocation, a schema failure, a lost bind) happens
// before this interceptor and is never counted. The record is made before the plugin can run, so
// it precedes any callback the operation makes.
func (h *Harness) admitted(
	ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
) (any, error) {
	if call, ok := wireCall(info.FullMethod, req); ok {
		h.record(call)
		h.markReached(wireOperation(req))
	}
	return next(ctx, req)
}

// wireCall derives the recorded Call from the admitted request itself, so it
// names only declared issuers, never peer text or protected values.
func wireCall(method string, req any) (Call, bool) {
	switch m := req.(type) {
	case *pb.TypedMaterial:
		switch method {
		case pb.CredentialPlugin_Validate_FullMethodName:
			return Call{Method: MethodValidate}, true
		case pb.CredentialPlugin_Describe_FullMethodName:
			return Call{Method: MethodDescribe}, true
		}
	case *pb.ImportRequest:
		return Call{Method: MethodImport}, true
	case *pb.DiscoveryRequest:
		return Call{Method: MethodDiscover, Issuer: m.GetIssuerId()}, true
	case *pb.IssueRequest:
		return Call{Method: MethodIssue, Issuer: m.GetIssuerId()}, true
	case *pb.LeaseOperation:
		call := Call{Issuer: m.GetIssuerId(), Revision: m.GetRevision()}
		switch method {
		case pb.CredentialPlugin_Renew_FullMethodName:
			call.Method = MethodRenew
		case pb.CredentialPlugin_Revoke_FullMethodName:
			call.Method = MethodRevoke
		case pb.CredentialPlugin_Observe_FullMethodName:
			call.Method = MethodObserve
		default:
			return Call{}, false
		}
		return call, true
	}
	return Call{}, false
}

// wireOperation is the operation ID the Issue or Renew frame carries, if it carries one.
func wireOperation(req any) string {
	switch m := req.(type) {
	case *pb.IssueRequest:
		return m.GetOperationId()
	case *pb.LeaseOperation:
		return m.GetOperationId()
	}
	return ""
}

func (h *Harness) markReached(id string) {
	if id == "" {
		return
	}
	h.reachedMu.Lock()
	defer h.reachedMu.Unlock()
	if h.reached == nil {
		h.reached = make(map[string]struct{})
	}
	h.reached[id] = struct{}{}
}

// takeReached reports whether the plugin admitted the attempt's frame, and forgets the mark.
func (h *Harness) takeReached(id string) bool {
	h.reachedMu.Lock()
	defer h.reachedMu.Unlock()
	_, ok := h.reached[id]
	delete(h.reached, id)
	return ok
}
