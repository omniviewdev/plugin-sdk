package signals

import "context"

// Streamer is the optional half of a provider that serves a signal live. A provider that has only Query is complete:
// the host polls it, which gives its series and numeric signals live values, and reads its logs and events by rows. A
// provider that implements Streamer says which of its signals it serves this way with Descriptor.Stream, and the host
// opens a session for them. The server of a provider that does not implement it answers Unimplemented, which the host
// reads as unsupported.
type Streamer interface {
	// Open starts a session of the logs or events signals that the request names, and returns it. The request is valid
	// (OpenRequest.Validate). The provider sends the session's frames and its reports to the sink for as long as the
	// session lasts, and it never sends one after Close has returned. The context ends with the session: it is
	// canceled when the host closes the session, when the host's stream breaks and when the plugin stops, and a
	// provider that does not return from what it runs when it ends holds the session, and its slots, for ever. An error
	// from Open is the end of a session that did not start, and no other session is touched by it.
	Open(ctx context.Context, request OpenRequest, sink Sink) (Session, error)
}

// Sink is where a session's provider puts what it sends to the host, and where flow control is kept. The host
// releases credit when it has taken a frame, and the sink holds the sender until there is credit, so that a host that
// stops reading stops the readers and never makes the plugin drop a line.
//
// A sink belongs to one session. The frames of a session are sent in the order that they are numbered in, by one
// sender at a time: a provider that builds a frame from Next and sends it does not build another before Send returns
// or fails.
type Sink interface {
	// Next returns the numbers that the next frame of the session must carry, as the Stream of a builder's spec says
	// it: the sequence number of the frame, and the numbers that its first new subject and its first new log source
	// get. Every number of an entry that the session already holds is behind them, and a number is never reused.
	Next() Stream
	// Send hands the session a stream frame, and waits until the session has credit for it, or ctx ends. The frame is
	// one that Frame.Validate accepts with the session's tables and that follows the frames sent before it: a frame
	// that does not is refused with an *Error of the rule RuleStream, and nothing of it is sent. A frame that is sent
	// is never sent again, and nor are the table entries in it. Send returns the error of the context when it ends.
	Send(ctx context.Context, frame Frame) error
	// Report sends a report on the session: the state of a source, the counts of the catalog or the end of the
	// session. A report that is not valid (SessionEvent.Validate) is refused with its *Error and nothing is sent.
	Report(ctx context.Context, event SessionEvent) error
}

// Session is a session that a provider opened, which the host drives. Its calls may come while the provider sends, and
// from more than one goroutine, and each honours its context. An acknowledgement is not one of them: acks are flow
// credit, which the transport keeps, and a provider never sees one.
type Session interface {
	// Update replaces the session's selection and limit, and returns what was applied. The selection is valid
	// (Selection.Validate). A selection that selects nothing stops every stream of the session.
	Update(ctx context.Context, selection Selection) (SelectionResult, error)
	// ListSources returns a page of the session's catalog, in label order and then id.
	ListSources(ctx context.Context, request SourcesRequest) (SourcePage, error)
	// ListFacetValues returns a page of the values of one dimension of the session's catalog, in value order.
	ListFacetValues(ctx context.Context, request FacetValuesRequest) (FacetValuePage, error)
	// Close ends the session and frees what it holds. It waits for what the session runs to stop, and it is the end of
	// the session's reports: none comes after it returns. Closing a session that has ended is not an error.
	Close(ctx context.Context) error
}

// OpenRequest asks a provider to open a session of live logs or events: what it is about, which signals, which
// sources of it stream, and how far back it reads.
type OpenRequest struct {
	// Connection is the connection that the origin is reached through. It is not empty and at most MaxIDBytes.
	Connection string
	// Origin is what the session shows the signals of: the subject whose sources it streams, such as a pod, or the
	// connection alone. A session has one origin. Its route names the connection of the request.
	Origin QuerySubject
	// Signals are the ids of the logs or events signals that the session serves: from one to MaxSignals, none repeated,
	// each in the grammar of a signal id.
	Signals []string
	// Selection says which sources of the origin stream. The zero selection selects none, so a host that wants the
	// default sources sends DefaultSelection.
	Selection Selection
	// Since asks for the lines since an instant, in microseconds, for the whole session. Zero asks for no start. It is
	// not negative and at most MaxSafeInt.
	Since int64
	// Tail is the number of last lines that the whole view wants, which each source takes a share of. Zero sets no
	// limit, and does not say that no lines are wanted. It is not negative and at most MaxSafeInt.
	Tail int64
	// Follow keeps the streams open for the lines that come, and watches the catalog for sources that come and go.
	Follow bool
	// Previous asks for the previous instance of every source, whose lines have the origin OriginPrevious.
	Previous bool
}

