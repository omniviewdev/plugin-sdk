package signals

// The checks of the types of a live session. Each refuses with the rule that its Validate names, and a sentence of this
// package that holds no byte of what the caller sent.

func checkOpenRequest(r *OpenRequest) *Error {
	if err := checkConnection(r.Connection); err != nil {
		return err
	}
	if _, err := checkQuerySubject(r.Connection, &r.Origin); err != nil {
		return refuseFrame(err.Rule, "the origin of the session: "+err.Detail)
	}
	if err := checkQuerySignals(r.Signals); err != nil {
		return err
	}
	if err := checkSelection(&r.Selection); err != nil {
		return err
	}
	for _, instant := range [...]int64{r.Since, r.Tail} {
		if instant < 0 || !safeInt(instant) {
			return refuseFrame(RuleWindow,
				"the start or the tail of a session is negative or beyond the range that a window holds")
		}
	}
	return nil
}

func checkSelection(s *Selection) *Error {
	if len(s.Rules) > MaxSelectionRules {
		return refuseFrame(RuleRequest, "the selection has more rules than the cap allows")
	}
	for i := range s.Rules {
		if err := checkSourceRule(&s.Rules[i]); err != nil {
			return err
		}
	}
	if len(s.Include)+len(s.Exclude) > MaxSelectionRefs {
		return refuseFrame(RuleRequest, "the selection names more sources than the cap allows")
	}
	for _, refs := range [...][]string{s.Include, s.Exclude} {
		for _, id := range refs {
			if id == "" {
				return refuseFrame(RuleRequest, "the selection names a source by an empty id")
			}
			if err := refuseText(RuleRequest, "", "the id of a source of the selection", id, MaxSourceIDBytes); err != nil {
				return err
			}
		}
	}
	if s.Limit < 0 || s.Limit > MaxSourceLimitCeiling {
		return refuseFrame(RuleRequest, "the limit of the selection is negative or above the ceiling")
	}
	return nil
}

func checkSourceRule(r *SourceRule) *Error {
	if err := refuseText(RuleRequest, "", "the text of a rule", r.Text, MaxSelectionTextBytes); err != nil {
		return err
	}
	return checkFilters(r.Where)
}

