package credential

import (
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protopath"
	"google.golang.org/protobuf/reflect/protorange"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// MethodDesc provides short names, not the generated full method paths.
const (
	methodNegotiate = "Negotiate"
	methodDescribe  = "Describe"
	methodIssue     = "Issue"
	methodRenew     = "Renew"
	methodRevoke    = "Revoke"
	methodObserve   = "Observe"
)

// Select the concrete generated reply for the original method, even when no
// native handler ran. A different message can have a compatible protobuf encoding.
func interceptedReplyAdmission(method string, out any) error {
	var msg proto.Message
	switch method {
	case "AttachSources", "Validate", "Invalidate":
		msg, _ = out.(*pb.Version)
	case methodDescribe:
		msg, _ = out.(*pb.Description)
	case "Import":
		msg, _ = out.(*pb.ImportDrafts)
	case methodIssue, methodRenew:
		msg, _ = out.(*pb.IssueResult)
	case methodRevoke, methodObserve:
		msg, _ = out.(*pb.Observation)
	case "Get":
		msg, _ = out.(*pb.LeaseReply)
	case "Prompt":
		msg, _ = out.(*pb.PromptReply)
	}
	return replyWireAdmission(msg)
}

// Unknown bytes can encode extra known fields outside the Go projection being
// authorized. Refuse them throughout middleware-visible replies. Never encode
// a second copy of material, issuer state or a pending handle for these checks.
func replyWireAdmission(msg proto.Message) error {
	if msg == nil || !msg.ProtoReflect().IsValid() {
		return classError(codes.DataLoss)
	}
	if issue, ok := msg.(*pb.IssueResult); ok && !hasIssueOutcome(issue) {
		return classError(codes.DataLoss)
	}
	if lease, ok := msg.(*pb.LeaseReply); ok {
		return leaseReplyAdmission(lease)
	}
	if proto.Size(msg) > cw.MaxFrameBytes {
		return classError(codes.ResourceExhausted)
	}
	if err := rejectUnknownReplyFields(msg); err != nil {
		return err
	}
	switch r := msg.(type) {
	case *pb.IssueResult:
		return issuedWireAdmission(r)
	case *pb.ImportDrafts:
		return draftsWireAdmission(r)
	default:
		return frameAdmission(msg)
	}
}

func rejectUnknownReplyFields(msg proto.Message) error {
	return protorange.Range(msg.ProtoReflect(), func(v protopath.Values) error {
		if v.Index(-1).Step.Kind() == protopath.UnknownAccessStep {
			return classError(codes.DataLoss)
		}
		return nil
	})
}

// A Go interceptor can put a typed nil in a oneof: generated getters then
// dereference a nil wrapper. Such an object is not an admitted wire outcome.
func hasIssueOutcome(r *pb.IssueResult) bool {
	switch v := r.GetOutcome().(type) {
	case *pb.IssueResult_Issued:
		return v != nil && v.Issued != nil
	case *pb.IssueResult_Pending:
		return v != nil && v.Pending != nil
	default:
		return false
	}
}

// Check actual secret lengths in place. Preserve every map entry in the small
// admission projection, so the existing raw policy checks its keys, total field
// and node budgets, and the surrounding schema exactly as for a received frame.
func materialShape(m *pb.Material) (*pb.Material, error) {
	if m == nil || len(m.GetFields()) > cw.MaxMaterialFields {
		return nil, classError(codes.DataLoss)
	}
	shape := &pb.Material{}
	if len(m.GetFields()) != 0 {
		shape.Fields = make(map[string][]byte, len(m.GetFields()))
	}
	for k, v := range m.GetFields() {
		if len(v) > cw.MaxMaterialBytes {
			return nil, classError(codes.DataLoss)
		}
		shape.Fields[k] = nil
	}
	return shape, nil
}

func issuedWireAdmission(r *pb.IssueResult) error {
	shape := &pb.IssueResult{Version: r.GetVersion()}
	switch {
	case r.GetPending() != nil:
		p := r.GetPending()
		if len(p.GetHandle()) == 0 || len(p.GetHandle()) > cw.MaxPendingBytes {
			return classError(codes.DataLoss)
		}
		shape.Outcome = &pb.IssueResult_Pending{Pending: &pb.Pending{Handle: []byte{0}, RetryAfter: p.GetRetryAfter()}}
	case r.GetIssued() != nil:
		i := r.GetIssued()
		if len(i.GetIssuerPrivateState()) > cw.MaxPrivateStateBytes ||
			len(i.GetRevocationHandle()) > cw.MaxRevocationHandleBytes {
			return classError(codes.DataLoss)
		}
		m, err := materialShape(i.GetMaterial())
		if err != nil {
			return err
		}
		issued := &pb.Issued{Material: m, Expiry: i.GetExpiry(), RenewAfter: i.GetRenewAfter(),
			Renewable: i.GetRenewable(), MaxTtl: i.GetMaxTtl(), Target: i.GetTarget(), Unrevocable: i.GetUnrevocable()}
		if len(i.GetIssuerPrivateState()) != 0 {
			issued.IssuerPrivateState = []byte{0}
		}
		if len(i.GetRevocationHandle()) != 0 {
			issued.RevocationHandle = []byte{0}
		}
		shape.Outcome = &pb.IssueResult_Issued{Issued: issued}
	default:
		return classError(codes.DataLoss)
	}
	return frameAdmission(shape)
}

func draftsWireAdmission(r *pb.ImportDrafts) error {
	if len(r.GetCredentials()) > cw.MaxImportDrafts || len(r.GetConnections()) > cw.MaxImportDrafts {
		return classError(codes.DataLoss)
	}
	shape := &pb.ImportDrafts{Version: r.GetVersion(), Connections: r.GetConnections()}
	if n := len(r.GetCredentials()); n != 0 {
		shape.Credentials = make([]*pb.CredentialDraft, n)
	}
	for i, d := range r.GetCredentials() {
		m, err := materialShape(d.GetMaterial())
		if err != nil {
			return err
		}
		shape.Credentials[i] = &pb.CredentialDraft{LocalKey: d.GetLocalKey(), Metadata: d.GetMetadata(), Material: m}
	}
	return frameAdmission(shape)
}
