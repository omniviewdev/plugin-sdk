package logs

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The bounds of what a provider describes its sources with. The text of a source travels in every message that lists,
// selects or reports it, so a source that is beyond them is dropped where it enters a session, alone: the others stay.
const (
	// MaxSourceInstanceBytes bounds LogSource.Instance.
	MaxSourceInstanceBytes = 1024
	// MaxResourceKeyBytes bounds the key of a resource that a provider registers.
	MaxResourceKeyBytes = 256
	// MaxKindKeyBytes bounds the key of a kind of source.
	MaxKindKeyBytes = 64
	// MaxDisplayLabelBytes bounds the label of a dimension: the text that a view shows.
	MaxDisplayLabelBytes = 256
	// MaxCatalogSources bounds the sources of the catalog of a session, those that left included up to
	// MaxRemovedSources: the sources of the catalog are the entries of the session's table, which MaxSources bounds. A
	// source that would be one more is dropped.
	MaxCatalogSources = MaxSources
	// MaxRemovedSources is how many sources that left the catalog it keeps, the latest, beside the ones that a selection
	// pins.
	MaxRemovedSources = signals.MaxRemovedSources
	// maxExamined is how many sources of a list that a resolver gave are looked at: the list is the plugin's, in memory,
	// and what is past the bound of a catalog is not read.
	maxExamined = 2 * MaxCatalogSources
)

// LogSource is one entity that writes logs, as a resolver lists it. The package never changes it, and copies what it
// keeps.
//
// Every text of a source is UTF-8 and bounded. A source that is beyond a bound is dropped when the resolver lists it
// or reports it in an event, and the others of the catalog are not touched: its description is never stored.
type LogSource struct {
	// ID is unique inside its origin and opaque. It is not empty, and at most signals.MaxSourceIDBytes.
	ID string
	// Kind selects the Kind that opens the source. At most signals.MaxSourceKindBytes.
	Kind string
	// Label is the full display name. At most signals.MaxSourceLabelBytes.
	Label string
	// Labels holds the values of the dimensions of the source's resource: at most signals.MaxLabels, a key at most
	// signals.MaxSourceLabelKeyBytes and a value at most signals.MaxSourceLabelValueBytes.
	Labels map[string]string
	// Rank orders the sources that compete for slots, lexicographically: lower first. At most MaxSourceRankValues.
	Rank []int64
	// Default is false for a source that is outside the default rule.
	Default bool
	// Instance is opaque. Empty means that the source cannot be opened yet. A new value is a new stream of the same
	// source, such as a restarted container. At most MaxSourceInstanceBytes.
	Instance string
}

// SourceEventType says what a SourceEvent did to the catalog.
type SourceEventType int

const (
	// SourceAdded puts a source in the catalog; for an id that the catalog knows it is an update.
	SourceAdded SourceEventType = iota
	// SourceUpdated replaces the source with the same id; for an id that the catalog does not know it is an add.
	SourceUpdated
	// SourceRemoved takes the source out of the catalog.
	SourceRemoved
)

// SourceEvent is a change of the catalog.
type SourceEvent struct {
	Type   SourceEventType
	Source LogSource
	// Reason is public text of at most MaxReasonBytes: bytes that are not UTF-8 become U+FFFD and a longer text is cut
	// where a character ends. For a new instance it is written in the line "restarted: <reason>" ahead of its first
	// line, and for a removal in the line "removed: <reason>" after its last.
	Reason string
}

// ResolveRequest asks a resolver for the sources of the origin of a session.
type ResolveRequest struct {
	// Origin is the subject whose sources are wanted: a resource of the connection of the session.
	Origin signals.QuerySubject
	// Watch asks for Events: the session follows its sources.
	Watch bool
}

// ResolveResult is the current catalog of an origin and, when the request watched, the stream of its changes. Events
// carries every change made after Sources was listed, and stops, and is closed, when the context of the call ends.
type ResolveResult struct {
	Sources []LogSource
	Events  <-chan SourceEvent
}

