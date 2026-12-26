package plugin

import (
	"context"
	"errors"
	"maps"
	"slices"
	"unicode"
	"unicode/utf8"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	grpcproto "google.golang.org/grpc/encoding/proto"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/types/known/anypb"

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

// The bounds of the field map of a classified error (ResourceOperationError.Fields).
// A map over any bound, or with a key that is not a JSON Pointer, is not carried: the
// receiver gets the classification and the sentence and no map.
const (
	// MaxErrorFields is the most entries a field map carries.
	MaxErrorFields = 32
	// MaxErrorFieldKeyBytes is the longest key: a JSON Pointer (RFC 6901) of 1 byte or more.
	MaxErrorFieldKeyBytes = 256
	// MaxErrorFieldValueBytes is the longest value: a public sentence of 1 byte or more.
	MaxErrorFieldValueBytes = 200
)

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

const actionOutcomeRefused = "refused"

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

// providerErrorCode is the class of what a provider did not classify. Its text never
// crosses as a sentence the host may show, and neither does a map.
const providerErrorCode = "PROVIDER_ERROR"

// fieldViolationFraming is the room the encoding of one entry may take beyond its key
// and value: two field tags, three length prefixes (a key and a value fit one or two
// bytes) and the tag of the entry itself.
const fieldViolationFraming = 16

// maxFieldsDetailBytes bounds the encoded BadRequest detail of a field map before it
// is decoded: every entry at its largest, with room for the framing of each.
const maxFieldsDetailBytes = MaxErrorFields * (MaxErrorFieldKeyBytes + MaxErrorFieldValueBytes + fieldViolationFraming)

// carriedFields returns the field map of a provider's classified error as it may
// cross the transport: the map itself when the class is reviewed (and is not
// PROVIDER_ERROR) and the map is within every bound, and nil otherwise. The caller
// sends it only beside a sentence that is carried. A map that breaks a bound is
// dropped whole, never cut.
func carriedFields(typed *resourcev2.ResourceOperationError) map[string]string {
	if typed == nil || !resourcev2.IsErrorCode(typed.Code) || typed.Code == providerErrorCode {
		return nil
	}
	return boundedFields(typed.Fields)
}

// boundedFields returns fields when every entry is within the bounds and no more
// than MaxErrorFields are present, and nil otherwise. An empty map is no map.
func boundedFields(fields map[string]string) map[string]string {
	if len(fields) == 0 || len(fields) > MaxErrorFields {
		return nil
	}
	for key, value := range fields {
		if !validFieldKey(key) || !validFieldValue(value) {
			return nil
		}
	}
	return fields
}

func validFieldValue(value string) bool {
	return value != "" && len(value) <= MaxErrorFieldValueBytes && plainText(value)
}

// plainText reports whether s is valid UTF-8 without a control character (NUL,
// newline, tab, DEL, the C1 range): a field's place and sentence are one plain line.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validFieldKey admits a JSON Pointer (RFC 6901) of 1 to MaxErrorFieldKeyBytes bytes:
// slash-led, with ~ only as ~0 or ~1.
func validFieldKey(key string) bool {
	if key == "" || len(key) > MaxErrorFieldKeyBytes || key[0] != '/' || !plainText(key) {
		return false
	}
	for i := range len(key) {
		if key[i] == '~' && (i+1 == len(key) || key[i+1] != '0' && key[i+1] != '1') {
			return false
		}
	}
	return true
}

// fieldViolations is a field map as the wire carries it, sorted by key.
func fieldViolations(fields map[string]string) *errdetails.BadRequest {
	keys := slices.Sorted(maps.Keys(fields))
	violations := make([]*errdetails.BadRequest_FieldViolation, 0, len(keys))
	for _, key := range keys {
		violations = append(violations, &errdetails.BadRequest_FieldViolation{Field: key, Description: fields[key]})
	}
	return &errdetails.BadRequest{FieldViolations: violations}
}

// decodedFields reads a field map from a BadRequest detail of a status, as it came
// off the wire. A detail over the encoded bound is not decoded, and one that does not
// decode is no map. A map over any bound, a duplicate key, a control character or a
// key that is not a JSON Pointer is dropped whole.
func decodedFields(raw *anypb.Any) map[string]string {
	if len(raw.GetValue()) > maxFieldsDetailBytes {
		return nil
	}
	detail := &errdetails.BadRequest{}
	if raw.UnmarshalTo(detail) != nil {
		return nil
	}
	violations := detail.GetFieldViolations()
	if len(violations) == 0 || len(violations) > MaxErrorFields {
		return nil
	}
	fields := make(map[string]string, len(violations))
	for _, violation := range violations {
		key := violation.GetField()
		if _, duplicate := fields[key]; duplicate {
			return nil
		}
		fields[key] = violation.GetDescription()
	}
	return boundedFields(fields)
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
	fields   map[string]string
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
		if failure.sentence != "" {
			failure.fields = carriedFields(typed)
		}
	}
	return failure
}

