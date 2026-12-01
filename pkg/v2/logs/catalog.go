package logsv2

import "sync"

const (
	// DefaultPageSize is the page of a catalog call that does not ask for one.
	DefaultPageSize = 50
	// MaxPageSize is the largest page of a catalog call.
	MaxPageSize = 200
	// MaxFacetValues is the most values a facet lists.
	MaxFacetValues = 20
	// SnapshotWholeMax is the most sources a catalog may hold for a snapshot to list it whole.
	SnapshotWholeMax = 50
	// SnapshotSelectedExtra is how many sources a snapshot lists beyond the limit when the
	// catalog is too large to list whole: only the selected ones.
	SnapshotSelectedExtra = 100
)

// SourceState is the state of one source, owned by the session scheduler.
type SourceState int

const (
	// StateAvailable is a source in the catalog that is not selected.
	StateAvailable SourceState = iota + 1
	// StateWaiting is a selected source without a slot; see WaitingReason.
	StateWaiting
	// StatePending is a selected source that cannot be opened yet.
	StatePending
	// StateConnecting is a source that holds a slot and is being opened.
	StateConnecting
	// StateStreaming is a source whose stream is open.
	StateStreaming
	// StateReconnecting is a source that holds a slot and whose stream opens again after a
	// transient failure.
	StateReconnecting
	// StateEnded is a source whose stream finished on its own.
	StateEnded
	// StateFailed is a source that failed for good.
	StateFailed
	// StateRemoved is a source that left the catalog.
	StateRemoved
)

// holdsSlot reports whether a source in the state counts against the limit.
func (s SourceState) holdsSlot() bool {
	return s == StateConnecting || s == StateStreaming || s == StateReconnecting
}

// WaitingReason says why a selected source has no slot.
type WaitingReason int

const (
	// WaitingNone is the reason of a source that is not waiting.
	WaitingNone WaitingReason = iota
	// WaitingLimit means every slot of the session's limit is taken.
	WaitingLimit
	// WaitingBreaker means repeated failures hold promotions back.
	WaitingBreaker
)

// SourceInfo is a source as a session reports it.
type SourceInfo struct {
	Ref            SourceRef
	Kind           string
	Label          string
	Labels         map[string]string
	Default        bool
	State          SourceState
	WaitingReason  WaitingReason
	FailureCode    string
	FailureMessage string
	// Selected is true when the session's selection covers the source.
	Selected bool
	// Pinned is true when the selection includes the source.
	Pinned bool
}

// Summary counts the sources of a session.
type Summary struct {
	Total    int
	Selected int
	// Streaming counts the sources that hold a slot: connecting, streaming or reconnecting.
	Streaming int
	Waiting   int
	Pending   int
	Failed    int
	// FailureClass is the class of the failure that holds promotions back, or of the latest
	// failed source.
	FailureClass string
	Limit        int32
	Ceiling      int32
	// Revision counts the changes of the selection, the limit and the catalog.
	Revision uint64
}

// ListSourcesRequest asks for a page of the catalog.
type ListSourcesRequest struct {
	// Text is the same matcher as SourceRule.Text.
	Text  string
	Where []DimensionFilter
	// States keeps the sources in one of these states; empty: every state but removed.
	States []SourceState
	// Cursor is the Next of the previous page.
	Cursor string
	// Limit is the page size: at most MaxPageSize; zero: DefaultPageSize.
	Limit int
}

// SourcePage is a page of the catalog in label order, then id.
type SourcePage struct {
	Sources []SourceInfo
	// Next is empty on the last page.
	Next     string
	Revision uint64
	// Total and Matching, and Facets, are optional and come with the first page.
	Total    *int
	Matching *int
	Facets   []Facet
}

// Facet lists the values of one dimension among the sources that match every filter but
// the dimension's own.
type Facet struct {
	Key string
	// Values are at most MaxFacetValues, the most frequent first.
	Values []FacetValue
	// More is true when the dimension has more values than listed.
	More bool
}

// FacetValue is one value of a dimension and how many sources have it.
type FacetValue struct {
	Value string
	Count int
}

// FacetValuesRequest asks for a page of the values of one dimension.
type FacetValuesRequest struct {
	Key string
	// Text keeps the values that hold it, case-insensitively.
	Text   string
	Cursor string
	// Limit is the page size: at most MaxPageSize; zero: DefaultPageSize.
	Limit int
}

// FacetValuePage is a page of the values of a dimension in value order.
type FacetValuePage struct {
	Values []FacetValue
	// Next is empty on the last page.
	Next string
}

// row is one source in a catalogView.
type row struct {
	info SourceInfo
	text string
	rank []int64
}

// catalogView is an immutable picture of a session's catalog that the catalog calls read
// without the scheduler.
type catalogView struct {
	rows     []row // label, id, origin
	live     int   // rows that are not removed
	revision uint64
	dims     []SourceDimension

	facetMu sync.Mutex
	facets  map[string][]FacetValue
}

// newCatalogView sorts rows into a view.
func newCatalogView(rows []row, revision uint64, dims []SourceDimension) *catalogView {
	return &catalogView{rows: rows, revision: revision, dims: dims}
}

// list returns a page of the catalog.
func (v *catalogView) list(req ListSourcesRequest) (*SourcePage, error) {
	return &SourcePage{}, nil
}

// facetValues returns a page of the values of one dimension.
func (v *catalogView) facetValues(req FacetValuesRequest) (*FacetValuePage, error) {
	return &FacetValuePage{}, nil
}

// snapshot lists the sources a session snapshot carries: the whole catalog while it holds at
// most SnapshotWholeMax sources, otherwise the selected sources, those that hold a slot
// first, at most limit plus SnapshotSelectedExtra.
func (v *catalogView) snapshot(limit int) []SourceInfo { return nil }