// Resolver lists, and watches, the sources of an origin. The context is the session's and ends with it; a resolver that
// does not return when it ends holds the opening of the session.
type Resolver func(ctx context.Context, req ResolveRequest) (*ResolveResult, error)

// Dimension names a label key that a view may group and filter by.
type Dimension struct {
	// Key is a key of LogSource.Labels: UTF-8, not empty, not repeated within a resource, at most
	// MaxDimensionKeyBytes.
	Key string
	// Label is what a view shows: UTF-8, at most MaxDisplayLabelBytes.
	Label string
}

// MaxDimensionKeyBytes bounds the key of a dimension, which is a key of a label of a source.
const MaxDimensionKeyBytes = signals.MaxSourceLabelKeyBytes

// Resource describes the logs of one kind of resource, which is the type of the address of the origin of a session.
type Resource struct {
	// Resolve lists, and watches, the sources of an origin.
	Resolve Resolver
	// Dimensions are the label keys that a view may group and filter by, in order: at most signals.MaxFacets.
	Dimensions []Dimension
	// LimitCeiling is the highest limit that a session of the resource accepts. Zero is signals.SourceLimitCeiling. It
	// is at most signals.MaxSourceLimitCeiling.
	LimitCeiling int
	// Options are what a view of the logs of the resource may offer, at most one of each kind.
	Options []signals.LogOption
}

// OpenRequest asks a kind to open the stream of one source.
type OpenRequest struct {
	// Ref names the source in the session.
	Ref SourceRef
	// Origin is the subject of the session.
	Origin signals.QuerySubject
	// Source is the source, as the catalog holds it.
	Source LogSource
	// Follow keeps the stream open for the lines that come.
	Follow bool
	// Previous asks for the previous instance of the source.
	Previous bool
	// TailLines is the number of last lines wanted. Zero sets no limit, which is not the same as no lines.
	TailLines int64
	// SinceTime asks for the lines since a time.
	SinceTime *time.Time
	// Resume is set when the stream goes on where an earlier one stopped; the package drops the lines before it, so a
	// kind that cannot use it may ignore it.
	Resume *Resume
}

// OpenFunc opens the stream of one source. The stream yields the lines of the source, each of which starts with an RFC
// 3339 time and a space when the source can give one. The package closes the stream, and closing it makes a blocked
// Read return. A function that does not return when its context ends holds the slot of its source, and with it the
// session.
//
// An error is classified by its kind (signals.Unsupported, NotFound, Invalid and the others): Unsupported, NotFound,
// Invalid and Denied are permanent, and the source fails at once. Every other error is transient: the source opens
// again after a backoff, holding its slot, for as long as it is selected.
// ErrSourceNotReady and EndedError are not failures.
type OpenFunc func(ctx context.Context, req OpenRequest) (io.ReadCloser, error)

// ReplayCountFunc says how many of the first lines of the stream that Open will open are replay: lines that the source
// already held. It may return ErrReplayUnknown.
type ReplayCountFunc func(ctx context.Context, req OpenRequest) (int64, error)

// Kind opens the sources of one kind.
type Kind struct {
	Open OpenFunc
	// ReplayCount is optional.
	ReplayCount ReplayCountFunc
}

// ProviderOptions is what a provider gives the package: the resources that it serves logs for, and the kinds of source
// that open their streams. The same tables serve live sessions and the read of rows.
type ProviderOptions struct {
	// Resources maps the type of the address of an origin to its description.
	Resources map[string]Resource
	// Kinds maps a source kind to the code that opens it.
	Kinds map[string]Kind
	// Clock is the time of the sessions. Nil is the real clock.
	Clock Clock
}

// ErrBadOptions is a registration that is beyond the bounds of ProviderOptions.
var ErrBadOptions = errors.New("logs: the resources and kinds of the provider are not valid")

