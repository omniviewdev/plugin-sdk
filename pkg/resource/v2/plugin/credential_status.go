package plugin

import (
	"context"
	"encoding/binary"
	"errors"
	"unicode/utf8"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	credentialpb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const (
	// One KiB covers the two Any envelopes, the reason, and three maximum-length
	// identifiers. This bounds the complete encoded google.rpc.Status, not each detail.
	maxCredentialStatusBytes = 1 << 10
	credentialFailureURL     = "type.googleapis.com/" + credentialwire.Namespace + ".CredentialFailure"
	credentialErrorInfoURL   = "type.googleapis.com/google.rpc.ErrorInfo"

	// Only these one-byte protobuf tags occur in the admitted Status, Any and ErrorInfo shapes.
	statusCodeTag    = 0x08 // Status.code: field 1, varint.
	firstStringTag   = 0x0a // Any.type_url / ErrorInfo.reason: field 1, bytes.
	secondStringTag  = 0x12 // Status.message / Any.value / ErrorInfo.domain: field 2, bytes.
	statusDetailsTag = 0x1a // Status.details: field 3, bytes.
)

// CredentialRPCError encodes a credential service failure with a fixed message and
// exactly two classified details. An invalid local failure yields Internal without
// details. Return cancellation, deadlines and unrelated errors on their own paths.
func CredentialRPCError(failure *credentialpb.CredentialFailure) error {
	if p := credentialFailureStatus(failure); p != nil {
		return status.ErrorProto(p)
	}
	return status.Error(codes.Internal, "invalid credential failure")
}

func credentialFailureStatus(failure *credentialpb.CredentialFailure) *statuspb.Status {
	class := credentialStatusCode(failure.GetCode())
	if class == codes.Internal || proto.Size(failure) > maxCredentialStatusBytes {
		return nil
	}
	// Unknown storage can even contain the tag of an otherwise absent known field.
	// Do not let marshaling silently promote it into an instruction from this server.
	if len(failure.ProtoReflect().GetUnknown()) != 0 {
		return nil
	}
	if issuer := failure.GetSuggestedIssuer(); issuer != nil && len(issuer.ProtoReflect().GetUnknown()) != 0 {
		return nil
	}
	body, err := proto.Marshal(failure)
	if err != nil || ValidateWire(body, failure.ProtoReflect().Descriptor()) != nil {
		return nil
	}
	info, err := proto.Marshal(&errdetails.ErrorInfo{Domain: credentialwire.Namespace, Reason: failure.GetCode()})
	if err != nil {
		return nil
	}
	p := &statuspb.Status{
		Code:    int32(class), // #nosec G115 -- Only Unauthenticated and PermissionDenied reach here.
		Message: "credential request failed",
		Details: []*anypb.Any{{TypeUrl: credentialErrorInfoURL, Value: info}, {TypeUrl: credentialFailureURL, Value: body}},
	}
	if proto.Size(p) > maxCredentialStatusBytes {
		return nil
	}
	return p
}

// CredentialFailureFromError admits the error and original trailer from the same
// completed credential RPC. Capture grpc.Trailer(&md) for a unary call, or use
// stream.Trailer() after the terminal Recv. An error alone has lost wire information.
// False leaves callers only the gRPC class. Never display peer text or treat a
// suggestion as a grant. The channel must separately bound HTTP/2 header lists.
func CredentialFailureFromError(err error, trailer metadata.MD) (*credentialpb.CredentialFailure, bool) {
	values := trailer.Get("grpc-status-details-bin")
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > maxCredentialStatusBytes {
		return nil, false
	}
	s := credentialTransportStatus(err)
	if s == nil {
		return nil, false
	}
	class := s.Code()
	if (class != codes.Unauthenticated && class != codes.PermissionDenied) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, false
	}
	// Status.Proto() would clone the peer's already-decoded details and erase
	// duplicate outer fields. Borrow slices of the bounded trailer string instead.
	var envelope receivedCredentialStatus
	for raw := values[0]; len(raw) != 0; {
		n := envelope.consume(raw, class)
		if n == 0 {
			return nil, false
		}
		raw = raw[n:]
	}
	if !envelope.hasCode || envelope.reason == "" || envelope.failure == "" {
		return nil, false
	}
	data := []byte(envelope.failure)
	d := (*credentialpb.CredentialFailure)(nil).ProtoReflect().Descriptor()
	if ValidateWire(data, d) != nil || rawEntryKey(data) != envelope.reason {
		return nil, false
	}
	var failure credentialpb.CredentialFailure
	if proto.Unmarshal(data, &failure) != nil {
		return nil, false
	}
	return &failure, true
}

