package signals

import (
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The conversions of the types of a live session between Go and the messages of signals.proto, under the rules of
// catalog_proto.go. A session carries one signal, which the message holds as a list that admission caps at one, so that
// a request that names two is refused on the wire with RuleWire and not only by Validate. The frames of a stream are
// Frame.ToProto and FromProto, and the numbers that frame the messages of a stream (the session, the call, the ack) are
// the transport's and have no Go type here.

// maxOpenSignals is the signals that the opening of a session holds on the wire.
const maxOpenSignals = 1

// ToProto returns the message of the opening of a session.
func (r OpenRequest) ToProto() *signalspb.OpenRequest {
	return &signalspb.OpenRequest{
		Connection: r.Connection,
		Origin:     querySubjectToProto(&r.Origin),
		Signals:    r.Signals,
		Selection:  r.Selection.ToProto(),
		Since:      r.Since,
		Tail:       r.Tail,
		Follow:     r.Follow,
		Previous:   r.Previous,
	}
}

// OpenRequestFromProto returns the opening that a message holds. It is what the host sent, and the plugin validates it
// before any provider code runs.
func OpenRequestFromProto(m *signalspb.OpenRequest) (OpenRequest, error) {
	return lift(openRequestFromProto(m))
}

func openRequestFromProto(m *signalspb.OpenRequest) (OpenRequest, *Error) {
	if m == nil {
		return OpenRequest{}, refuseNoMessage("opening")
	}
	if len(m.GetSignals()) > maxOpenSignals {
		return OpenRequest{}, refuseCount("signals")
	}
	origin, err := querySubjectFromProto(m.GetOrigin())
	if err != nil {
		return OpenRequest{}, err
	}
	selection, err := selectionFromProto(m.GetSelection())
	if err != nil {
		return OpenRequest{}, err
	}
	return OpenRequest{
		Connection: m.GetConnection(),
		Origin:     origin,
		Signals:    nilIfNoStrings(m.GetSignals()),
		Selection:  selection,
		Since:      m.GetSince(),
		Tail:       m.GetTail(),
		Follow:     m.GetFollow(),
		Previous:   m.GetPrevious(),
	}, nil
}

// ToProto returns the message of the selection.
func (s Selection) ToProto() *signalspb.Selection {
	out := &signalspb.Selection{Include: s.Include, Exclude: s.Exclude, Limit: int64(s.Limit)}
	if len(s.Rules) > 0 {
		out.Rules = make([]*signalspb.SourceRule, len(s.Rules))
		for i := range s.Rules {
			out.Rules[i] = &signalspb.SourceRule{
				DefaultsOnly: s.Rules[i].DefaultsOnly, Text: s.Rules[i].Text, Where: filtersToProto(s.Rules[i].Where),
			}
		}
	}
	return out
}

func filtersToProto(where []DimensionFilter) []*signalspb.DimensionFilter {
	if len(where) == 0 {
		return nil
	}
	out := make([]*signalspb.DimensionFilter, len(where))
	for i := range where {
		out[i] = &signalspb.DimensionFilter{Key: where[i].Key, Values: where[i].Values, Not: where[i].Not}
	}
	return out
}

// SelectionFromProto returns the selection that a message holds.
func SelectionFromProto(m *signalspb.Selection) (Selection, error) {
	return lift(selectionFromProto(m))
}

// selectionFromProto returns the selection of a message, which is the selection that selects nothing for a message that
// is absent: a request that carries none has not asked for any source.
func selectionFromProto(m *signalspb.Selection) (Selection, *Error) {
	switch {
	case len(m.GetRules()) > MaxSelectionRules:
		return Selection{}, refuseCount("rules")
	case len(m.GetInclude())+len(m.GetExclude()) > MaxSelectionRefs:
		return Selection{}, refuseCount("sources")
	}
	out := Selection{
		Include: nilIfNoStrings(m.GetInclude()), Exclude: nilIfNoStrings(m.GetExclude()), Limit: intOf(m.GetLimit()),
	}
	if len(m.GetRules()) == 0 {
		return out, nil
	}
	if holdsNil(m.GetRules()) {
		return Selection{}, refuseNilElement()
	}
	out.Rules = make([]SourceRule, len(m.GetRules()))
	for i, rule := range m.GetRules() {
		where, err := filtersFromProto(rule.GetWhere())
		if err != nil {
			return Selection{}, err
		}
		out.Rules[i] = SourceRule{DefaultsOnly: rule.GetDefaultsOnly(), Text: rule.GetText(), Where: where}
	}
	return out, nil
}

func filtersFromProto(where []*signalspb.DimensionFilter) ([]DimensionFilter, *Error) {
	if len(where) > MaxRuleFilters {
		return nil, refuseCount("filters")
	}
	if len(where) == 0 {
		return nil, nil
	}
	if holdsNil(where) {
		return nil, refuseNilElement()
	}
	out := make([]DimensionFilter, len(where))
	for i, f := range where {
		if len(f.GetValues()) > MaxFilterValues {
			return nil, refuseCount("filter values")
		}
		out[i] = DimensionFilter{Key: f.GetKey(), Values: nilIfNoStrings(f.GetValues()), Not: f.GetNot()}
	}
	return out, nil
}

// ToProto returns the message of the result.
func (r SelectionResult) ToProto() *signalspb.SelectionResult {
	return &signalspb.SelectionResult{Revision: r.Revision, Limit: int64(r.Limit)}
}

// SelectionResultFromProto returns the result that a message holds.
func SelectionResultFromProto(m *signalspb.SelectionResult) (SelectionResult, error) {
	if m == nil {
		return lift(SelectionResult{}, refuseNoMessage("result"))
	}
	return SelectionResult{Revision: m.GetRevision(), Limit: intOf(m.GetLimit())}, nil
}

// ToProto returns the message of the request.
func (r SourcesRequest) ToProto() *signalspb.SourcesRequest {
	out := &signalspb.SourcesRequest{
		Text: r.Text, Where: filtersToProto(r.Where), Cursor: r.Cursor, Limit: int64(r.Limit),
	}
	if len(r.States) > 0 {
		out.States = make([]signalspb.SourceState, len(r.States))
		for i, state := range r.States {
			out.States[i] = wireEnum[signalspb.SourceState](state.Code())
		}
	}
	return out
}

// SourcesRequestFromProto returns the request that a message holds. A state that this version has no word for is
// kept as no word, which Validate refuses.
func SourcesRequestFromProto(m *signalspb.SourcesRequest) (SourcesRequest, error) {
	return lift(sourcesRequestFromProto(m))
}

func sourcesRequestFromProto(m *signalspb.SourcesRequest) (SourcesRequest, *Error) {
	if m == nil {
		return SourcesRequest{}, refuseNoMessage("request")
	}
	if len(m.GetStates()) > len(SourceStates()) {
		return SourcesRequest{}, refuseCount("states")
	}
	where, err := filtersFromProto(m.GetWhere())
	if err != nil {
		return SourcesRequest{}, err
	}
	out := SourcesRequest{Text: m.GetText(), Where: where, Cursor: m.GetCursor(), Limit: intOf(m.GetLimit())}
	if len(m.GetStates()) > 0 {
		out.States = make([]SourceState, len(m.GetStates()))
		for i, state := range m.GetStates() {
			out.States[i] = SourceStateFromCode(int(state))
		}
	}
	return out, nil
}

// ToProto returns the message of the request.
func (r FacetValuesRequest) ToProto() *signalspb.FacetValuesRequest {
	return &signalspb.FacetValuesRequest{Key: r.Key, Text: r.Text, Cursor: r.Cursor, Limit: int64(r.Limit)}
}

// FacetValuesRequestFromProto returns the request that a message holds.
func FacetValuesRequestFromProto(m *signalspb.FacetValuesRequest) (FacetValuesRequest, error) {
	if m == nil {
		return lift(FacetValuesRequest{}, refuseNoMessage("request"))
	}
	return FacetValuesRequest{Key: m.GetKey(), Text: m.GetText(), Cursor: m.GetCursor(), Limit: intOf(m.GetLimit())}, nil
}

func sourceInfoToProto(s *SourceInfo) *signalspb.SourceInfo {
	return &signalspb.SourceInfo{
		Id:             s.ID,
		Kind:           s.Kind,
		Label:          s.Label,
		Labels:         labelsToProto(s.Labels),
		Default:        s.Default,
		State:          wireEnum[signalspb.SourceState](s.State.Code()),
		WaitingReason:  wireEnum[signalspb.WaitingReason](s.WaitingReason.Code()),
		FailureCode:    s.FailureCode,
		FailureMessage: s.FailureMessage,
		EndedMessage:   s.EndedMessage,
		Selected:       s.Selected,
		Pinned:         s.Pinned,
	}
}

func sourceInfoFromProto(m *signalspb.SourceInfo) (SourceInfo, *Error) {
	if len(m.GetLabels()) > MaxLabels {
		return SourceInfo{}, refuseCount("labels")
	}
	if holdsNil(m.GetLabels()) {
		return SourceInfo{}, refuseNilElement()
	}
	return SourceInfo{
		ID:             m.GetId(),
		Kind:           m.GetKind(),
		Label:          m.GetLabel(),
		Labels:         labelsFromProto(m.GetLabels()),
		Default:        m.GetDefault(),
		State:          SourceStateFromCode(int(m.GetState())),
		WaitingReason:  WaitingReasonFromCode(int(m.GetWaitingReason())),
		FailureCode:    m.GetFailureCode(),
		FailureMessage: m.GetFailureMessage(),
		EndedMessage:   m.GetEndedMessage(),
		Selected:       m.GetSelected(),
		Pinned:         m.GetPinned(),
	}, nil
}

// ToProto returns the message of the page.
func (p SourcePage) ToProto() *signalspb.SourcePage {
	out := &signalspb.SourcePage{
		Next: p.Next, Revision: p.Revision, Total: optionalToProto(p.Total), Matching: optionalToProto(p.Matching),
	}
	if len(p.Sources) > 0 {
		out.Sources = make([]*signalspb.SourceInfo, len(p.Sources))
		for i := range p.Sources {
			out.Sources[i] = sourceInfoToProto(&p.Sources[i])
		}
	}
	if len(p.Facets) > 0 {
		out.Facets = make([]*signalspb.Facet, len(p.Facets))
		for i := range p.Facets {
			out.Facets[i] = &signalspb.Facet{
				Key: p.Facets[i].Key, Values: facetValuesToProto(p.Facets[i].Values), More: p.Facets[i].More,
			}
		}
	}
	return out
}

func facetValuesToProto(values []FacetValue) []*signalspb.FacetValue {
	if len(values) == 0 {
		return nil
	}
	out := make([]*signalspb.FacetValue, len(values))
	for i := range values {
		out[i] = &signalspb.FacetValue{Value: values[i].Value, Count: optionalToProto(values[i].Count)}
	}
	return out
}

// SourcePageFromProto returns the page that a message holds. It is what a plugin sent, and the host validates it.
func SourcePageFromProto(m *signalspb.SourcePage) (SourcePage, error) {
	return lift(sourcePageFromProto(m))
}

func sourcePageFromProto(m *signalspb.SourcePage) (SourcePage, *Error) {
	if m == nil {
		return SourcePage{}, refuseNoMessage("page")
	}
	switch {
	case len(m.GetSources()) > MaxPageSize:
		return SourcePage{}, refuseCount("sources")
	case len(m.GetFacets()) > MaxFacets:
		return SourcePage{}, refuseCount("facets")
	case holdsNil(m.GetSources()) || holdsNil(m.GetFacets()):
		return SourcePage{}, refuseNilElement()
	}
	// The counts are optional, and nil says that the plugin does not know it, which a getter would lose.
	out := SourcePage{
		Next: m.GetNext(), Revision: m.GetRevision(),
		Total:    optionalFromProto(m.Total),    //nolint:protogetter // Presence is the meaning of an optional count.
		Matching: optionalFromProto(m.Matching), //nolint:protogetter // Presence is the meaning of an optional count.
	}
	if len(m.GetSources()) > 0 {
		out.Sources = make([]SourceInfo, len(m.GetSources()))
		for i, source := range m.GetSources() {
			var err *Error
			if out.Sources[i], err = sourceInfoFromProto(source); err != nil {
				return SourcePage{}, err
			}
		}
	}
	if len(m.GetFacets()) > 0 {
		out.Facets = make([]Facet, len(m.GetFacets()))
		for i, facet := range m.GetFacets() {
			values, err := facetValuesFromProto(facet.GetValues(), MaxFacetValues)
			if err != nil {
				return SourcePage{}, err
			}
			out.Facets[i] = Facet{Key: facet.GetKey(), Values: values, More: facet.GetMore()}
		}
	}
	return out, nil
}

func facetValuesFromProto(values []*signalspb.FacetValue, most int) ([]FacetValue, *Error) {
	if len(values) > most {
		return nil, refuseCount("values")
	}
	if len(values) == 0 {
		return nil, nil
	}
	if holdsNil(values) {
		return nil, refuseNilElement()
	}
	out := make([]FacetValue, len(values))
	for i, v := range values {
		out[i] = FacetValue{
			Value: v.GetValue(),
			Count: optionalFromProto(v.Count), //nolint:protogetter // Presence is the meaning of an optional count.
		}
	}
	return out, nil
}

// ToProto returns the message of the page.
func (p FacetValuePage) ToProto() *signalspb.FacetValuePage {
	return &signalspb.FacetValuePage{Values: facetValuesToProto(p.Values), Next: p.Next}
}

// FacetValuePageFromProto returns the page that a message holds.
func FacetValuePageFromProto(m *signalspb.FacetValuePage) (FacetValuePage, error) {
	if m == nil {
		return lift(FacetValuePage{}, refuseNoMessage("page"))
	}
	values, err := facetValuesFromProto(m.GetValues(), MaxPageSize)
	if err != nil {
		return lift(FacetValuePage{}, err)
	}
	return FacetValuePage{Values: values, Next: m.GetNext()}, nil
}

// ToProto returns the message of the report. It holds the members that are set, and an event that holds a member
// that its kind does not name is sent as it is, for the host's Validate to refuse.
func (e SessionEvent) ToProto() *signalspb.SessionEvent {
	out := &signalspb.SessionEvent{
		Kind:     wireEnum[signalspb.SessionEventKind](e.Kind.Code()),
		SourceId: e.SourceID,
		Cause:    wireEnum[signalspb.EndCause](e.Cause.Code()),
		Message:  e.Message,
	}
	if !zeroSource(&e.Source) {
		out.Source = sourceInfoToProto(&e.Source)
	}
	if e.Summary != (Summary{}) {
		out.Summary = summaryToProto(&e.Summary)
	}
	if len(e.Retired.Subjects) > 0 || len(e.Retired.Sources) > 0 {
		out.Retired = &signalspb.Retirement{Subjects: e.Retired.Subjects, Sources: e.Retired.Sources}
	}
	return out
}

func summaryToProto(s *Summary) *signalspb.Summary {
	return &signalspb.Summary{
		Total: optionalToProto(s.Total), Selected: optionalToProto(s.Selected), Waiting: optionalToProto(s.Waiting),
		Pending: optionalToProto(s.Pending), Failed: optionalToProto(s.Failed), Streaming: int64(s.Streaming),
		FailureClass: s.FailureClass, Limit: int64(s.Limit), Ceiling: int64(s.Ceiling), Revision: s.Revision,
		CatalogStopped: s.CatalogStopped, Dropped: optionalToProto(s.Dropped),
	}
}

// SessionEventFromProto returns the report that a message holds. It is what a plugin sent, and the host validates it,
// which also refuses a member that the kind of the report does not name.
func SessionEventFromProto(m *signalspb.SessionEvent) (SessionEvent, error) {
	return lift(sessionEventFromProto(m))
}

func sessionEventFromProto(m *signalspb.SessionEvent) (SessionEvent, *Error) {
	if m == nil {
		return SessionEvent{}, refuseNoMessage("report")
	}
	retired := m.GetRetired()
	if len(retired.GetSubjects()) > MaxTableEntries || len(retired.GetSources()) > MaxTableEntries {
		return SessionEvent{}, refuseCount("entries to retire")
	}
	out := SessionEvent{
		Kind:     SessionEventKindFromCode(int(m.GetKind())),
		SourceID: m.GetSourceId(),
		Cause:    endCauseFromProto(m.GetCause()),
		Message:  m.GetMessage(),
	}
	if source := m.GetSource(); source != nil {
		var err *Error
		if out.Source, err = sourceInfoFromProto(source); err != nil {
			return SessionEvent{}, err
		}
	}
	if summary := m.GetSummary(); summary != nil {
		out.Summary = summaryFromProto(summary)
	}
	if retired != nil {
		out.Retired = Retirement{
			Subjects: nilIfNoNumbers(retired.GetSubjects()), Sources: nilIfNoNumbers(retired.GetSources()),
		}
	}
	return out, nil
}

// endCauseFromProto returns the cause of a number, and EndCauseUnknown for a number that no word has, so that a report
// that holds one where its kind names none is refused, as one that holds a cause beside a kind that ends nothing is.
func endCauseFromProto(code signalspb.EndCause) EndCause {
	cause := EndCauseFromCode(int(code))
	if cause == "" && code != signalspb.EndCause_END_CAUSE_UNSPECIFIED {
		return EndCauseUnknown
	}
	return cause
}

func nilIfNoNumbers(n []uint32) []uint32 {
	if len(n) == 0 {
		return nil
	}
	return n
}

func summaryFromProto(m *signalspb.Summary) Summary {
	// The counts are optional, and nil says that the plugin does not know it, which a getter would lose.
	//nolint:protogetter // Presence is the meaning of an optional count.
	return Summary{
		Total: optionalFromProto(m.Total), Selected: optionalFromProto(m.Selected), Waiting: optionalFromProto(m.Waiting),
		Pending: optionalFromProto(m.Pending), Failed: optionalFromProto(m.Failed), Streaming: intOf(m.GetStreaming()),
		FailureClass: m.GetFailureClass(), Limit: intOf(m.GetLimit()), Ceiling: intOf(m.GetCeiling()),
		Revision: m.GetRevision(), CatalogStopped: m.GetCatalogStopped(), Dropped: optionalFromProto(m.Dropped),
	}
}
