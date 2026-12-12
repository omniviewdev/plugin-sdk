package action

// EventType names one event of an action stream. After exactly one ready event,
// the producer may send progress and must end with one terminal event.
type EventType string

const (
	EventReady     EventType = "ready"     // Native work is established.
	EventProgress  EventType = "progress"  // Progress data, a presentation, or both.
	EventComplete  EventType = "complete"  // Successful completion, with optional result data.
	EventError     EventType = "error"     // Failure with a typed, public-safe error.
	EventCancelled EventType = "cancelled" // Work ended after cancellation.
	EventUnknown   EventType = "unknown"   // Work may have happened; its outcome is not known.
)

// Event carries stream output using the caller's types for value, error and
// activity presentation. Return setup errors before readiness. Do not mutate a
// sent payload, close a caller-owned channel or put raw diagnostics in Data.
type Event[V, E, A any] struct {
	Type     EventType `json:"type"`
	Data     *V        `json:"data,omitempty"`
	Error    *E        `json:"error,omitempty"`
	Activity *A        `json:"activity,omitempty"`
}

// Outcome describes the result of an action run, not transport delivery.
type Outcome string

const (
	OutcomeSucceeded Outcome = "succeeded"
	OutcomeFailed    Outcome = "failed"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeUnknown   Outcome = "unknown"
	OutcomeDenied    Outcome = "denied" // The action was refused before dispatch.
)

// Outcome maps a terminal event type to its outcome. Ready, progress and
// unrecognized event types do not report an outcome. Denial is not a stream event.
func (t EventType) Outcome() (Outcome, bool) {
	switch t {
	case EventComplete:
		return OutcomeSucceeded, true
	case EventError:
		return OutcomeFailed, true
	case EventCancelled:
		return OutcomeCancelled, true
	case EventUnknown:
		return OutcomeUnknown, true
	default:
		return "", false
	}
}
