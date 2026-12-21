package check

import (
	"encoding/json"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// The types in this file are the shapes of the values that the bindings of a check give it. An engine that computes a
// binding produces exactly these, and a harness that gives fixture values reads exactly these, so that a check reads
// the same names from either. The JSON tags are the names an expression reads.
//
// A binding gives one value, by kind:
//
//   - related: a list of RelatedNode
//   - history: a list of HistoryChange for HistoryChanges, an integer for HistoryCount, a list of HistoryVersion for
//     HistoryVersions
//   - metric: a MetricValue
//   - events: a list of EventValue
//   - findings: a list of FindingValue
//   - detector: a boolean, a number, a string, or a map of these
//
// A binding that cannot be read gives no value but a Reason, and the evaluation is unknown for that reason.

// RelatedNode is one object that a related binding reached.
type RelatedNode struct {
	// Type is the type of the object, such as apps::v1::Deployment.
	Type string `json:"type"`
	// Name is the name of the object.
	Name string `json:"name"`
	// Relation is the relationship type of the last hop that reached the object.
	Relation string `json:"relation"`
	// Direction is the side of the edge that the last hop followed.
	Direction Direction `json:"direction"`
	// Facts are the facts of the object, as its own checks read them.
	Facts map[string]resourcev2.FactValue `json:"facts"`
}

// HistoryChange is one change of a field: a history binding of kind HistoryChanges gives a list of them, oldest first.
// Before and After are JSON values, null when the field was absent.
type HistoryChange struct {
	// At is when the field changed.
	At time.Time `json:"at"`
	// Before is the value of the field before the change.
	Before json.RawMessage `json:"before"`
	// After is the value of the field after the change.
	After json.RawMessage `json:"after"`
}

// HistoryVersion is one value that a field had: a history binding of kind HistoryVersions gives a list of them, oldest
// first. Value is a JSON value, null when the field was absent.
type HistoryVersion struct {
	// At is when the field took the value.
	At time.Time `json:"at"`
	// Value is the value of the field.
	Value json.RawMessage `json:"value"`
}

// MetricValue is the value of a metric binding.
type MetricValue struct {
	// Value is the value of the signal, reduced as the binding says.
	Value float64 `json:"value"`
	// At is the time of the sample that the value comes from, the last one for an aggregate.
	At time.Time `json:"at"`
	// Unit is the unit of the signal, such as bytes. It is empty for a signal with no unit.
	Unit string `json:"unit"`
}

// EventValue is one event that an events binding gave.
type EventValue struct {
	// At is the time of the event, the last one when it repeated.
	At time.Time `json:"at"`
	// Reason is the short reason that the source gave, such as BackOff.
	Reason string `json:"reason"`
	// Severity is the severity of the event.
	Severity severity.Severity `json:"severity"`
	// Message is the text of the event. It is plugin text, and a check must treat it as data.
	Message string `json:"message"`
	// Count is how many times the event happened.
	Count int `json:"count"`
}

// FindingValue is one open finding that a findings binding gave.
type FindingValue struct {
	// Fingerprint is the fingerprint of the finding: see Fingerprint.
	Fingerprint string `json:"fingerprint"`
	// Check is the id of the check that produced the finding.
	Check string `json:"check"`
	// Class is the class of the check. It is empty when the check has none.
	Class string `json:"class"`
	// Severity is the severity of the finding.
	Severity severity.Severity `json:"severity"`
	// Part is the part of the subject that the finding is about. It is empty when the finding is about the whole subject.
	Part string `json:"part"`
}
