// Package actionoutcome marks action errors that do not establish a native outcome.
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

// PreserveUnknown retains outcome uncertainty when a classifier replaces the error.
func PreserveUnknown(original, classified error) error {
	if IsUnknown(original) && !IsUnknown(classified) {
		return MarkUnknown(classified)
	}
	return classified
}
