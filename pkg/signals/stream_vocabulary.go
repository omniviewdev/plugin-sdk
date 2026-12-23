package signals

// The vocabularies of a live session are lists of words in the manner of the vocabularies of a frame (vocabulary.go): a
// word's code on the wire is its 1-based position in its list, zero is unknown, and a list is only appended to. They
// are the words of logs v2's source states, waiting reasons and end causes, in the order of its proto enums.

// SourceState is the state of one source of a session.
type SourceState string

const (
	// StateAvailable is a source in the catalog that is not selected.
	StateAvailable SourceState = "available"
	// StateWaiting is a selected source that has no slot. A WaitingReason says why.
	StateWaiting SourceState = "waiting"
	// StatePending is a selected source that cannot be opened yet.
	StatePending SourceState = "pending"
	// StateConnecting is a source that holds a slot and is being opened.
	StateConnecting SourceState = "connecting"
	// StateStreaming is a source whose stream is open.
	StateStreaming SourceState = "streaming"
	// StateReconnecting is a source that holds a slot and whose stream opens again after a transient failure.
	StateReconnecting SourceState = "reconnecting"
	// StateEnded is a source whose stream finished on its own.
	StateEnded SourceState = "ended"
	// StateFailed is a source that failed for good.
	StateFailed SourceState = "failed"
	// StateRemoved is a source that left the catalog.
	StateRemoved SourceState = "removed"
)

// SourceStates returns the source states in code order.
func SourceStates() []SourceState {
	return []SourceState{
		StateAvailable, StateWaiting, StatePending, StateConnecting, StateStreaming, StateReconnecting, StateEnded,
		StateFailed, StateRemoved,
	}
}

// Code returns the wire code of s, and 0 when s is not a source state.
func (s SourceState) Code() int { return codeOf(s, SourceStates()) }

// SourceStateFromCode returns the source state with the wire code, and the empty text for a code that none has.
func SourceStateFromCode(code int) SourceState { return wordOf(code, SourceStates()) }

// HoldsSlot reports whether a source in the state counts against the limit of the session.
func (s SourceState) HoldsSlot() bool {
	return s == StateConnecting || s == StateStreaming || s == StateReconnecting
}

// WaitingReason says why a selected source has no slot. A source that is not waiting has none, which is the empty
// text and has no code.
type WaitingReason string

const (
	// WaitingLimit means every slot of the session's limit is taken.
	WaitingLimit WaitingReason = "limit"
	// WaitingBreaker means repeated failures hold promotions back.
	WaitingBreaker WaitingReason = "breaker"
)

// WaitingReasons returns the waiting reasons in code order.
func WaitingReasons() []WaitingReason { return []WaitingReason{WaitingLimit, WaitingBreaker} }

// Code returns the wire code of r, and 0 when r is not a waiting reason, which the empty text is not either.
func (r WaitingReason) Code() int { return codeOf(r, WaitingReasons()) }

// WaitingReasonUnknown is what WaitingReasonFromCode returns for a code that no word has, a word that a newer version
// added. It is not one of WaitingReasons and it has no code, so that Validate refuses a source that holds it, and it is
// told from no reason at all, which is the empty text and the code zero.
const WaitingReasonUnknown WaitingReason = "unknown"

// WaitingReasonFromCode returns the waiting reason with the wire code: the empty text for the code zero, which is no
// reason, and WaitingReasonUnknown for a code that no word has.
func WaitingReasonFromCode(code int) WaitingReason {
	if code == 0 {
		return ""
	}
	if reason := wordOf(code, WaitingReasons()); reason != "" {
		return reason
	}
	return WaitingReasonUnknown
}

// SessionEventKind says what a SessionEvent reports.
type SessionEventKind string

const (
	// SessionSource reports the state of a source of the session.
	SessionSource SessionEventKind = "source"
	// SessionCaughtUp reports that a source has delivered the lines that it already held when its stream opened.
	SessionCaughtUp SessionEventKind = "caughtUp"
	// SessionSummary reports the counts of the session's catalog.
	SessionSummary SessionEventKind = "summary"
	// SessionReady reports that every source that was given a slot at the start has opened, ended, failed or turned
	// pending. A session of events reports it only after it has sent every event since the request's Since that it
	// holds: a host that has heard it takes a subject with no event to have had none.
	SessionReady SessionEventKind = "ready"
	// SessionEnded reports that the session has ended, and why.
	SessionEnded SessionEventKind = "ended"
	// SessionRetired reports the entries of the session's tables that the provider retires.
	SessionRetired SessionEventKind = "retired"
)

// SessionEventKinds returns the kinds of session event in code order.
func SessionEventKinds() []SessionEventKind {
	return []SessionEventKind{SessionSource, SessionCaughtUp, SessionSummary, SessionReady, SessionEnded, SessionRetired}
}

// Code returns the wire code of k, and 0 when k is not a kind of session event.
func (k SessionEventKind) Code() int { return codeOf(k, SessionEventKinds()) }

// SessionEventKindFromCode returns the kind of session event with the wire code, and the empty text for a code that
// none has.
func SessionEventKindFromCode(code int) SessionEventKind { return wordOf(code, SessionEventKinds()) }

// EndCause says why a session ended.
type EndCause string

const (
	// EndClosed means that the host closed the session.
	EndClosed EndCause = "closed"
	// EndCompleted means that a session that does not follow ran out of work.
	EndCompleted EndCause = "completed"
	// EndPluginStopped means that the plugin is stopping.
	EndPluginStopped EndCause = "pluginStopped"
	// EndConnectionLost means that the connection that the session ran on was retired.
	EndConnectionLost EndCause = "connectionLost"
	// EndFailed means that the session could not go on.
	EndFailed EndCause = "failed"
)

// EndCauses returns the end causes in code order.
func EndCauses() []EndCause {
	return []EndCause{EndClosed, EndCompleted, EndPluginStopped, EndConnectionLost, EndFailed}
}

// Code returns the wire code of c, and 0 when c is not an end cause.
func (c EndCause) Code() int { return codeOf(c, EndCauses()) }

// EndCauseUnknown is what a conversion of the wire makes of a code that no word has, a cause that a newer version
// added. It is not one of EndCauses and it has no code, so that Validate refuses a report that holds it, and it is told
// from no cause at all, which is the empty text and the code zero.
const EndCauseUnknown EndCause = "unknown"

// EndCauseFromCode returns the end cause with the wire code, and the empty text for a code that none has.
func EndCauseFromCode(code int) EndCause { return wordOf(code, EndCauses()) }
