// Package actionoutcome marks what the error of a write says of how the write ended.
package actionoutcome

import "errors"

// ErrStopRequested is the cause that ends the context of an action the host asked to stop.
var ErrStopRequested = errors.New("action cancellation requested")

type unknownError struct{ error }

func (e unknownError) Unwrap() error            { return e.error }
func (unknownError) ActionOutcomeUnknown() bool { return true }

// MarkUnknown preserves err's classification and records loss of outcome confidence.
func MarkUnknown(err error) error { return unknownError{err} }

// IsUnknown reports whether an error carries explicit outcome uncertainty.
func IsUnknown(err error) bool {
	var marked interface{ ActionOutcomeUnknown() bool }
	return errors.As(err, &marked) && marked.ActionOutcomeUnknown()
}

type refusedError struct{ error }

func (e refusedError) Unwrap() error    { return e.error }
func (refusedError) WriteRefused() bool { return true }

// MarkRefused preserves err's classification and records proof that nothing was written.
func MarkRefused(err error) error { return refusedError{err} }

// IsRefused reports whether an error carries proof that nothing was written. A mark of an unknown outcome takes
// that proof away, wherever it stands.
func IsRefused(err error) bool {
	var marked interface{ WriteRefused() bool }
	return !IsUnknown(err) && errors.As(err, &marked) && marked.WriteRefused()
}

type unprovenError struct{ error }

func (e unprovenError) Unwrap() error    { return e.error }
func (unprovenError) WriteRefused() bool { return false }

// Unproven takes the proof that nothing was written off err, whatever it wraps.
func Unproven(err error) error { return unprovenError{err} }

// Preserve retains the marks of original when a classifier or the SDK replaces the error.
func Preserve(original, replaced error) error {
	switch {
	case IsUnknown(original) && !IsUnknown(replaced):
		return MarkUnknown(replaced)
	case IsRefused(original) && !IsUnknown(replaced) && !IsRefused(replaced):
		return MarkRefused(replaced)
	}
	return replaced
}

// Answered marks the error that a write handler answered with, classified as code. A proven refusal stays one, and a
// class that names an answer to the request stays unmarked. A failure, a deadline, a cancellation or a lost
// connection says nothing of how the write ended.
func Answered(err error, code string) error {
	if err == nil || IsUnknown(err) || IsRefused(err) {
		return err
	}
	switch code {
	case "NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "FORBIDDEN", "UNAUTHORIZED", "CONFLICT",
		"INVALID_INPUT", "INVALID_REQUEST", "FILTER_UNKNOWN_FIELD", "FILTER_INVALID_OPERATOR", "UNSUPPORTED",
		"RESOURCE_LIMIT", "CONTINUATION_EXPIRED", "RESET_REQUIRED", "GRANT_DENIED", "CONNECTION_NOT_STARTED",
		"OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE":
		return err
	}
	return MarkUnknown(err)
}