func wireStatus(ctx context.Context, operation string, err error, carrySentence bool) error {
	if err == nil {
		return nil
	}
	failure := classifyWire(ctx, operation, err, carrySentence)
	if failure.bare != nil {
		if !actionoutcome.IsUnknown(err) && !actionoutcome.IsRefused(err) {
			return failure.bare
		}
		// A status alone carries no mark.
		failure.code = bareClass(failure.bare)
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
	switch {
	case actionoutcome.IsUnknown(err):
		info.Metadata = map[string]string{actionOutcomeMetadata: actionOutcomeUnknown}
	case actionoutcome.IsRefused(err):
		info.Metadata = map[string]string{actionOutcomeMetadata: actionOutcomeRefused}
	}
	details := []protoadapt.MessageV1{info}
	if failure.sentence != "" {
		details = append(details, &errdetails.LocalizedMessage{Locale: errorMessageLocale, Message: failure.sentence})
	}
	if failure.sentence != "" && failure.fields != nil {
		details = append(details, fieldViolations(failure.fields))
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
	return &resourcev2.ResourceOperationError{Code: bareClass(failure.bare)}
}

// bareClass is the class of a failure that has only a status.
func bareClass(bare error) string {
	code := status.Code(bare)
	if code == codes.Canceled {
		return "CANCELLED"
	}
	if code == codes.DeadlineExceeded {
		return "TIMEOUT"
	}
	return "PROVIDER_ERROR"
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
	var fields map[string]string
	message, sawMessage, sawFields := "", false, false
	// The details are read as they came off the wire, so that the map is bounded
	// before it is decoded.
	for _, d := range st.Proto().GetDetails() {
		switch {
		case d.MessageIs(&errdetails.ErrorInfo{}):
			var detail errdetails.ErrorInfo
			if info == nil && d.UnmarshalTo(&detail) == nil && detail.GetDomain() == resourceErrorDomain {
				info = &detail
			}
		case d.MessageIs(&errdetails.LocalizedMessage{}):
			var detail errdetails.LocalizedMessage
			if !sawMessage && d.UnmarshalTo(&detail) == nil && detail.GetLocale() == errorMessageLocale {
				// The first English sentence decides, even when it is dropped: a later
				// one never takes its place.
				sawMessage = true
				message = boundedMessage(detail.GetMessage())
			}
		case d.MessageIs(&errdetails.BadRequest{}):
			if !sawFields {
				// The first map decides, even when it is dropped or does not decode: a
				// later one never takes its place.
				sawFields = true
				fields = decodedFields(d)
			}
		}
	}
	if info != nil {
		if !resourcev2.IsErrorCode(info.Reason) {
			return status.Error(codes.Internal, "invalid resource error classification")
		}
		// A map is a second channel for text like the sentence: it counts only beside
		// a sentence that was carried, and never for PROVIDER_ERROR.
		if message == "" || info.GetReason() == providerErrorCode {
			fields = nil
		}
		var result error = &resourcev2.ResourceOperationError{
			Err: err, Code: info.GetReason(), Message: message, Fields: fields,
		}
		switch info.GetMetadata()[actionOutcomeMetadata] {
		case actionOutcomeUnknown:
			result = actionoutcome.MarkUnknown(result)
		case actionOutcomeRefused:
			result = actionoutcome.MarkRefused(result)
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
