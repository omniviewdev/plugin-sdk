package signals

import (
	"context"
	"errors"
)

// ProviderErrorKind is how a read of a provider failed, in the classes that the host tells apart. A provider says it by
// returning one of the typed errors of this file, and the transport turns the kind into a gRPC code and the sentence of
// the kind. The host trusts only the code: it never reads a word of what a provider wrote about a failure, so that a
// provider's text, which may hold a token, a path or a hostile string, never becomes a sentence that a window or an
// agent shows.
type ProviderErrorKind string

// The kinds of a failure, which the hub's error table reads as unsupported, not found, invalid, unavailable, deadline,
// too large, denied and failed.
const (
	// FailUnsupported is a read that the provider does not serve.
	FailUnsupported ProviderErrorKind = "unsupported"
	// FailNotFound is a connection, a subject or a signal that the provider does not know.
	FailNotFound ProviderErrorKind = "notFound"
	// FailInvalid is a request that the provider refuses as it is.
	FailInvalid ProviderErrorKind = "invalid"
	// FailUnavailable is a source that the provider could not reach.
	FailUnavailable ProviderErrorKind = "unavailable"
	// FailDeadline is a read that was not answered in time.
	FailDeadline ProviderErrorKind = "deadline"
	// FailTooLarge is an answer that is more than the provider or the host holds.
	FailTooLarge ProviderErrorKind = "tooLarge"
	// FailCanceled is a read that its caller gave up.
	FailCanceled ProviderErrorKind = "canceled"
	// FailDenied is a read that the source refused to this credential.
	FailDenied ProviderErrorKind = "denied"
	// FailInternal is every other failure: an error that is not typed, and a provider that broke the contract.
	FailInternal ProviderErrorKind = "internal"
)

// ProviderErrorKinds returns every kind.
func ProviderErrorKinds() []ProviderErrorKind {
	return []ProviderErrorKind{
		FailUnsupported, FailNotFound, FailInvalid, FailUnavailable, FailDeadline, FailTooLarge, FailCanceled, FailDenied,
		FailInternal,
	}
}

// Sentence returns the words that the host shows for the kind. They are this package's, and a kind that is no kind says
// the words of a failure.
func (k ProviderErrorKind) Sentence() string {
	switch k {
	case FailUnsupported:
		return "the provider does not serve this read"
	case FailNotFound:
		return "the provider does not know what was asked for"
	case FailInvalid:
		return "the provider refused the request"
	case FailUnavailable:
		return "the provider could not reach its source"
	case FailDeadline:
		return "the provider did not answer in time"
	case FailTooLarge:
		return "the answer is larger than the provider can send"
	case FailCanceled:
		return "the read was canceled"
	case FailDenied:
		return "the provider was not allowed to read this"
	case FailInternal:
	}
	return "the provider failed"
}

// ProviderError is a failure of a read that a provider names by its kind. Its message is the sentence of the kind and
// never the cause, which stays with the provider: errors.Is and errors.As reach the cause through Unwrap, for the
// provider's own code, and nothing of it is sent.
type ProviderError struct {
	kind  ProviderErrorKind
	cause error
}

// Error returns the sentence of the kind.
func (e *ProviderError) Error() string { return e.kind.Sentence() }

// Unwrap returns the cause, which may be nil.
func (e *ProviderError) Unwrap() error { return e.cause }

// Kind returns the kind of the failure.
func (e *ProviderError) Kind() ProviderErrorKind { return e.kind }

// Unsupported returns the error of a read that the provider does not serve. The cause is the provider's own, and may be
// nil.
func Unsupported(cause error) error { return &ProviderError{kind: FailUnsupported, cause: cause} }

// NotFound returns the error of a connection, a subject or a signal that the provider does not know.
func NotFound(cause error) error { return &ProviderError{kind: FailNotFound, cause: cause} }

// Invalid returns the error of a request that the provider refuses as it is.
func Invalid(cause error) error { return &ProviderError{kind: FailInvalid, cause: cause} }

// Unavailable returns the error of a source that the provider could not reach.
func Unavailable(cause error) error { return &ProviderError{kind: FailUnavailable, cause: cause} }

// DeadlineExceeded returns the error of a read that was not answered in time.
func DeadlineExceeded(cause error) error { return &ProviderError{kind: FailDeadline, cause: cause} }

// TooLarge returns the error of an answer that is more than the provider can send.
func TooLarge(cause error) error { return &ProviderError{kind: FailTooLarge, cause: cause} }

// Denied returns the error of a read that the source refused: the credential is not accepted or is not allowed to do
// it, such as an HTTP 401 or 403. A person is then told that access was denied, and not that the read is not
// supported or that the source could not be reached.
func Denied(cause error) error { return &ProviderError{kind: FailDenied, cause: cause} }

// ProviderErrorKindOf returns the kind of a failure: the kind of the first typed error in the chain, FailDeadline for a
// context that ran out and FailCanceled for one that was canceled, and FailInternal for every other error. A typed
// error is read before a context error that is its cause.
func ProviderErrorKindOf(err error) ProviderErrorKind {
	var typed *ProviderError
	switch {
	case err == nil:
		return FailInternal
	case errors.As(err, &typed):
		return typed.kind
	case errors.Is(err, context.DeadlineExceeded):
		return FailDeadline
	case errors.Is(err, context.Canceled):
		return FailCanceled
	}
	return FailInternal
}
