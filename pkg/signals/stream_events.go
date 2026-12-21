package signals

// SessionEvent is a report of a session to the host, which a provider sends with Sink.Report: the state of a source, the
// counts of the catalog or the end of the session. Exactly the member that Kind names is read, and the others are zero.
//
// The reports of a session are not frames. A host that is busy may hold the state of a source back and replace a
// summary that it has not sent, which is the reader's to decide, and a report never makes a provider wait for credit.
type SessionEvent struct {
	// Kind says what the event reports.
	Kind SessionEventKind
	// Source is the source that changed state, for SessionSource.
	Source SourceInfo
	// SourceID is the id of the source that has delivered what it held, for SessionCaughtUp. It is not empty and at
	// most MaxSourceIDBytes.
	SourceID string
	// Summary is the counts of the catalog, for SessionSummary.
	Summary Summary
	// Cause and Message are why the session ended, for SessionEnded. The message is public words, at most
	// MaxMessageBytes, and may be empty.
	Cause   EndCause
	Message string
}

// Validate checks the event against its caps, and returns the first refusal as an *Error, or nil. A kind or a cause
// that is no word is RuleEnum, and the rest is refused by the rule of the member that breaks a cap, as SourceInfo.Validate
// says it for a source.
func (e SessionEvent) Validate() error {
	if err := checkSessionEvent(&e); err != nil {
		return err
	}
	return nil
}
