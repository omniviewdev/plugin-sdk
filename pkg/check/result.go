package check

import "encoding/json"

// Outcome is what one evaluation of a check on one subject decided. Every evaluation ends in exactly one of three: the
// check fires, it clears, or it cannot tell.
type Outcome string

const (
	// OutcomeFire says the predicate held: the subject has the problem.
	OutcomeFire Outcome = "fire"
	// OutcomeClear says the predicate did not hold and every input it needs was there: the subject does not have the
	// problem. Only a clear resolves a finding.
	OutcomeClear Outcome = "clear"
	// OutcomeUnknown says the evaluation could not decide, for the Reason that comes with it. It is not a clear: it
	// never resolves a finding, and it is never counted as healthy.
	OutcomeUnknown Outcome = "unknown"
)

// Valid reports whether o is one of the three outcomes. The zero value is not.
func (o Outcome) Valid() bool {
	switch o {
	case OutcomeFire, OutcomeClear, OutcomeUnknown:
		return true
	default:
		return false
	}
}

// Reason says why an evaluation was unknown. The set is closed: a layer that has its own statuses or error classes maps
// each one onto one of these five, and none of them is a way to say healthy.
type Reason string

const (
	// ReasonMissing says an input was absent: a fact the check reads, or a body.
	ReasonMissing Reason = "missing"
	// ReasonForbidden says the evaluation may not read an input, such as the body of a type that is marked sensitive.
	ReasonForbidden Reason = "forbidden"
	// ReasonOverBudget says a limit stopped the evaluation: the limit on the work of one evaluation, a cap on a binding,
	// or a body or a value that is too large.
	ReasonOverBudget Reason = "over-budget"
	// ReasonUnavailable says an input exists but is not there to read: no provider of it is present, or the port that
	// gives it failed.
	ReasonUnavailable Reason = "unavailable"
	// ReasonInvalid says an input had a shape the expression cannot use, or the evaluation failed on it.
	ReasonInvalid Reason = "invalid"
)

// Valid reports whether r is one of the five reasons. The zero value is not.
func (r Reason) Valid() bool {
	switch r {
	case ReasonMissing, ReasonForbidden, ReasonOverBudget, ReasonUnavailable, ReasonInvalid:
		return true
	default:
		return false
	}
}

// Reasons returns the five reasons in a stable order, the order they are declared in. Every call returns a new slice,
// which the caller may change.
func Reasons() []Reason {
	return []Reason{ReasonMissing, ReasonForbidden, ReasonOverBudget, ReasonUnavailable, ReasonInvalid}
}

// EvidenceItem is one named value that a check computed to explain a finding.
//
// A value is data of the subject or of what a binding read, kept as it was: it is never escaped in storage, and
// JSON leaves some control and format characters as they are. Whoever shows it escapes it.
type EvidenceItem struct {
	// Name is the name the check gave the value in its Evidence map.
	Name string `json:"name"`
	// Value is the value as one JSON value. It is empty when Reason is set.
	Value json.RawMessage `json:"value,omitempty"`
	// Reason is set when the item has no value, and says why: the expression failed, or its value did not fit within the
	// cap on an item (ReasonOverBudget). The failure of an evidence expression does not change the outcome, because the
	// predicate decided it and evidence only explains it.
	Reason Reason `json:"reason,omitempty"`
}

// Result is the outcome of one evaluation of a check on one subject, or on one part of it. It is plain data.
type Result struct {
	// Outcome is what the evaluation decided.
	Outcome Outcome `json:"outcome"`
	// Reason says why the outcome is unknown. It is empty for every other outcome.
	Reason Reason `json:"reason,omitempty"`
	// Detail is a short text that names what was missing or what stopped the evaluation. The code that produced it bounds
	// it, and it is set only for an unknown outcome.
	Detail string `json:"detail,omitempty"`
	// Message is the message of the check with its placeholders filled in. It is set only when the check fires.
	Message string `json:"message,omitempty"`
	// Evidence holds the evidence values of a check that fired, ordered by name.
	Evidence []EvidenceItem `json:"evidence,omitempty"`
	// Reasons holds, for a check that fired and declares explains, the reason of each link of cause with its
	// placeholders filled in, in the order of Check.Explains. Each is cut and cleaned as Message is. A sensitive
	// subject gives none.
	Reasons []string `json:"reasons,omitempty"`
	// Cost is the work the evaluation did, as the evaluator counts it in its own units.
	Cost uint64 `json:"cost,omitempty"`
}