// textFits reports whether s is UTF-8 of at most limit bytes. The length is checked first, so that a text that is far
// too long is not scanned.
func textFits(s string, limit int) bool { return len(s) <= limit && utf8.ValidString(s) }

// shownFits is textFits for a text that people and agents are shown, which holds no control character and no format
// character: such a text can hide what it says.
func shownFits(s string, limit int) bool {
	return textFits(s, limit) && !strings.ContainsFunc(s, unsafeText)
}

// validateOptions refuses a registration that cannot work: a resource without a resolver, a kind without an Open, a key
// that is empty, not UTF-8 or too long, a ceiling above the bound, a dimension that is empty or repeated.
//
//nolint:gocognit // One refusal after another, for each key of each table.
func validateOptions(opts *ProviderOptions) error {
	for key, res := range opts.Resources {
		if key == "" || !shownFits(key, MaxResourceKeyBytes) || res.Resolve == nil || res.LimitCeiling < 0 ||
			res.LimitCeiling > signals.MaxSourceLimitCeiling || len(res.Dimensions) > signals.MaxFacets {
			return ErrBadOptions
		}
		for i, d := range res.Dimensions {
			if d.Key == "" || !shownFits(d.Key, MaxDimensionKeyBytes) || !shownFits(d.Label, MaxDisplayLabelBytes) ||
				// The keys that the facet of a page of sources refuses (signals.Facet).
				d.Key == "__proto__" || d.Key == "constructor" || d.Key == "prototype" {
				return ErrBadOptions
			}
			for _, o := range res.Dimensions[:i] {
				if o.Key == d.Key {
					return ErrBadOptions
				}
			}
		}
		if !optionsFit(res.Options) {
			return ErrBadOptions
		}
	}
	for key, kind := range opts.Kinds {
		if key == "" || !shownFits(key, MaxKindKeyBytes) || kind.Open == nil {
			return ErrBadOptions
		}
	}
	return nil
}

// optionsFit reports whether the options are what a descriptor may hold: each of a kind of its own, with a shown label.
func optionsFit(options []signals.LogOption) bool {
	for i, option := range options {
		if option.Kind.Code() == 0 || !shownFits(option.Label, MaxDisplayLabelBytes) ||
			slices.ContainsFunc(options[:i], func(o signals.LogOption) bool { return o.Kind == option.Kind }) {
			return false
		}
	}
	return true
}

// sourceProblem says what is wrong with the description of a source, or returns "" when it is within the bounds. What
// it says holds none of the source's text.
func sourceProblem(src *LogSource) string {
	switch {
	case len(src.Labels) > signals.MaxLabels:
		return "there are too many labels"
	case len(src.Rank) > MaxSourceRankValues:
		return "the rank has too many values"
	case !textFits(src.Instance, MaxSourceInstanceBytes):
		return "the instance is too long or not UTF-8"
	}
	// The rest is the rule of the report that carries the source, which is the one rule that there is: what it refuses
	// is not listed, and what it accepts is a source that a page and a report can hold.
	info := signals.SourceInfo{
		ID: src.ID, Kind: src.Kind, Label: src.Label, Labels: sortedLabels(src.Labels), Default: src.Default,
		State: signals.StateAvailable,
	}
	if info.Validate() != nil {
		return "the description of the source is not within its bounds"
	}
	return ""
}

// sortedLabels is the labels of a source as a frame holds them: in the order of their keys.
func sortedLabels(m map[string]string) []signals.Label {
	if len(m) == 0 {
		return nil
	}
	labels := make([]signals.Label, 0, len(m))
	for k, v := range m {
		labels = append(labels, signals.Label{Key: k, Value: v})
	}
	slices.SortFunc(labels, func(a, b signals.Label) int { return strings.Compare(a.Key, b.Key) })
	return labels
}

// timeOfMicros is the time of an instant in microseconds.
func timeOfMicros(micros int64) time.Time { return time.UnixMicro(micros) }
