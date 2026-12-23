package signals

import (
	"context"
	"errors"
)

// ErrSessionEnded is the one error of a session that has ended. Send and Report return it as soon as the session ends,
// whatever context they were given, and the calls of a Session (Update, ListSources, ListFacetValues) return it once
// the session has ended. It is the same error whichever way the session ended, and the end report says why.
var ErrSessionEnded = errors.New("signals: the session has ended")

// Streamer is the optional half of a provider that serves a signal live. A provider that has only Query is complete:
// the host polls it, which gives its series and numeric signals live values, and reads its logs and events by rows. A
// provider that implements Streamer says which of its signals it serves this way with Descriptor.Stream, and the host
// opens a session for them. The server of a provider that does not implement it answers Unimplemented, which the host
// reads as unsupported.
type Streamer interface {
	// Open starts a session of the logs or events signal that the request names, and returns it. The request is valid
	// (OpenRequest.Validate). The provider sends the session's frames and its reports to the sink for as long as the
	// session lasts, and it never sends one after Close has returned. The context ends with the session: it is
	// canceled when the host closes the session, when the host's stream breaks and when the plugin stops, and a
	// provider that does not return from what it runs when it ends holds the session, and its slots, for ever. An error
	// from Open is the end of a session that did not start, and no other session is touched by it.
	//
	// A session of events reports SessionReady once it has sent every event since the request's Since that it holds, and
	// not before. A session that never reports it is one that a host cannot take as complete.
	Open(ctx context.Context, request OpenRequest, sink Sink) (Session, error)
}

// Sink is where a session's provider puts what it sends to the host, and where flow control is kept. The host
// releases credit when it has taken a frame, and the sink holds the sender until there is credit, so that a host that
// stops reading stops the readers and never makes the plugin drop a line.
//
// A sink belongs to one session, and it has one sender. The frames and the reports of a session are sent by one
// goroutine at a time, never at the same time: a provider that builds a frame from Next and sends it does not build
// another before Send returns or fails, and it does not call Report while a Send runs.
//
// Tables. A stream frame holds the entries of the subject table and of the log source table that are new to its
// session, and its rows name entries by number. A session holds at most MaxSessionTableEntries entries of each table
// and MaxSessionTableBytes bytes of both at one time, and SessionTables keeps that account for a sink. To go on it
// retires entries: a SessionRetired report lists the numbers of entries that the provider will never name again. A
// number is never reused, so an entry that is retired and is wanted again, as a source that restarts is, is a new
// entry of a new number. Retirement frees the numbering of the session and nothing else: the host keeps, for the rows
// that it has already taken, the source id and the labels that it needs, and the provider need not resend them. The
// rules:
//
//   - Send refuses with an *Error of the rule RuleTableSize a frame whose new entries would take a table past either
//     bound, and with RuleSourceRef or RuleSubjectRef one that names an entry that is retired.
//   - Report refuses a retirement of a number that the session does not hold, or that it names twice (RuleSubjectRef,
//     RuleSourceRef), and retires nothing of it.
//   - A subject is retired with or after every held source that names it: Report refuses a retirement that would leave
//     a held source that names a retired subject (RuleSourceEntry).
//   - The policy that a provider retires by names subjects as well as sources. A session of events has only subjects,
//     and a session of logs retires the least recently used sources first and a subject when no source names it.
//     The provider retires when a bound is reached, before it sends the frame that needs the room.
//
// The end. A session ends when the host closes it (EndClosed), and when the provider ends it (EndCompleted,
// EndPluginStopped, EndConnectionLost, EndFailed). The transport sends the end report for the cause that the host
// starts, EndClosed, after the provider's Session.Close has returned; a provider reports the others with Report. The
// host itself ends a session whose stream broke (EndConnectionLost) or whose plugin broke the protocol (EndFailed),
// in a report of its own. Once a session has ended, Send and Report return ErrSessionEnded at once, whatever their
// context, and nothing more is sent.
type Sink interface {
	// Next returns the numbers that the next frame of the session must carry, as the Stream of a builder's spec says
	// it: the sequence number of the frame, and the numbers that its first new subject and its first new log source
	// get. Every number of an entry that the session already holds is behind them, and a number is never reused.
	Next() Stream
	// Send hands the session a stream frame, and waits until the session has credit for it, or ctx ends, or the session
	// ends. The frame is one that Frame.Validate accepts with the session's tables and that follows the frames sent
	// before it: a frame that does not is refused with an *Error of the rule RuleStream, and nothing of it is sent. A
	// frame that is sent is never sent again, and nor are the table entries in it. Send returns the error of the
	// context when it ends, and ErrSessionEnded when the session ends, first of the two.
	//
	// The host takes nothing of a session before the provider's Streamer.Open has returned it: send after Open returns,
	// or within the initial credit. A frame sent before that, which would wait for credit, is refused at once with an
	// *Error of the rule RuleStream, and nothing of it is sent.
	//
	// Send takes the frame. A frame holds its columns and tables as slices that a builder keeps and does not copy, and
	// the transport reads them after Send has returned, until the host has taken the frame. The provider never changes
	// a slice that is reachable from the frame after the call: not one of the frame, and not one that it passed to the
	// builder, and it makes a new frame for what comes next.
	Send(ctx context.Context, frame Frame) error
	// Report sends a report on the session: the state of a source, the counts of the catalog, the retirement of table
	// entries or the end of the session. A report that is not valid (SessionEvent.Validate), and a retirement that
	// breaks a rule of the tables (see Sink), is refused with its *Error and nothing is sent.
	//
	// Report runs on the one sender of Send, never at the same time as it, and a report is delivered after every frame
	// whose Send had returned before the Report was called. It waits for room in the plugin's output, and not for credit,
	// so that a host that sends no credit does not stop the reports: it waits until ctx ends, or the session ends. A
	// report that the host would take only the latest of, such as a summary, is coalesced by the provider and not by the
	// sink, which delivers every report that it is given.
	Report(ctx context.Context, event SessionEvent) error
}

