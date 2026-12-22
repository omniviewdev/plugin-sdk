package signals

// SourceInfo is a source of a session's catalog as the session reports it: in a page of sources and in a report of its
// state. It is not the entry of the log source table of a frame, which says what the lines of a source that has
// streamed are about and holds a number of its session: a source that has not streamed has no number. The two share
// the id and the labels.
type SourceInfo struct {
	// ID is the id of the source in its plugin, which is opaque to the host: the id of its SourceEntry, and the id that
	// a selection names. It is not empty and at most MaxSourceIDBytes.
	ID string
	// Kind is the kind of the source, which says how the plugin opens it. It is at most MaxSourceKindBytes.
	Kind string
	// Label is the full display name of the source. It is at most MaxSourceLabelBytes.
	Label string
	// Labels hold the values of the dimensions of the source's resource, under the caps of a log source's labels.
	Labels []Label
	// Default is false for a source that is outside the default rule.
	Default bool
	// State is the state of the source in the session.
	State SourceState
	// WaitingReason says why a source in the state StateWaiting has no slot, and it is empty for a source in any other
	// state. A waiting source that has no reason is one that the plugin gave none to, which a host shows as waiting.
	WaitingReason WaitingReason
	// FailureCode is the class of the failure of a failed source. It is at most MaxNameBytes.
	FailureCode string
	// FailureMessage says in public words why a source failed. It is at most MaxMessageBytes.
	FailureMessage string
	// EndedMessage says in public words why an ended source has no stream. It is at most MaxMessageBytes.
	EndedMessage string
	// Selected is true when the session's selection covers the source.
	Selected bool
	// Pinned is true when the selection includes the source.
	Pinned bool
}

// Validate checks the source against its caps, and returns the first refusal as an *Error, or nil. The rule is
// RuleSourceEntry for an id, a text or a label that breaks a cap, RuleEnum for a state or a reason that is no word,
// and RuleMessage for a message.
func (s SourceInfo) Validate() error {
	if err := checkSourceInfo(&s); err != nil {
		return err
	}
	return nil
}

// Summary counts the sources of a session. A count that is nil is one that the provider does not know, as one whose
// catalog is paged by its own source may not, and a count that is absent is never zero.
type Summary struct {
	// Total is the sources that are not removed. Selected, Waiting, Pending and Failed count the sources that are in
	// those states or are selected. Each is nil or not negative.
	Total    *int
	Selected *int
	Waiting  *int
	Pending  *int
	Failed   *int
	// Dropped counts the sources that the provider named for the session and left out of its catalog: a description
	// beyond its bounds, a catalog or a listing that was full, or a source that the session had no room to schedule. It
	// counts sources and never log lines, which the stream does not drop, and a read of rows does not add to it. Nil is
	// not known, as from a provider that does not count them or can no longer; otherwise it is from zero to
	// MaxSourceCount.
	Dropped *int
	// Streaming counts the sources that hold a slot: connecting, streaming or reconnecting.
	Streaming int
	// FailureClass is the class of the failure that holds promotions back, or of the latest failed source. It is at
	// most MaxNameBytes.
	FailureClass string
	// Limit is how many sources stream at once, and Ceiling the most that it may be. Each is from zero to
	// MaxSourceLimitCeiling.
	Limit   int
	Ceiling int
	// Revision is the revision of the catalog that the counts are of. See SelectionResult.Revision.
	Revision uint64
	// CatalogStopped is true once the provider no longer sees the sources that come and go, so that the list is not
	// live: the sources that stream keep streaming. False is a catalog that is followed.
	CatalogStopped bool
}

// SourcesRequest asks a session for a page of its catalog.
type SourcesRequest struct {
	// Text keeps the sources that hold it, as SourceRule.Text does. It is at most MaxSelectionTextBytes.
	Text string
	// Where keeps the sources that every filter holds for: at most MaxRuleFilters.
	Where []DimensionFilter
	// States keeps the sources in one of these states. None says every state but removed: a removed source is listed
	// only when StateRemoved is asked for. Each is a word and none is repeated.
	States []SourceState
	// Cursor is the Next of the previous page of a call that has the same text, filters and states, and it is empty
	// for the first page. It is at most MaxPageCursorBytes.
	Cursor string
	// Limit is the size of the page, from 1 to MaxPageSize, and zero asks for DefaultPageSize.
	Limit int
}

