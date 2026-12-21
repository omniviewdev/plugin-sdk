package signals

import "time"

// Caps of a live session: the batch and the flow control of a stream, the sources of a session, and its selection and
// its catalog calls. They are kept apart from the caps of a single frame in limits.go, whose cap table test reads that
// file and holds a row for each of its constants. Every cap here has a row in the cap table of the stream, and a cap
// added here is covered by adding a row there. A cap that is logs v2's says which constant of pkg/v2/logs it equals,
// and the values are the same so that a stream of the new reader has the bounds of the one it replaces.
const (
	// MaxBatchRows is the most rows that a plugin puts in one stream frame before it sends it. It is logs v2's
	// MaxBatchLines.
	MaxBatchRows = 100
	// MaxBatchBytes is the most content that a plugin puts in one stream frame before it sends it. A line that alone
	// reaches it travels alone. It is logs v2's MaxBatchBytes.
	MaxBatchBytes = 1 << 20
	// BatchDelay is the longest that a row waits in a plugin for others before its frame is sent. It is logs v2's
	// BatchDelay. It is a bound and not a timer: the reader arms one deadline for it while a batch is open.
	BatchDelay = 20 * time.Millisecond
	// FlowBudgetBytes is the bytes that one session holds between its readers and its output, which is its credit: a
	// sender that has none waits, and no row is dropped in the plugin. It is logs v2's flowBudget.
	FlowBudgetBytes = 4 << 20
	// OutputBuffer is the room of the output that all the sessions of one plugin share. It is small on purpose. It is
	// logs v2's streamOutputBuffer.
	OutputBuffer = 4

	// DefaultSourceLimit is how many sources a session streams at once when its selection does not say. It is logs
	// v2's DefaultLimit.
	DefaultSourceLimit = 20
	// SourceLimitCeiling is the most sources that a session streams at once, for a resource that declares no ceiling.
	// It is logs v2's SDKLimitCeiling.
	SourceLimitCeiling = 100
	// MaxSourceLimitCeiling is the most sources that a session streams at once, for a resource that declares a ceiling.
	// It is logs v2's MaxLimitCeiling.
	MaxSourceLimitCeiling = 1000
	// MaxRemovedSources is how many removed sources a session's catalog keeps. It is logs v2's MaxRemovedEntries.
	MaxRemovedSources = 1000

	// MaxSelectionRefs bounds the sources that a selection includes and excludes together. It is logs v2's
	// MaxSelectionRefs.
	MaxSelectionRefs = 5000
	// MaxSelectionRules bounds the rules of a selection. It is this package's own cap.
	MaxSelectionRules = 16
	// MaxRuleFilters bounds the filters of a rule, and of a request for a page of sources. It is this package's own cap,
	// and the one of MaxLabels, because a source has that many labels to filter by.
	MaxRuleFilters = MaxLabels
	// MaxFilterValues bounds the values of one filter. It is this package's own cap.
	MaxFilterValues = 256
	// MaxSelectionTextBytes bounds the text that a rule or a request searches for. It is this package's own cap.
	MaxSelectionTextBytes = 256
	// MaxSelectionBytes bounds the bytes of the texts of a selection, as Selection.Size counts them. The caps of its
	// parts alone let a selection hold tens of megabytes, which the transport's budget for a message does not. It is
	// this package's own cap.
	MaxSelectionBytes = 1 << 20

	// MaxSourceCount bounds a count of sources that a report or a page gives: the sources of a catalog, those that
	// match, the sources of a state, and the sources that have a value of a facet. It is this package's own cap.
	MaxSourceCount = 1 << 20
	// MaxSessionTableEntries bounds the entries that a session holds in each of its tables, the subjects and the log
	// sources, at one time. Past it the session retires entries (SessionRetired) before it sends a frame that has a
	// new one, and a number is never reused. It is this package's own cap, four frames of MaxTableEntries.
	MaxSessionTableEntries = 4 * MaxTableEntries
	// MaxSessionTableBytes bounds the bytes that the entries of a session's tables hold at one time, as the size of a
	// frame's tables counts them. The entries are bounded in number and not in size, and one can hold about 10 KB. The
	// session retires entries when either bound is reached. It is this package's own cap.
	MaxSessionTableBytes = 16 << 20

	// MaxSourceKindBytes bounds the kind of a source. It is logs v2's MaxSourceKindBytes.
	MaxSourceKindBytes = 64
	// MaxSourceLabelBytes bounds the display name of a source. It is logs v2's MaxSourceLabelBytes.
	MaxSourceLabelBytes = 2048

	// DefaultPageSize is the page of a call that lists sources or the values of a facet and does not ask for a size. It
	// is logs v2's DefaultPageSize.
	DefaultPageSize = 50
	// MaxPageSize is the largest page of such a call, and the most that a page holds. It is logs v2's MaxPageSize.
	MaxPageSize = 200
	// MaxFacetValues is the most values that a facet that comes with a page of sources lists. It is logs v2's
	// MaxFacetValues.
	MaxFacetValues = 20
	// MaxFacets bounds the facets that come with a page of sources, a facet for each dimension that a resource
	// declares. It is this package's own cap.
	MaxFacets = 32
	// MaxPageCursorBytes bounds the cursor of a page of sources or of a facet, which names a position in the order of a
	// session's catalog and is as long as the text that it names: logs v2's longest is about 4.2 KB. It is this
	// package's own cap, and the cursor of a read of rows keeps MaxCursorBytes.
	MaxPageCursorBytes = 4352
)