// Validate checks the request against its caps, and returns the first refusal as an *Error, or nil. The rule is
// RuleRequest for a connection, a count, a repeat or a selection that breaks its caps, RuleSubjectEntry for an origin
// that is not valid or is of another connection, RuleFieldName for the id of a signal and RuleWindow for the start or
// the tail.
func (r OpenRequest) Validate() error {
	if err := checkOpenRequest(&r); err != nil {
		return err
	}
	return nil
}

// DimensionFilter keeps the sources whose label Key is one of Values, or, with Not, is none of them. Values are
// alternatives. A source that has no such label fails a filter and passes a Not filter. A filter that has no value
// keeps nothing, and a Not filter that has none keeps everything.
type DimensionFilter struct {
	// Key is the key of a label of a source. It is not empty and at most MaxSourceLabelKeyBytes.
	Key string
	// Values are at most MaxFilterValues, each at most MaxSourceLabelValueBytes.
	Values []string
	// Not inverts the filter.
	Not bool
}

// SourceRule keeps the sources that satisfy every part of it that is set. A rule that has no part set keeps every
// source.
type SourceRule struct {
	// DefaultsOnly keeps the sources inside the default rule.
	DefaultsOnly bool
	// Text keeps the sources whose label, id or dimension value holds it, in any case. It is at most
	// MaxSelectionTextBytes.
	Text string
	// Where keeps the sources that every filter holds for: at most MaxRuleFilters, and filters are joined by and.
	Where []DimensionFilter
}

// Selection says which sources of a session are selected, and how many of them stream at once. A source is selected
// when it is not excluded and it is either included, which pins it, or kept by a rule. Rules are alternatives. Exclude
// wins over everything. A selection that has no rule is fixed: a source that joins the catalog later is not selected.
// The zero selection selects nothing, and a session that is updated with it streams nothing.
type Selection struct {
	// Rules are at most MaxSelectionRules.
	Rules []SourceRule
	// Include are the ids of the sources that are pinned. Include and Exclude hold at most MaxSelectionRefs ids
	// together, each not empty and at most MaxSourceIDBytes.
	Include []string
	// Exclude are the ids of the sources that are never selected.
	Exclude []string
	// Limit is how many selected sources stream at once. Zero asks for DefaultSourceLimit, and a limit above the
	// session's ceiling is clamped to it, which SelectionResult says. It is at most MaxSourceLimitCeiling.
	Limit int
}

// DefaultSelection is the selection of the sources inside the default rule. A host sends it for a session that is to
// show its default sources, because a session that is given no selection selects none.
func DefaultSelection() Selection {
	return Selection{Rules: []SourceRule{{DefaultsOnly: true}}}
}

// Validate checks the selection against its caps, and returns the first refusal as an *Error of the rule RuleRequest,
// or nil.
func (s Selection) Validate() error {
	if err := checkSelection(&s); err != nil {
		return err
	}
	return nil
}

// SelectionResult is what Update applied.
type SelectionResult struct {
	// Revision is the revision that the update made: a summary that has it or a later one reflects the update. It
	// counts the changes of the selection, the limit and the catalog, and it starts at 1.
	Revision uint64
	// Limit is the limit after it was clamped to the session's ceiling. It is from 1 to MaxSourceLimitCeiling.
	Limit int
}

// Validate checks the result, and returns the refusal as an *Error of the rule RuleRows, or nil.
func (r SelectionResult) Validate() error {
	if err := checkSelectionResult(&r); err != nil {
		return err
	}
	return nil
}
