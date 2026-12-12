package plugin

import (
	"context"
	"errors"
	"unicode/utf8"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	grpcproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// envelope retains admission failure within a single RPC, without global state.
type envelope struct {
	message          proto.Message
	err              error
	legacyExec       bool
	forceStrict      bool
	legacyValidator  func([]byte) error
	sourceBatchLimit int
}
type strictCodec struct{ fallback encoding.CodecV2 }

// init installs raw-wire admission before gRPC can decode strict requests or replies.
//
//nolint:gochecknoinits // gRPC's process-wide codec registry must be set before either clients or servers start.
func init() {
	encoding.RegisterCodecV2(strictCodec{fallback: encoding.GetCodecV2(grpcproto.Name)})
}

func (c strictCodec) Name() string { return grpcproto.Name }
func (c strictCodec) Marshal(v any) (mem.BufferSlice, error) {
	if e, ok := v.(*envelope); ok {
		v = e.message
	}
	return c.fallback.Marshal(v)
}

func (c strictCodec) Unmarshal(data mem.BufferSlice, v any) error {
	e, wrapped := v.(*envelope)
	var p proto.Message
	if wrapped {
		p = e.message
	} else {
		p, _ = v.(proto.Message)
	}
	if !wrapped && p != nil && legacyUtilityRequest(p.ProtoReflect().Descriptor()) {
		return c.fallback.Unmarshal(data, v)
	}
	if !strictDecode(p, e, wrapped) {
		return c.fallback.Unmarshal(data, v)
	}
	err := decodeResource(data, p, e, wrapped)
	if err != nil {
		if resourcev2.ErrorCode(err) == "INTERNAL" {
			err = invalid("malformed resource protobuf")
		}
		if wrapped {
			e.err = err
			return nil
		}
		return rpcError(err)
	}
	return nil
}

func strictDecode(p proto.Message, e *envelope, wrapped bool) bool {
	if p == nil {
		return false
	}
	return strictRoot(p.ProtoReflect().Descriptor()) ||
		wrapped && (e.legacyExec || e.forceStrict || e.legacyValidator != nil)
}

func decodeResource(data mem.BufferSlice, p proto.Message, e *envelope, wrapped bool) error {
	descriptor := p.ProtoReflect().Descriptor()
	if err := admitFrameSize(data.Len(), descriptor); err != nil {
		return err
	}
	switch descriptor.FullName() {
	case "omniview.resource.v2.SourceOpenRequest":
		if data.Len() > 256<<10 {
			return limited("source open exceeds byte limit")
		}
	case "omniview.resource.v2.SourceFrame":
		if data.Len() > resourcev2.MaxSourceFrameBytes {
			return limited("source frame exceeds byte limit")
		}
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	var err error
	switch {
	case wrapped && descriptor.ParentFile().Package() == credentialwire.Namespace:
		// Credential frames have no legacy lane, even inside a utility envelope.
		err = ValidateWire(buf.ReadOnlyData(), descriptor)
	case wrapped && e.legacyValidator != nil:
		err = e.legacyValidator(buf.ReadOnlyData())
	case wrapped && e.legacyExec:
		err = ValidateLegacyExecWire(buf.ReadOnlyData())
	case wrapped && e.sourceBatchLimit > 0:
		err = validateWire(buf.ReadOnlyData(), descriptor, e.sourceBatchLimit)
	default:
		err = ValidateWire(buf.ReadOnlyData(), descriptor)
	}
	if err != nil {
		return err
	}
	return proto.Unmarshal(buf.ReadOnlyData(), p)
}

// MaxErrorMessageBytes bounds the sentence a classified error carries across the
// resource transport. Text that is longer, or not valid UTF-8, is not carried: the
// receiver gets the classification and no sentence.
const MaxErrorMessageBytes = 2048

// errorMessageLocale marks the LocalizedMessage detail that carries a provider's
// sentence. The detail rides in the gRPC status beside the ErrorInfo that carries
// the classification; it is not a field of any resource message, so the strict
// admission of resource messages never sees it, and a reader that does not know
// it skips it.
const errorMessageLocale = "en"

// ErrorInfo metadata keeps uncertainty separate from the reason. In
// particular, a post-dispatch RESET_REQUIRED still invalidates the old pin.
const actionOutcomeMetadata = "action_outcome"
const actionOutcomeUnknown = "unknown"

// carriedMessage returns the sentence of a provider's classified error as it may
// cross the transport. A nil error, an error without Message, and an error of a class
// that is not reviewed (the encoder sends INTERNAL for it) carry none. Title and
// Suggestions never cross: the host owns the title of a class, and its advice.
func carriedMessage(typed *resourcev2.ResourceOperationError) string {
	if typed == nil || !resourcev2.IsErrorCode(typed.Code) {
		return ""
	}
	return boundedMessage(typed.Message)
}

// boundedMessage returns message when it may cross the transport, and "" otherwise.
func boundedMessage(message string) string {
	if len(message) > MaxErrorMessageBytes || !utf8.ValidString(message) {
		return ""
	}
	return message
}

// rpcError maps an error the SDK itself raised (admission, session, version) to its
// wire status. It carries the classification only: the text of such an error is the
// SDK's, and the sibling services that share this encoder through ResourceRPCError
// have never carried text.
func rpcError(err error) error { return wireStatus(context.Background(), "", err, false) }

// rpcErrorContext maps an error a provider returned to its wire status. It carries
// the classification and, when the provider's error has one, its sentence. When it
// masks provider text it records the mask on the span in ctx; operation names the
// RPC when known.
func rpcErrorContext(ctx context.Context, operation string, err error) error {
	return wireStatus(ctx, operation, err, true)
}

// wireFailure is a provider's error as the transport carries it: a bare gRPC
// status, for a cancellation, a timeout or a transport failure that has no resource
// classification, or a reviewed class with the sentence that may cross.
type wireFailure struct {
	bare     error
	code     string
	sentence string
}

// classifyWire decides what of err crosses the transport: its class and, when
// carrySentence is set and the class is reviewed, its sentence. What the provider
// did not classify is masked as PROVIDER_ERROR with no sentence, and the mask is
// recorded on the span in ctx.
func classifyWire(ctx context.Context, operation string, err error, carrySentence bool) wireFailure {
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) || typed == nil {
		if errors.Is(err, context.Canceled) {
			return wireFailure{bare: status.Error(codes.Canceled, "resource call cancelled")}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return wireFailure{bare: status.Error(codes.DeadlineExceeded, "resource call timed out")}
		}
		if st, ok := status.FromError(err); ok {
			recordErrorMasked(ctx, operation, err, st.Code().String(), "")
			return wireFailure{bare: status.Error(st.Code(), "resource transport failed")}
		}
		recordErrorMasked(ctx, operation, err, "", "PROVIDER_ERROR")
		return wireFailure{code: "PROVIDER_ERROR"}
	}
	failure := wireFailure{code: resourcev2.ErrorCode(err)}
	if carrySentence {
		failure.sentence = carriedMessage(typed)
	}
	return failure
}

func wireStatus(ctx context.Context, operation string, err error, carrySentence bool) error {
	if err == nil {
		return nil
	}
	failure := classifyWire(ctx, operation, err, carrySentence)
	if failure.bare != nil {
		return failure.bare
	}
	grpcCode := codes.Internal
	switch failure.code {
	case "INVALID_REQUEST", "INVALID_INPUT", "FILTER_UNKNOWN_FIELD", "FILTER_INVALID_OPERATOR":
		grpcCode = codes.InvalidArgument
	case "UNSUPPORTED":
		grpcCode = codes.Unimplemented
	case "RESOURCE_LIMIT":
		grpcCode = codes.ResourceExhausted
	case "NOT_FOUND":
		grpcCode = codes.NotFound
	case "ALREADY_EXISTS":
		grpcCode = codes.AlreadyExists
	case "UNAUTHORIZED":
		grpcCode = codes.Unauthenticated
	case "FORBIDDEN", "PERMISSION_DENIED":
		grpcCode = codes.PermissionDenied
	case "CONFLICT":
		grpcCode = codes.Aborted
	case "UNAVAILABLE", "CONNECTION_ERROR", "CERTIFICATE_ERROR":
		grpcCode = codes.Unavailable
	case "CONTINUATION_EXPIRED", "RESET_REQUIRED", "PARTIAL_RESULT":
		grpcCode = codes.FailedPrecondition
	case "CANCELLED":
		grpcCode = codes.Canceled
	case "TIMEOUT":
		grpcCode = codes.DeadlineExceeded
	}
	info := &errdetails.ErrorInfo{Reason: failure.code, Domain: resourceErrorDomain}
	if actionoutcome.IsUnknown(err) {
		info.Metadata = map[string]string{actionOutcomeMetadata: actionOutcomeUnknown}
	}
	details := []protoadapt.MessageV1{info}
	if failure.sentence != "" {
		details = append(details, &errdetails.LocalizedMessage{Locale: errorMessageLocale, Message: failure.sentence})
	}
	s := status.New(grpcCode, "resource operation failed")
	detailed, e := s.WithDetails(details...)
	if e != nil {
		return s.Err()
	}
	return detailed.Err()
}

// actionFailure is the error an error event carries for err, which the producer of
// a streaming action returned: the classification the status of the same error
// would carry and, when its class is reviewed and the text may cross, its sentence.
// A cancellation and a timeout keep their class. What the provider did not classify
// is PROVIDER_ERROR with no sentence, as it is in a status. Title and Suggestions
// never cross.
func actionFailure(ctx context.Context, err error) *resourcev2.ResourceOperationError {
	failure := classifyWire(ctx, "stream_action", err, true)
	if failure.bare == nil {
		return &resourcev2.ResourceOperationError{Code: failure.code, Message: failure.sentence}
	}
	code := status.Code(failure.bare)
	if code == codes.Canceled {
		return &resourcev2.ResourceOperationError{Code: "CANCELLED"}
	}
	if code == codes.DeadlineExceeded {
		return &resourcev2.ResourceOperationError{Code: "TIMEOUT"}
	}
	return &resourcev2.ResourceOperationError{Code: "PROVIDER_ERROR"}
}

func domainError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "resource call cancelled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "resource call timed out")
	}
	st, ok := status.FromError(err)
	if !ok {
		recordErrorMasked(context.Background(), "client", err, codes.Unknown.String(), "")
		return status.Error(codes.Unknown, "resource transport failed")
	}
	var info *errdetails.ErrorInfo
	message, sawMessage := "", false
	for _, d := range st.Details() {
		switch detail := d.(type) {
		case *errdetails.ErrorInfo:
			if info == nil && detail.Domain == resourceErrorDomain {
				info = detail
			}
		case *errdetails.LocalizedMessage:
			if !sawMessage && detail.GetLocale() == errorMessageLocale {
				// The first English sentence decides, even when it is dropped: a later
				// one never takes its place.
				sawMessage = true
				message = boundedMessage(detail.GetMessage())
			}
		}
	}
	if info != nil {
		if !resourcev2.IsErrorCode(info.Reason) {
			return status.Error(codes.Internal, "invalid resource error classification")
		}
		var result error = &resourcev2.ResourceOperationError{Err: err, Code: info.Reason, Message: message}
		if info.Metadata[actionOutcomeMetadata] == actionOutcomeUnknown {
			result = actionoutcome.MarkUnknown(result)
		}
		return result
	}
	recordErrorMasked(context.Background(), "client", err, st.Code().String(), "")
	return status.Error(st.Code(), "resource transport failed")
}

func responseError(message proto.Message, err error) error {
	if err != nil {
		return err
	}
	if proto.Size(message) > MaxWireBytes {
		return limited("encoded resource frame exceeds limit")
	}
	return nil
}

func sendResource(stream interface{ SendMsg(any) error }, message proto.Message) error {
	if err := responseError(message, nil); err != nil {
		return err
	}
	return stream.SendMsg(message)
}
