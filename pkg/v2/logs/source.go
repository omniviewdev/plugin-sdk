package logsv2

import (
	"errors"
	"io"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// ErrSourceNotReady is what Open returns for a source that cannot be opened yet: the
// source turns pending, takes no slot and no failure is counted. An Updated event with
// a non-empty Instance for the source opens it again.
var ErrSourceNotReady = errors.New("log source is not ready")

// ErrReplayUnknown is what ReplayCount returns when it cannot tell how many of the first
// lines of a stream are replay: the opening carries no replay flags and no caught-up event.
var ErrReplayUnknown = errors.New("log replay is unknown")

// EndedError is what a source kind returns from Open, or from the Read of its stream, when the
// source has no stream to give and will have none: the previous container of one that never
// restarted, say. It is neither a failure nor a break that opens again. The source turns ended:
// its slot is free, it is not tried again, it counts for nothing in the breaker, and the view is
// told why, in the ended message of the source and in a system line "ended: <reason>" after the
// lines it delivered. A new Instance opens an ended source again. When the Read of a stream
// returns it, the stream has ended with that reason, and the last line that has no line break is
// still delivered, as it is at io.EOF.
//
// Reason is public text, as the reason of a SourceEvent is: valid UTF-8 and at most MaxReasonBytes
// bytes. The SDK replaces bytes that are not UTF-8 and cuts a longer text where a character ends.
// An EndedError may be returned as a value or as a pointer, and may be wrapped.
type EndedError struct {
	Reason string
}

// Error describes the end for a log; the view is told the reason as the SDK cleans it.
func (e EndedError) Error() string {
	if e.Reason == "" {
		return "log source ended"
	}
	return "log source ended: " + e.Reason
}

// SourceRef names a source: the index of its origin in the session's origins and the
// source's ID inside that origin.
type SourceRef struct {
	Origin uint32
	ID     string
}

// SourceOrigin is what a session shows logs for: a resource. The index of an origin in
// CreateSessionOptions.Origins is its origin number in every SourceRef.
type SourceOrigin struct {
	ResourceKey  string
	ResourceID   string
	ResourceData *resourcev2.Value
	// Reference and Route are the caller's actual bindings; see v1's CreateSessionOptions.
	Reference *resourcev2.ResourceReference
	Route     *resourcev2.AccessRoute
}

// LogSource is one log-producing entity of an origin. A resolver describes it; the
// SDK never changes it. Treat a LogSource as a value: the SDK copies its maps and slices
// when it stores it.
//
// Every text of a source is UTF-8 and bounded, because it travels in the messages of each session
// that lists, selects or reports the source, and a message that holds text that is not UTF-8 cannot
// be sent. A plugin whose names can hold other bytes, file paths for one, must escape them. The SDK
// drops a source that is beyond the bounds below, when the resolver lists it or reports it in an
// event, and logs that it did: the source is never stored, and an update that is out of bounds
// leaves the source as it was.
type LogSource struct {
	// ID is unique inside its origin and opaque. It is not empty, and at most MaxSourceIDBytes bytes.
	ID string
	// Kind selects the SourceKind that opens the source. At most MaxSourceKindBytes bytes.
	Kind string
	// Label is the full display name: tooltip, copy, export. At most MaxSourceLabelBytes bytes.
	Label string
	// Labels holds the values of the resource's dimensions: at most MaxSourceLabels entries, a key at
	// most MaxSourceLabelKeyBytes bytes long and a value at most MaxSourceLabelValueBytes.
	Labels map[string]string
	// Rank orders the sources that compete for slots, lexicographically and computed
	// from this source alone; lower streams first. A rank change never stops a stream. At most
	// MaxSourceRank values.
	Rank []int64
	// Default is false for a source outside the default rule.
	Default bool
	// Instance is opaque. Empty means the source cannot be opened yet. A new value is a new stream
	// of the same source (a restarted container): it opens from its start once the current stream has
	// finished, and at once, as far as the start rate allows, when the source waits to reconnect.
	// At most MaxSourceInstanceBytes bytes.
	Instance string
}

// SourceEventType tells what a SourceEvent did to the catalog.
type SourceEventType int

const (
	// SourceAdded puts a source in the catalog; for an ID the catalog knows it is an update.
	SourceAdded SourceEventType = iota
	// SourceUpdated replaces the source with the same ID.
	SourceUpdated
	// SourceRemoved takes the source out of the catalog.
	SourceRemoved
)

// SourceEvent is a change of the catalog.
type SourceEvent struct {
	Type   SourceEventType
	Source LogSource
	// Reason is optional public-safe text. When the event gives a source that was opened a new
	// Instance, the SDK writes it in the system line ("restarted: <reason>") that goes ahead of the
	// first line the new instance delivers, with that line's timestamp, or when its stream ends if it
	// delivers none; for a removal, in the line that tells the source left. It is UTF-8 of at most
	// MaxReasonBytes bytes: the SDK replaces bytes that are not UTF-8 and cuts a longer text where
	// a character ends.
	Reason string
}

// ResolveRequest asks a resolver for the sources of one origin.
type ResolveRequest struct {
	// Origin is the resource whose sources are wanted, with its data and bindings.
	Origin SourceOrigin
	// Watch asks for Events: the session follows its sources.
	Watch bool
}

// OriginInfo names the resource of an origin; it is what a session reports of it.
type OriginInfo struct {
	ResourceKey string
	ResourceID  string
}

// ResolveResult is the current catalog of one origin and, when the request watched, the
// stream of its changes. Events must carry every change made after Sources was listed,
// and must stop, and be closed, when the call's context ends.
type ResolveResult struct {
	Sources []LogSource
	Events  <-chan SourceEvent
}

// SourceResolver lists, and watches, the sources of one origin. The context is the
// session's: it carries the connection and ends with the session.
type SourceResolver func(ctx *types.PluginContext, req ResolveRequest) (*ResolveResult, error)

// SourceDimension names a label key the UI may group and filter by.
type SourceDimension struct {
	// Key is a key of LogSource.Labels: UTF-8, not empty, not repeated within a resource and at most
	// MaxDimensionKeyBytes bytes.
	Key string
	// Label is what the UI shows: UTF-8, at most MaxDisplayLabelBytes bytes.
	Label string
}

// OptionKind names an option of a resource's logs. A kind that a newer plugin sends and this SDK
// does not know is kept as it came, and the zero value is none.
type OptionKind int

const (
	// OptionSince lets the user ask for the lines since a time.
	OptionSince OptionKind = iota + 1
	// OptionPrevious lets the user ask for the previous instance of a source.
	OptionPrevious
	// OptionTail lets the user ask for the last lines of each source.
	OptionTail
)

// LogOption declares an option a resource supports, with the label the UI shows.
type LogOption struct {
	Kind OptionKind
	// Label is what the UI shows: UTF-8, at most MaxDisplayLabelBytes bytes.
	Label string
}

// LogResource describes the logs of one resource kind. The key it is registered under in
// PluginOpts.Resources is the resource kind: UTF-8, not empty and at most MaxResourceKeyBytes bytes.
type LogResource struct {
	// Resolve lists, and watches, the sources of one origin.
	Resolve SourceResolver
	// Dimensions are the label keys the UI may group and filter by, in order.
	Dimensions []SourceDimension
	// LimitCeiling is the highest limit a session of the resource accepts; zero: the
	// SDK ceiling (SDKLimitCeiling). It is at most MaxLimitCeiling.
	LimitCeiling int32
	// Options say which of since, previous and tail the resource supports: at most one of each kind.
	Options []LogOption
}

// OpenFunc opens the stream of one source. The reader yields the source's lines; a line
// starts with an RFC 3339 timestamp and a space when the source can supply one, and the
// SDK reads it as the line's timestamp. The SDK closes the reader. See SourceKind for what the
// function owes its context, and for its errors.
type OpenFunc func(ctx *types.PluginContext, req OpenRequest) (io.ReadCloser, error)

// ReplayCountFunc tells how many of the first lines of the stream Open will open for req
// are replay: lines the source already held. It may return ErrReplayUnknown.
type ReplayCountFunc func(ctx *types.PluginContext, req OpenRequest) (int64, error)

// SourceKind opens the sources of one kind. The key it is registered under in PluginOpts.Kinds is
// the value of LogSource.Kind: UTF-8, not empty and at most MaxKindKeyBytes bytes.
//
// The context that each function gets is the one of the reader of one source. It ends when the
// source is stopped (deselected, preempted by a pin or a lowered limit, removed) and when the session
// ends, and every function must honour it: one that does not return when its context ends holds the
// slot of its source, and with it the session and the lease on its connection, for ever. The session
// then never finishes: CloseSession gives up after ten seconds, and Manager.Close and Manager.Wait
// never return. The SDK stops a stream that is open by closing it, so the Close of the stream that
// Open returns must make a Read that is blocked return.
//
// An error from Open, ReplayCount or Read is classified by the class it carries: an error made with
// resourcev2.NewError, or one that wraps it. NOT_FOUND, FORBIDDEN, PERMISSION_DENIED, UNAUTHORIZED,
// INVALID_REQUEST, INVALID_INPUT and UNSUPPORTED are permanent: the source fails at once and is not
// tried again. Every other class, and every error that carries none (a raw error of the provider or
// of the network), is transient: the source reconnects after a backoff, holding its slot, for as long
// as it stays selected; a session that does not follow gives it MaxAttemptsWithoutFollow attempts. A
// kind therefore returns a classified error for what trying again cannot cure: a raw 403 of the
// provider would be retried for ever. ErrSourceNotReady, EndedError and ErrReplayUnknown are the
// errors that are not failures.
type SourceKind struct {
	Open OpenFunc
	// ReplayCount is optional. The SDK calls it, for a session that asked for replay markers,
	// before the first opening of an instance; a resumed opening skips it.
	ReplayCount ReplayCountFunc
}

// OpenRequest asks a source kind to open one source's stream.
type OpenRequest struct {
	Ref    SourceRef
	Origin SourceOrigin
	Source LogSource
	// Follow keeps the stream open for the lines that come.
	Follow bool
	// Previous asks for the previous instance of the source.
	Previous bool
	// TailLines is the number of last lines wanted. Zero means that no limit is set, not that no
	// lines are wanted: the stream opens as it does for a source that is asked for no tail, which for
	// a kind that reads a log is all of it. There is no value yet for no backlog.
	TailLines int64
	// SinceTime asks for the lines since a time.
	SinceTime *time.Time
	// Resume is set when the stream opens again where an earlier one stopped. The point belongs to
	// one instance of the source: a new instance has none until it has delivered a line of its own,
	// and opens from its start, with no Resume and no TailLines, until then. The SDK drops
	// the lines before Resume.After and the first Resume.SkipAt at After, so a kind that
	// cannot use it may ignore it; a kind that can asks its source for the lines since
	// After, After included, which makes the stream short. A stream that starts after After
	// with fewer lines at After than were delivered there is read as one that lost lines (the
	// source wrote more than the tail meanwhile), and the viewer is told that lines may be
	// missing; a source whose since is exclusive must be asked from just before After.
	Resume *Resume
}

// Resume is the point an interrupted source goes on from.
type Resume struct {
	// After is the timestamp of the last line delivered; the stream must include the lines at it.
	After time.Time
	// SkipAt is how many lines at After were delivered already.
	SkipAt int
}

// PluginOpts registers log resources and the kinds of source that serve them. A registration that
// cannot work is refused when the manager is made, and RegisterPlugin returns the error: a resource
// without a resolver, a kind without an Open function, a key that is empty or not UTF-8 or is longer
// than its bound, a ceiling beyond MaxLimitCeiling, and a dimension or an option that is empty,
// repeated or unknown, or whose label is not UTF-8 or is longer than MaxDisplayLabelBytes.
type PluginOpts struct {
	// Resources maps a resource kind to its description.
	Resources map[string]LogResource
	// Kinds maps a source kind to the code that opens it.
	Kinds map[string]SourceKind
}