// Follow single-error wrappers without invoking Error or cloning a wrapped
// status as status.FromError does. A joined error has no single RPC verdict.
func credentialTransportStatus(err error) *status.Status {
	for ; err != nil; err = errors.Unwrap(err) {
		if e, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
			return e.GRPCStatus()
		}
	}
	return nil
}

func credentialStatusCode(reason string) codes.Code {
	switch reason {
	case credentialwire.CredentialRequired, credentialwire.ReauthenticationRequired:
		return codes.Unauthenticated
	case credentialwire.AccessRequired:
		return codes.PermissionDenied
	default:
		return codes.Internal
	}
}

type receivedCredentialStatus struct {
	hasCode, hasMessage bool
	reason, failure     string
}

// consume reads one original Status field. Return zero on the first malformed
// or unexpected field; a third detail is refused without reading its payload.
func (s *receivedCredentialStatus) consume(field string, class codes.Code) int {
	switch field[0] {
	case statusCodeTag:
		// The two admitted gRPC classes each have a one-byte canonical varint.
		const codeFieldBytes = 2 // tag + value
		if s.hasCode || len(field) < codeFieldBytes || codes.Code(field[1]) != class {
			return 0
		}
		s.hasCode = true
		return codeFieldBytes
	case secondStringTag:
		if s.hasMessage {
			return 0
		}
		value, n := credentialStatusBlob(field)
		if !utf8.ValidString(value) {
			return 0
		}
		s.hasMessage = true
		return n
	case statusDetailsTag:
		if s.reason != "" && s.failure != "" {
			return 0
		}
		value, n := credentialStatusBlob(field)
		if !s.addDetail(value, class) {
			return 0
		}
		return n
	default:
		return 0
	}
}

func (s *receivedCredentialStatus) addDetail(data string, class codes.Code) bool {
	typeURL, value := credentialStatusPair(data)
	switch typeURL {
	case credentialErrorInfoURL:
		if s.reason != "" {
			return false
		}
		reason, domain := credentialStatusPair(value)
		if domain != credentialwire.Namespace || credentialStatusCode(reason) != class {
			return false
		}
		s.reason = reason
	case credentialFailureURL:
		if s.failure != "" {
			return false
		}
		s.failure = value
	default:
		return false
	}
	return true
}

// Both allowed Any envelopes and ErrorInfo consist of exactly two nonempty
// length-delimited fields, in either order. Do not let a decoder merge them.
func credentialStatusPair(data string) (string, string) {
	if len(data) == 0 || (data[0] != firstStringTag && data[0] != secondStringTag) {
		return "", ""
	}
	first, n := credentialStatusBlob(data)
	if first == "" || n == len(data) {
		return "", ""
	}
	rest := data[n:]
	if rest[0] == data[0] || (rest[0] != firstStringTag && rest[0] != secondStringTag) {
		return "", ""
	}
	second, m := credentialStatusBlob(rest)
	if second == "" || m != len(rest) {
		return "", ""
	}
	if data[0] == firstStringTag {
		return first, second
	}
	return second, first
}

// Borrow one length-delimited value after its single-byte tag. Inspect at most
// a varint's worth of length bytes; never copy a detail or read beyond the frame.
func credentialStatusBlob(field string) (string, int) {
	size, prefix := binary.Uvarint([]byte(field[1:min(len(field), 1+binary.MaxVarintLen64)]))
	if prefix <= 0 || size > maxCredentialStatusBytes || prefix != protowire.SizeVarint(size) {
		return "", 0
	}
	start := 1 + prefix
	end := start + int(size)
	if end > len(field) {
		return "", 0
	}
	return field[start:end], end
}
