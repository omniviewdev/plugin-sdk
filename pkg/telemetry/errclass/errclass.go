// Package errclass turns an error into the bounded outcome and error type that
// telemetry carries. Host, SDK and plugins share it, so a "not found" reads the
// same on every span, metric and log line, and no error text ever leaves the
// machine through a classification.
package errclass

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Attribute keys, as the telemetry registry declares them.
const (
	// KeyOutcome is the operation's outcome: one of the Outcome values.
	KeyOutcome = "omniview.outcome"
	// KeyErrorType is the bounded error class: one of the Type values.
	KeyErrorType = "error.type"
	// KeyGoType is the innermost error's Go type. It is local data: the policy
	// exporters strip it before anything leaves the machine.
	KeyGoType = "omniview.error.go_type"
)

// Values of KeyOutcome.
const (
	OutcomeSuccess  = "success"
	OutcomeError    = "error"
	OutcomeCanceled = "canceled"
	OutcomeTimeout  = "timeout"
)

// Values of KeyErrorType.
const (
	TypeNotFound     = "not_found"
	TypeUnauthorized = "unauthorized"
	TypeForbidden    = "forbidden"
	TypeConflict     = "conflict"
	TypeInvalid      = "invalid"
	TypeUnavailable  = "unavailable"
	TypeTimeout      = "timeout"
	TypeCanceled     = "canceled"
	TypeInternal     = "internal"
	TypeUnknown      = "unknown"
)

// Class is the classification of one error. A nil error classifies as
// Success().
type Class struct {
	Outcome   string
	ErrorType string
}

// Success returns the class of a nil error.
func Success() Class { return Class{Outcome: OutcomeSuccess} }

// Attributes returns the class as span or metric attributes. A success carries
// only the outcome.
func (c Class) Attributes() []attribute.KeyValue {
	if c.ErrorType == "" {
		return []attribute.KeyValue{attribute.String(KeyOutcome, c.Outcome)}
	}
	return []attribute.KeyValue{attribute.String(KeyOutcome, c.Outcome), attribute.String(KeyErrorType, c.ErrorType)}
}

// Failed reports whether the class is an error or a timeout. A cancellation is
// not a failure: the caller chose to stop.
func (c Class) Failed() bool {
	return c.Outcome == OutcomeError || c.Outcome == OutcomeTimeout
}

// OfType returns the class for an error type, with the outcome that goes with it.
// An unknown type becomes TypeUnknown.
func OfType(errorType string) Class {
	switch errorType {
	case TypeCanceled:
		return Class{Outcome: OutcomeCanceled, ErrorType: TypeCanceled}
	case TypeTimeout:
		return Class{Outcome: OutcomeTimeout, ErrorType: TypeTimeout}
	case TypeNotFound, TypeUnauthorized, TypeForbidden, TypeConflict, TypeInvalid,
		TypeUnavailable, TypeInternal, TypeUnknown:
		return Class{Outcome: OutcomeError, ErrorType: errorType}
	default:
		return Class{Outcome: OutcomeError, ErrorType: TypeUnknown}
	}
}

// Mapper classifies the errors of one domain, such as the Kubernetes API's
// status reasons. It returns false for an error it does not know.
type Mapper func(error) (Class, bool)

// mapperTable holds the registered mappers. Classify reads it without a lock;
// writers copy it under mu.
type mapperTable struct {
	list   atomic.Pointer[[]mapperEntry]
	mu     sync.Mutex
	nextID uint64
}

// mappers is process-wide because Register's callers (a plugin's main, the
// host's startup) and Classify's callers (every span) share no other handle.
var mappers = &mapperTable{} //nolint:gochecknoglobals // see above

type mapperEntry struct {
	id uint64
	fn Mapper
}

// Register adds a domain mapper. Mappers run in the order they were
// registered, after context cancellation and deadlines and before error codes
// and gRPC status. The returned func removes the mapper. A class with an error
// type outside the vocabulary is normalized with OfType.
func Register(fn Mapper) func() {
	if fn == nil {
		return func() {}
	}
	mappers.mu.Lock()
	defer mappers.mu.Unlock()
	mappers.nextID++
	id := mappers.nextID
	var cur []mapperEntry
	if p := mappers.list.Load(); p != nil {
		cur = *p
	}
	next := make([]mapperEntry, 0, len(cur)+1)
	next = append(next, cur...)
	next = append(next, mapperEntry{id: id, fn: fn})
	mappers.list.Store(&next)
	return func() { unregister(id) }
}

