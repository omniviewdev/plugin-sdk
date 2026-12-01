package credentialtest

import (
	"context"

	"google.golang.org/grpc"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// admitted is a unary server interceptor on the mounted plugin's primary gRPC server. It runs
// after the plugin admitted a frame (authenticated bind, strict admission, decoding) and before
// any author code, so it is the evidence that an operation reached the plugin: it records the Call
// there, and exactly there. The host's intent to send is not that evidence, and neither is its call
// having returned: a frame the host stopped waiting for (a cancelled or timed-out Issue, Renew or
// Resume) is recorded whenever it arrives, even after that call returned. The issuer may still run for
// it, as it may behind a real host: the request can reach the plugin, and the issuer can start, after
// the host stopped waiting; if the frame is still parked when the plugin sees the cancellation, the SDK
// refuses it at native entry and the issuer does not run. A host cannot tell which, so this record
// does not decide whether a pending ticket is spent; the host-side rule does (see Harness.Resume).
// Every refusal before anything left the host (an undeclared issuer or type, an unsupported renewal
// or revocation, a schema failure, a lost bind, a context which had already ended) happens before
// this interceptor and is never counted. The record is made before the plugin can run, so it
// precedes any callback the operation makes.
func (h *Harness) admitted(
	ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
) (any, error) {
	if call, ok := wireCall(info.FullMethod, req); ok {
		if hold := h.beforeAdmit.Load(); hold != nil && issuance(info.FullMethod) {
			(*hold)() // Test barrier; only in-package tests set it.
		}
		h.record(call)
	}
	return next(ctx, req)
}

// issuance reports whether the method asks an issuer to issue or renew a lease.
func issuance(method string) bool {
	return method == pb.CredentialPlugin_Issue_FullMethodName || method == pb.CredentialPlugin_Renew_FullMethodName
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
