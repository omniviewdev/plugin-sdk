package hostgraph

import (
	"context"
	"errors"
	"unicode/utf8"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/protoadapt"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// errorMessageLocale marks the LocalizedMessage detail that carries the sentence of a classified error, beside the
// ErrorInfo detail that carries its code. The details ride in the gRPC status, so no message of the contract carries
// them, and a reader that does not know them skips them.
const errorMessageLocale = "en"

const (
	codeInternal  = "INTERNAL"
	codeTimeout   = "TIMEOUT"
	codeCancelled = "CANCELLED"
)

// carriedSentence returns the sentence of a classified error as it may cross: the sentence of a class that is
// reviewed, short enough and valid text.
func carriedSentence(typed *resourcev2.ResourceOperationError) string {
	if typed == nil || !resourcev2.IsErrorCode(typed.Code) || len(typed.Message) > MaxErrorMessageBytes ||
		!utf8.ValidString(typed.Message) {
		return ""
	}
	return typed.Message
}

// boundedSentence returns text when it may cross the binding, and the empty text when it may not.
func boundedSentence(text string) string {
	if len(text) > MaxErrorMessageBytes || !utf8.ValidString(text) {
		return ""
	}
	return text
}

// grpcCodeOf is the status code that carries a class of error.
func grpcCodeOf(code string) codes.Code {
	switch code {
	case "INVALID_REQUEST", "INVALID_INPUT", "FILTER_UNKNOWN_FIELD", "FILTER_INVALID_OPERATOR":
		return codes.InvalidArgument
	case "UNSUPPORTED":
		return codes.Unimplemented
	case "RESOURCE_LIMIT":
		return codes.ResourceExhausted
	case "NOT_FOUND":
		return codes.NotFound
	case "ALREADY_EXISTS":
		return codes.AlreadyExists
	case "UNAUTHORIZED":
		return codes.Unauthenticated
	case "FORBIDDEN", "PERMISSION_DENIED":
		return codes.PermissionDenied
	case "CONFLICT":
		return codes.Aborted
	case "UNAVAILABLE", "CONNECTION_ERROR", "CERTIFICATE_ERROR":
		return codes.Unavailable
	case "CONTINUATION_EXPIRED", "RESET_REQUIRED", "PARTIAL_RESULT":
		return codes.FailedPrecondition
	case codeCancelled:
		return codes.Canceled
	case codeTimeout:
		return codes.DeadlineExceeded
	}
	return codes.Internal
}

// statusOf maps the error of the host's service to the status that crosses the binding: the code of a reviewed class
// and its sentence. What the service did not classify is INTERNAL with no sentence, so that the text of an unclassified
// error never reaches a plugin. A cancelled or expired context keeps its own status.
func statusOf(err error) error {
	if err == nil {
		return nil
	}
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) {
		switch {
		case errors.Is(err, ErrUnavailable):
			return status.Error(codes.Unavailable, "The host graph service is unavailable.")
		case errors.Is(err, context.Canceled):
			return status.Error(codes.Canceled, "The call was cancelled.")
		case errors.Is(err, context.DeadlineExceeded):
			return status.Error(codes.DeadlineExceeded, "The call timed out.")
		}
		typed = nil
	}
	code := codeInternal
	if typed != nil && resourcev2.IsErrorCode(typed.Code) {
		code = typed.Code
	}
	details := []protoadapt.MessageV1{&errdetails.ErrorInfo{Reason: code, Domain: ErrorDomain}}
	if sentence := carriedSentence(typed); sentence != "" {
		details = append(details, &errdetails.LocalizedMessage{Locale: errorMessageLocale, Message: sentence})
	}
	failed := status.New(grpcCodeOf(code), "The host graph call failed.")
	detailed, withErr := failed.WithDetails(details...)
	if withErr != nil {
		return failed.Err()
	}
	return detailed.Err()
}

// errorOf maps the error of a call across the binding to the SDK's vocabulary: a *resourcev2.ResourceOperationError
// with the code the host gave, and its sentence when it carried one. A cancelled context is the error of the context.
func errorOf(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	failed, ok := status.FromError(err)
	if !ok {
		return resourcev2.NewError(codeInternal, "The host graph call failed.")
	}
	var code, sentence string
	for _, detail := range failed.Details() {
		switch typed := detail.(type) {
		case *errdetails.ErrorInfo:
			if code == "" && typed.GetDomain() == ErrorDomain && resourcev2.IsErrorCode(typed.GetReason()) {
				code = typed.GetReason()
			}
		case *errdetails.LocalizedMessage:
			if sentence == "" && typed.GetLocale() == errorMessageLocale {
				sentence = boundedSentence(typed.GetMessage())
			}
		}
	}
	if code == "" {
		code = codeOfStatus(failed.Code())
	}
	return &resourcev2.ResourceOperationError{Err: err, Code: code, Message: sentence}
}

// codeOfStatus is the class of a status that no host detail classified: a transport failure, a host that does not
// serve the call, or a bound of the server's own that refused it, such as the largest message the host receives.
func codeOfStatus(code codes.Code) string {
	switch code {
	case codes.Canceled:
		return codeCancelled
	case codes.DeadlineExceeded:
		return codeTimeout
	case codes.Unavailable:
		return "UNAVAILABLE"
	case codes.Unimplemented:
		return "UNSUPPORTED"
	case codes.ResourceExhausted:
		return "RESOURCE_LIMIT"
	case codes.OK, codes.Unknown, codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.PermissionDenied,
		codes.FailedPrecondition, codes.Aborted, codes.OutOfRange, codes.Internal, codes.DataLoss,
		codes.Unauthenticated:
	}
	return codeInternal
}

// answerError is the error of an answer that the SDK does not accept: the host's fault, said without the text.
func answerError(err error) error {
	if errors.Is(err, errWire) {
		return &resourcev2.ResourceOperationError{
			Err:     err,
			Code:    codeInternal,
			Message: "The host answered with a value the SDK does not accept.",
		}
	}
	return err
}

// requestError is the error of a request that the server does not accept: the plugin's fault.
func requestError(err error) error {
	if errors.Is(err, errWire) {
		return &resourcev2.ResourceOperationError{
			Err:     err,
			Code:    "INVALID_REQUEST",
			Message: "The request is not valid.",
		}
	}
	return err
}
