package logsv2

import "time"

const (
	// MaxBatchLines is the most lines a batch carries.
	MaxBatchLines = 100
	// MaxBatchBytes is the most content a batch carries; a line that alone reaches it
	// travels alone.
	MaxBatchBytes = 1 << 20
	// BatchDelay is the longest a line waits for others before its batch is sent.
	BatchDelay = 20 * time.Millisecond
	// MaxLineBytes is the longest line the SDK reads as one line; a longer one is read as
	// several, each at most this long.
	MaxLineBytes = 1 << 20
)

// LogLineOrigin tells where a line comes from. Its values are the numbers of the proto enum: a
// number that a newer plugin sends and this SDK does not know is kept as it came, so it equals none
// of the constants below, and a reader treats it as an origin it does not know, not as the nearest one.
type LogLineOrigin int32

const (
	// LogLineOriginUnspecified is the zero value: the plugin did not say where the line comes from.
	LogLineOriginUnspecified LogLineOrigin = iota
	// LogLineOriginCurrent is a line of the source's current instance.
	LogLineOriginCurrent
	// LogLineOriginPrevious is a line of the source's previous instance.
	LogLineOriginPrevious
	// LogLineOriginSystem is a line the SDK wrote: a lifecycle marker. A restarted, resumed or gap
	// line goes ahead of the first line its stream delivers and carries that line's timestamp, so that
	// it sits among the lines it is about. Every other system line carries the time it was written, and
	// so does one of these when that line has no timestamp or its stream ended before it delivered one.
	LogLineOriginSystem
)

// LogLevel is the severity of a line. A level that a newer plugin sends and this SDK does not
// know is kept as it came.
type LogLevel int

const (
	// LogLevelUnspecified means no severity was assigned.
	LogLevelUnspecified LogLevel = iota
	// LogLevelTrace is fine-grained tracing.
	LogLevelTrace
	// LogLevelDebug is diagnostic output.
	LogLevelDebug
	// LogLevelInfo is routine output.
	LogLevelInfo
	// LogLevelWarn is a potential problem.
	LogLevelWarn
	// LogLevelError is a failed operation.
	LogLevelError
	// LogLevelFatal is a failure that prevents going on.
	LogLevelFatal
)

// LogLine is one line of a source. N names the source and instance in the session's table; it
// starts at 1, and 0 is never sent.
type LogLine struct {
	N uint32
	// TimestampMicros is in epoch microseconds; zero means the line has none.
	TimestampMicros int64
	Content         []byte
	Level           LogLevel
	Origin          LogLineOrigin
	// Replay is true for a line the source already held when its stream opened, up to the
	// source's caught-up event. It is set only when the source's entry says replay.
	Replay bool
}

// SourceEntry names one source's instance. A batch carries an entry for each n it uses for
// the first time in the session. One n belongs to one (source, instance) and is never reused. An
// n starts at 1, and 0 is never sent.
type SourceEntry struct {
	N      uint32
	Ref    SourceRef
	Label  string
	Labels map[string]string
	// Replay is true when the source's lines carry the replay flag and a caught-up event
	// follows its replay.
	Replay bool
}

// LogLineBatch is what the plugin sends for the lines of a session: at most MaxBatchLines
// lines, MaxBatchBytes of content or BatchDelay of lines; an oversized line travels alone.
// Sources holds the entries of the n that the lines use for the first time. A host that drops a
// batch it cannot take, to bound its memory, must still keep the Sources of the batch: an n is
// described once, in the first batch that uses it, so the lines that use it later have no label
// without it.
type LogLineBatch struct {
	Sources []SourceEntry
	Lines   []LogLine
}

// EventType tells what an Event reports.
type EventType int

const (
	// EventSourceState reports the state of a selected source.
	EventSourceState EventType = iota
	// EventSourceCaughtUp reports that a source's replay has been delivered.
	EventSourceCaughtUp
	// EventSummary reports the counts of the catalog; at most one every SummaryInterval.
	EventSummary
	// EventSessionReady reports that every source given a slot at the start has opened,
	// ended, failed or turned pending.
	EventSessionReady
	// EventSessionEnded reports the end of the session and its cause.
	EventSessionEnded
)

// EndCause says why a session ended. A cause that a newer plugin sends and this SDK does not know
// is kept as it came, and the zero value is none.
type EndCause int

const (
	// EndClosed means CloseSession was called.
	EndClosed EndCause = iota + 1
	// EndCompleted means a session that does not follow ran out of work.
	EndCompleted
	// EndPluginStopped means the plugin is stopping.
	EndPluginStopped
	// EndConnectionLost means the connection the session ran on was retired.
	EndConnectionLost
	// EndFailed means the session could not go on.
	EndFailed
)

// Event is a report on a session.
type Event struct {
	Type EventType
	// Source is set for EventSourceState.
	Source SourceInfo
	// Ref is set for EventSourceCaughtUp.
	Ref SourceRef
	// Summary is set for EventSummary.
	Summary Summary
	// Cause and Message are set for EventSessionEnded.
	Cause   EndCause
	Message string
}

// StreamCommand is a command on the stream's input. A command that a newer host sends and this
// SDK does not know is kept as it came, and a plugin ignores it.
type StreamCommand int

const (
	// StreamCommandClose has the effect of CloseSession.
	StreamCommandClose StreamCommand = iota + 1
)

// StreamInput is a message from the host to the plugin on the stream.
type StreamInput struct {
	SessionID string
	Command   StreamCommand
}

// StreamOutput is a message from the plugin to the host on the stream: a batch of lines or
// an event of one session. A client's output also ends with a message whose Err is set when
// the stream broke; it never travels on the wire.
//
// A message with no Batch, no Event and no Err carries a payload that this SDK does not know, which
// a newer plugin sent: a consumer ignores it. It is not an error, and it is not a batch with no
// lines. The SessionID can be that of a session that CreateSession has not returned for yet: the
// output of a session can reach the host before the reply to its creation does.
type StreamOutput struct {
	SessionID string
	Batch     *LogLineBatch
	Event     *Event
	Err       error
}
