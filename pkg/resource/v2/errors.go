package resourcev2

import (
	"context"
	"encoding/json"
	"errors"
)

const (
	errorCodeInternal      = "INTERNAL"
	errorCodeUnsupported   = "UNSUPPORTED"
	errorCodeResetRequired = "RESET_REQUIRED"
)

// ResourceOperationError preserves provider classification across the resource
// transport. Title, Message, and Suggestions must contain public-safe text:
// never include credentials, private configuration, or raw native diagnostics.
// Put native diagnostics in Err, which is excluded from JSON and exposed only
// through Unwrap. Error serializes classification and public text, not Err.
// Across the resource transport the classification and Message cross: the
// provider server carries Message in the gRPC status, bounded (see
// plugin.MaxErrorMessageBytes; valid UTF-8; reviewed classes only), and the client
// restores it. Title, Suggestions, and Err never cross. The host still owns
// redaction, canonical AppError provenance, and recovery policy; provider text
// and classification never grant permission.
//
// Fields names what is wrong with the input of a failed action or mutation, one
// public sentence per place. A key is a JSON Pointer (RFC 6901) into the action's
// params or the mutation's body, 1 to 256 bytes; a value is a public sentence of 1 to
// 200 bytes of valid UTF-8; at most 32 entries (see plugin.MaxErrorFields,
// plugin.MaxErrorFieldKeyBytes and plugin.MaxErrorFieldValueBytes). It crosses the
// resource transport beside Message, in the same status, only when a Message is
// carried (not for PROVIDER_ERROR); a map that breaks a bound, or holds a control
// character, is dropped whole, never cut. The public-safe rule of Message holds for
// each value: no credentials, private configuration or raw native diagnostics.
// Error does not serialize it.
type ResourceOperationError struct {
	Err         error             `json:"-"`
	Code        string            `json:"code"`
	Title       string            `json:"title"`
	Message     string            `json:"message"`
	Suggestions []string          `json:"suggestions,omitempty"`
	Fields      map[string]string `budget:"free-when-absent"    json:"fields,omitempty"`
}

// Error returns JSON containing public classification and presentation only.
// A nil receiver returns an INTERNAL classification without native diagnostics.
func (e *ResourceOperationError) Error() string {
	if e == nil {
		return `{"code":"INTERNAL","title":"","message":""}`
	}
	b, _ := json.Marshal(struct {
		Code        string   `json:"code"`
		Title       string   `json:"title"`
		Message     string   `json:"message"`
		Suggestions []string `json:"suggestions,omitempty"`
	}{e.Code, e.Title, e.Message, e.Suggestions})
	return string(b)
}

// Unwrap exposes the native cause for local inspection; a nil receiver has no cause.
// ErrorCode returns the error's code, so telemetry's errclass can classify it
// without importing this package.
func (e *ResourceOperationError) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

func (e *ResourceOperationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewError constructs a classified error whose Message is detail. Both code and
// detail are provider assertions, not host authority. Use a reviewed IsErrorCode
// code and public-safe detail; attach raw native diagnostics through
// ResourceOperationError.Err instead. This function does not validate or redact
// detail, and host redaction remains authoritative.
func NewError(code, detail string) error { return &ResourceOperationError{Code: code, Message: detail} }

// ErrorCode finds a reviewed classification through wrapping.
// It maps cancellation and deadlines explicitly, nil to empty, and unknown errors to INTERNAL.
// What a start or a check found (NewReplaced) is RESET_REQUIRED, whatever cancellation or deadline is joined to it.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var classified *ResourceOperationError
	if errors.As(err, &classified) && classified != nil {
		switch classified.Code {
		case "GRANT_DENIED", "CONNECTION_NOT_STARTED", "OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE":
			return classified.Code
		}
	}
	// A host from before the name knows RESET_REQUIRED, and TIMEOUT would hide the move from one that reads it.
	if FoundTarget(err) != "" {
		return errorCodeResetRequired
	}
	if errors.Is(err, context.Canceled) {
		return "CANCELLED"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TIMEOUT"
	}
	if classified != nil && IsErrorCode(classified.Code) {
		return classified.Code
	}
	return errorCodeInternal
}

// ErrorClassifier can decline an error by returning nil.
type ErrorClassifier interface{ ClassifyError(error) error }

// IsErrorCode accepts the existing C02 provider-classification vocabulary.
// Unknown peer/provider codes never widen the host's canonical error contract.
func IsErrorCode(code string) bool {
	switch code {
	case "NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "INVALID_INPUT",
		"CONFLICT", errorCodeInternal, "UNAVAILABLE", "TIMEOUT", "FILTER_UNKNOWN_FIELD",
		"FILTER_INVALID_OPERATOR", "FORBIDDEN", "UNAUTHORIZED", "CONNECTION_ERROR",
		"CERTIFICATE_ERROR", "INVALID_REQUEST", errorCodeUnsupported, "CANCELLED",
		"RESOURCE_LIMIT", "CONTINUATION_EXPIRED", "RESET_REQUIRED", "PARTIAL_RESULT",
		"PROVIDER_ERROR", "GRANT_DENIED", "CONNECTION_NOT_STARTED", "OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE":
		return true
	default:
		return false
	}
}