// Validate checks the request against its caps, and returns the first refusal as an *Error, or nil. The rule is
// RuleRequest for a count, a text or a filter that breaks a cap, RuleEnum for a state that is no word and RuleCursor
// for a cursor.
func (r SourcesRequest) Validate() error {
	if err := checkSourcesRequest(&r); err != nil {
		return err
	}
	return nil
}

// SourcePage is a page of a session's catalog, in label order and then id.
type SourcePage struct {
	// Sources are at most MaxPageSize.
	Sources []SourceInfo
	// Next is empty on the last page, and otherwise a cursor: opaque text that names a position in the order of the
	// catalog, and not a snapshot, so that it does not expire when the catalog changes. It is good for the session that
	// made it, for as long as the session lasts. A host keeps it whole. It is at most MaxPageCursorBytes.
	Next string
	// Revision is the revision of the catalog that the page was made from.
	Revision uint64
	// Total and Matching are optional and come with the first page: the sources of the catalog, and those that match
	// the request. Each is nil or not negative.
	Total    *int
	Matching *int
	// Facets are optional and come with the first page, at most MaxFacets.
	Facets []Facet
}

// Validate checks the page and every source in it, and returns the first refusal as an *Error, or nil. A page that
// holds more sources than MaxPageSize, or a count below zero, is RuleRows, and a source that breaks a rule is refused
// by it, with the position of the source in the Row.
func (p SourcePage) Validate() error {
	if err := checkSourcePage(&p); err != nil {
		return err
	}
	return nil
}

// Facet lists the values of one dimension among the sources that match every filter but the dimension's own.
type Facet struct {
	// Key is the key of a label of a source, which is a dimension of the session's resource. It is not empty and at
	// most MaxSourceLabelKeyBytes.
	Key string
	// Values are at most MaxFacetValues, the most frequent first.
	Values []FacetValue
	// More is true when the dimension has more values than are listed.
	More bool
}

// FacetValue is one value of a dimension and how many sources have it.
type FacetValue struct {
	// Value is at most MaxSourceLabelValueBytes.
	Value string
	// Count is nil when the provider does not know it, and otherwise it is not negative.
	Count *int
}

// FacetValuesRequest asks a session for a page of the values of one dimension.
type FacetValuesRequest struct {
	// Key is the dimension: a key of a label of a source. It is not empty and at most MaxSourceLabelKeyBytes.
	Key string
	// Text keeps the values that hold it, in any case. It is at most MaxSelectionTextBytes.
	Text string
	// Cursor is the Next of the previous page of a call that has the same key and text, and it is empty for the first
	// page. It is at most MaxPageCursorBytes.
	Cursor string
	// Limit is the size of the page, from 1 to MaxPageSize, and zero asks for DefaultPageSize.
	Limit int
}

// Validate checks the request against its caps, and returns the first refusal as an *Error of the rule RuleRequest, or
// of the rule RuleCursor for a cursor, or nil.
func (r FacetValuesRequest) Validate() error {
	if err := checkFacetValuesRequest(&r); err != nil {
		return err
	}
	return nil
}

// FacetValuePage is a page of the values of a dimension, in value order.
type FacetValuePage struct {
	// Values are at most MaxPageSize.
	Values []FacetValue
	// Next is empty on the last page, and otherwise a cursor that names the last value of the page in the order of the
	// values, as SourcePage.Next does. It is at most MaxPageCursorBytes.
	Next string
}

// Validate checks the page and every value in it, and returns the first refusal as an *Error, or nil. A page that
// holds more values than MaxPageSize is RuleRows, a value that breaks its caps is RuleLabels, and a cursor that does
// is RuleCursor.
func (p FacetValuePage) Validate() error {
	if err := checkFacetValuePage(&p); err != nil {
		return err
	}
	return nil
}