// Session is a session that a provider opened, which the host drives. Its calls may come while the provider sends, and
// from more than one goroutine, and each honours its context. An acknowledgement is not one of them: acks are flow
// credit, which the transport keeps, and a provider never sees one.
type Session interface {
	// Update replaces the session's selection, and returns what was applied. The selection is valid
	// (Selection.Validate). A selection that selects nothing stops every stream of the session. The limit is the one of
	// the selection, and a limit of zero keeps the limit that the session has: zero takes DefaultSourceLimit only when
	// the session opens (Selection.AppliedLimit). Update returns ErrSessionEnded once the session has ended.
	Update(ctx context.Context, selection Selection) (SelectionResult, error)
	// ListSources returns a page of the session's catalog, in label order and then id. It returns ErrSessionEnded once
	// the session has ended.
	ListSources(ctx context.Context, request SourcesRequest) (SourcePage, error)
	// ListFacetValues returns a page of the values of one dimension of the session's catalog, in value order. It
	// returns ErrSessionEnded once the session has ended.
	ListFacetValues(ctx context.Context, request FacetValuesRequest) (FacetValuePage, error)
	// Close ends the session with the cause EndClosed, and frees what it holds: the transport sends the end report.
	// It waits for what the session runs to stop, or for ctx to end, and no frame and no report is sent after it has
	// returned. Close returns nil for a session that has ended already, however it ended, and the second Close of a
	// session is not an error.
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
	// Signals holds the id of the one logs or events signal that the session serves, in the grammar of a signal id:
	// exactly one id. A logs frame and an events frame carry no signal id, so the host tells which signal a frame
	// answers for by its session. The host opens one session for each signal, as a read of rows has one signal.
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
// RuleRequest for a connection, a number of signals other than one or a selection that breaks its caps,
// RuleSubjectEntry for an origin that is not valid or is of another connection, RuleFieldName for the id of a signal
// and RuleWindow for the start or the tail.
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
	// Limit is how many selected sources stream at once. Zero asks for no change: in the opening of a session it is
	// DefaultSourceLimit, and in an Update it is the limit that the session has. A limit above the session's ceiling is
	// clamped to it, which SelectionResult says. It is at most MaxSourceLimitCeiling. AppliedLimit is the rule.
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

// Size returns the bytes of the texts of the selection, which MaxSelectionBytes bounds. It adds up lengths and
// allocates nothing.
func (s Selection) Size() int {
	size := 0
	for i := range s.Rules {
		size += len(s.Rules[i].Text)
		for j := range s.Rules[i].Where {
			f := &s.Rules[i].Where[j]
			size += len(f.Key)
			for _, value := range f.Values {
				size += len(value)
			}
		}
	}
	for _, refs := range [...][]string{s.Include, s.Exclude} {
		for _, id := range refs {
			size += len(id)
		}
	}
	return size
}

// AppliedLimit returns how many sources the session streams at once after the selection is applied. The limit of the
// selection is taken, and a limit of zero keeps the limit that the session has: current is that limit, which is
// DefaultSourceLimit when the session opens and the limit that it streams with when it is updated. A limit above the
// session's ceiling, which is at least one, is clamped to it. The sessions of the SDK and of a provider that writes its
// own use this one rule.
func (s Selection) AppliedLimit(current, ceiling int) int {
	limit := s.Limit
	if limit == 0 {
		limit = current
	}
	return min(limit, ceiling)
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