func unregister(id uint64) {
	mappers.mu.Lock()
	defer mappers.mu.Unlock()
	p := mappers.list.Load()
	if p == nil {
		return
	}
	next := make([]mapperEntry, 0, len(*p))
	for _, e := range *p {
		if e.id != id {
			next = append(next, e)
		}
	}
	mappers.list.Store(&next)
}

// Coded is an error that carries a code from the SDK's error vocabulary, such
// as "NOT_FOUND" or "TIMEOUT".
type Coded interface {
	error
	ErrorCode() string
}

// Classify returns the outcome and error type of err. It looks, in order, at
// context cancellation and deadlines, registered mappers, an SDK error code
// anywhere in the chain, and a gRPC status. Anything else is TypeUnknown.
func Classify(err error) Class {
	if err == nil {
		return Success()
	}
	if errors.Is(err, context.Canceled) {
		return OfType(TypeCanceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return OfType(TypeTimeout)
	}
	if p := mappers.list.Load(); p != nil {
		for _, e := range *p {
			if c, ok := e.fn(err); ok {
				return OfType(c.ErrorType)
			}
		}
	}
	var coded Coded
	if errors.As(err, &coded) {
		if c, ok := FromCode(coded.ErrorCode()); ok {
			return c
		}
	}
	if st, ok := status.FromError(err); ok {
		return FromGRPC(st.Code())
	}
	return OfType(TypeUnknown)
}

// FromGRPC classifies a gRPC status code.
func FromGRPC(code codes.Code) Class {
	switch code {
	case codes.OK:
		return Success()
	case codes.Canceled:
		return OfType(TypeCanceled)
	case codes.DeadlineExceeded:
		return OfType(TypeTimeout)
	case codes.NotFound:
		return OfType(TypeNotFound)
	case codes.Unauthenticated:
		return OfType(TypeUnauthorized)
	case codes.PermissionDenied:
		return OfType(TypeForbidden)
	case codes.AlreadyExists, codes.Aborted:
		return OfType(TypeConflict)
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange, codes.Unimplemented:
		return OfType(TypeInvalid)
	case codes.Unavailable, codes.ResourceExhausted:
		return OfType(TypeUnavailable)
	case codes.Internal, codes.Unknown, codes.DataLoss:
		return OfType(TypeInternal)
	default:
		return OfType(TypeUnknown)
	}
}

// FromCode classifies a code from the SDK's error vocabulary (the C02 codes of
// resource errors and the host's application errors). It returns false for a
// code it does not know.
func FromCode(code string) (Class, bool) {
	switch code {
	case "NOT_FOUND":
		return OfType(TypeNotFound), true
	case "UNAUTHORIZED":
		return OfType(TypeUnauthorized), true
	case "FORBIDDEN", "PERMISSION_DENIED", "GRANT_DENIED":
		return OfType(TypeForbidden), true
	case "CONFLICT", "ALREADY_EXISTS", "CONTINUATION_EXPIRED", "RESET_REQUIRED":
		return OfType(TypeConflict), true
	case "INVALID_INPUT", "INVALID_REQUEST", "FILTER_UNKNOWN_FIELD", "FILTER_INVALID_OPERATOR", "UNSUPPORTED":
		return OfType(TypeInvalid), true
	case "UNAVAILABLE", "CONNECTION_ERROR", "CERTIFICATE_ERROR", "CONNECTION_NOT_STARTED",
		"OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE", "RESOURCE_LIMIT":
		return OfType(TypeUnavailable), true
	case "TIMEOUT":
		return OfType(TypeTimeout), true
	case "CANCELLED", "CANCELED":
		return OfType(TypeCanceled), true
	case "INTERNAL", "PROVIDER_ERROR":
		return OfType(TypeInternal), true
	default:
		return Class{}, false
	}
}

// GoType returns the Go type of the innermost error in err's chain, such as
// "*fs.PathError", as a local-class attribute. It follows the first branch of
// a joined error. A nil error returns an empty KeyValue, which exporters drop.
func GoType(err error) attribute.KeyValue {
	if err == nil {
		return attribute.KeyValue{}
	}
	for {
		var next error
		switch u := err.(type) { //nolint:errorlint // walking the chain by hand
		case interface{ Unwrap() error }:
			next = u.Unwrap()
		case interface{ Unwrap() []error }:
			if errs := u.Unwrap(); len(errs) > 0 {
				next = errs[0]
			}
		}
		if next == nil {
			return attribute.String(KeyGoType, fmt.Sprintf("%T", err))
		}
		err = next
	}
}