// checkFilters checks the filters of a rule or of a request for a page of sources, by the rule RuleRequest.
func checkFilters(where []DimensionFilter) *Error {
	if len(where) > MaxRuleFilters {
		return refuseFrame(RuleRequest, "there are more filters than the cap allows")
	}
	for i := range where {
		f := &where[i]
		if f.Key == "" {
			return refuseFrame(RuleRequest, "a filter has no key")
		}
		if err := refuseText(RuleRequest, "", "the key of a filter", f.Key, MaxSourceLabelKeyBytes); err != nil {
			return err
		}
		if len(f.Values) > MaxFilterValues {
			return refuseFrame(RuleRequest, "a filter has more values than the cap allows")
		}
		for _, value := range f.Values {
			if err := refuseText(RuleRequest, "", "a value of a filter", value, MaxSourceLabelValueBytes); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkSelectionResult(r *SelectionResult) *Error {
	if r.Limit < 1 || r.Limit > MaxSourceLimitCeiling {
		return refuseFrame(RuleRows, "the limit that was applied is below one or above the ceiling")
	}
	return nil
}

func checkSourceInfo(s *SourceInfo) *Error {
	if s.ID == "" {
		return refuseFrame(RuleSourceEntry, "the id of the source is empty")
	}
	for _, text := range [...]struct {
		what, value string
		limit       int
	}{
		{"the id of the source", s.ID, MaxSourceIDBytes},
		{"the kind of the source", s.Kind, MaxSourceKindBytes},
		{"the label of the source", s.Label, MaxSourceLabelBytes},
		{"the failure code of the source", s.FailureCode, MaxNameBytes},
	} {
		if err := refuseText(RuleSourceEntry, "", text.what, text.value, text.limit); err != nil {
			return err
		}
	}
	if problem := labelsProblem(s.Labels, MaxSourceLabelKeyBytes, MaxSourceLabelValueBytes); problem != "" {
		return refuseFrame(RuleSourceEntry, problem)
	}
	if s.State.Code() == 0 {
		return refuseFrame(RuleEnum, "the state of the source is not a state")
	}
	if s.WaitingReason != "" && (s.WaitingReason.Code() == 0 || s.State != StateWaiting) {
		return refuseFrame(RuleEnum, "the waiting reason of the source is not a reason, or the source is not waiting")
	}
	for _, text := range [...]struct{ what, value string }{
		{"the failure message of the source", s.FailureMessage},
		{"the ended message of the source", s.EndedMessage},
	} {
		if err := refuseText(RuleMessage, "", text.what, text.value, MaxMessageBytes); err != nil {
			return err
		}
	}
	return nil
}

func checkSourcesRequest(r *SourcesRequest) *Error {
	if err := refuseText(RuleRequest, "", "the text of the request", r.Text, MaxSelectionTextBytes); err != nil {
		return err
	}
	if err := checkFilters(r.Where); err != nil {
		return err
	}
	// A list longer than the states there are repeats one, so the walk ends at the state that is one too many.
	var seen uint32
	for _, state := range r.States {
		code := state.Code()
		if code == 0 {
			return refuseFrame(RuleEnum, "a state of the request is not a state")
		}
		if seen&(1<<code) != 0 {
			return refuseFrame(RuleRequest, "a state of the request is repeated")
		}
		seen |= 1 << code
	}
	if err := refuseText(RuleCursor, "", "the cursor", r.Cursor, MaxPageCursorBytes); err != nil {
		return err
	}
	return checkPageLimit(r.Limit)
}

func checkPageLimit(limit int) *Error {
	if limit < 0 || limit > MaxPageSize {
		return refuseFrame(RuleRequest, "the size of the page is negative or above the largest page")
	}
	return nil
}

func checkSourcePage(p *SourcePage) *Error {
	if len(p.Sources) > MaxPageSize {
		return refuseFrame(RuleRows, "the page holds more sources than the largest page does")
	}
	for i := range p.Sources {
		if err := checkSourceInfo(&p.Sources[i]); err != nil {
			return refuse(err.Rule, TableSources, i, err.Detail)
		}
	}
	if err := refuseText(RuleCursor, "", "the cursor", p.Next, MaxPageCursorBytes); err != nil {
		return err
	}
	for _, count := range [...]*int{p.Total, p.Matching} {
		if count != nil && *count < 0 {
			return refuseFrame(RuleRows, "a count of the page is below zero")
		}
	}
	if len(p.Facets) > MaxFacets {
		return refuseFrame(RuleLabels, "the page has more facets than the cap allows")
	}
	for i := range p.Facets {
		if err := checkFacet(&p.Facets[i]); err != nil {
			return err
		}
	}
	return nil
}

func checkFacet(f *Facet) *Error {
	if f.Key == "" {
		return refuseFrame(RuleLabels, "the key of a facet is empty")
	}
	if err := refuseText(RuleLabels, "", "the key of a facet", f.Key, MaxSourceLabelKeyBytes); err != nil {
		return err
	}
	if len(f.Values) > MaxFacetValues {
		return refuseFrame(RuleLabels, "a facet has more values than the cap allows")
	}
	for i := range f.Values {
		if err := checkFacetValue(&f.Values[i]); err != nil {
			return err
		}
	}
	return nil
}

func checkFacetValue(v *FacetValue) *Error {
	if err := refuseText(RuleLabels, "", "the value of a facet", v.Value, MaxSourceLabelValueBytes); err != nil {
		return err
	}
	if v.Count != nil && *v.Count < 0 {
		return refuseFrame(RuleRows, "the count of a value of a facet is below zero")
	}
	return nil
}

func checkFacetValuesRequest(r *FacetValuesRequest) *Error {
	if r.Key == "" {
		return refuseFrame(RuleRequest, "the key of the request is empty")
	}
	if err := refuseText(RuleRequest, "", "the key of the request", r.Key, MaxSourceLabelKeyBytes); err != nil {
		return err
	}
	if err := refuseText(RuleRequest, "", "the text of the request", r.Text, MaxSelectionTextBytes); err != nil {
		return err
	}
	if err := refuseText(RuleCursor, "", "the cursor", r.Cursor, MaxPageCursorBytes); err != nil {
		return err
	}
	return checkPageLimit(r.Limit)
}

func checkFacetValuePage(p *FacetValuePage) *Error {
	if len(p.Values) > MaxPageSize {
		return refuseFrame(RuleRows, "the page holds more values than the largest page does")
	}
	for i := range p.Values {
		if err := checkFacetValue(&p.Values[i]); err != nil {
			return err
		}
	}
	return refuseText(RuleCursor, "", "the cursor", p.Next, MaxPageCursorBytes)
}

func checkSessionEvent(e *SessionEvent) *Error {
	switch e.Kind {
	case SessionSource:
		return checkSourceInfo(&e.Source)
	case SessionCaughtUp:
		if e.SourceID == "" {
			return refuseFrame(RuleSourceEntry, "the id of the source that caught up is empty")
		}
		return refuseText(RuleSourceEntry, "", "the id of the source that caught up", e.SourceID, MaxSourceIDBytes)
	case SessionSummary:
		return checkSummary(&e.Summary)
	case SessionReady:
		return nil
	case SessionEnded:
		if e.Cause.Code() == 0 {
			return refuseFrame(RuleEnum, "the cause of the end of the session is not a cause")
		}
		return refuseText(RuleMessage, "", "the message of the end of the session", e.Message, MaxMessageBytes)
	default:
		return refuseFrame(RuleEnum, "the kind of the event is not a kind of event of a session")
	}
}

func checkSummary(s *Summary) *Error {
	for _, count := range [...]*int{s.Total, s.Selected, s.Waiting, s.Pending, s.Failed} {
		if count != nil && *count < 0 {
			return refuseFrame(RuleRows, "a count of the summary is below zero")
		}
	}
	if s.Streaming < 0 {
		return refuseFrame(RuleRows, "the count of the sources that stream is below zero")
	}
	for _, limit := range [...]int{s.Limit, s.Ceiling} {
		if limit < 0 || limit > MaxSourceLimitCeiling {
			return refuseFrame(RuleRows, "the limit or the ceiling of the summary is negative or above its cap")
		}
	}
	return refuseText(RuleMessage, "", "the failure class of the summary", s.FailureClass, MaxNameBytes)
}
