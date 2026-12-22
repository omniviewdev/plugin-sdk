package signals_test

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// validOpen returns the opening of a session of one logs signal of one pod that Validate accepts.
func validOpen() signals.OpenRequest {
	return signals.OpenRequest{
		Connection: "prod",
		Origin:     subject(0),
		Signals:    []string{"pod.logs"},
		Selection:  signals.DefaultSelection(),
		Follow:     true,
	}
}

func openWith(change func(*signals.OpenRequest)) signals.OpenRequest {
	r := validOpen()
	change(&r)
	return r
}

func withSelection(change func(*signals.Selection)) func(*signals.OpenRequest) {
	return func(r *signals.OpenRequest) {
		r.Selection = signals.Selection{}
		change(&r.Selection)
	}
}

func idsOf(prefix string, count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = prefix + strconv.Itoa(i)
	}
	return out
}

func filtersOf(count int) []signals.DimensionFilter {
	out := make([]signals.DimensionFilter, count)
	for i := range out {
		out[i] = signals.DimensionFilter{Key: "k" + strconv.Itoa(i), Values: []string{"v"}}
	}
	return out
}

func valuesOf(count int) []string { return idsOf("v", count) }

func rulesOf(count int) []signals.SourceRule {
	out := make([]signals.SourceRule, count)
	for i := range out {
		out[i] = signals.SourceRule{Text: "t" + strconv.Itoa(i)}
	}
	return out
}

type openCase struct {
	name   string
	rule   signals.Rule
	change func(*signals.OpenRequest)
}

func openCases() []openCase {
	other := resource("api-1")
	other.Route.Connection = "stage"
	invalid := resource("api-1")
	invalid.Reference.Address.Type = ""
	return []openCase{
		{"no connection", signals.RuleRequest, func(r *signals.OpenRequest) { r.Connection = "" }},
		{"a connection that is not UTF-8", signals.RuleRequest, func(r *signals.OpenRequest) { r.Connection = "\xff" }},
		{"an origin of another connection", signals.RuleSubjectEntry, func(r *signals.OpenRequest) {
			r.Origin = signals.QuerySubject{PluginID: testPlugin, Subject: other}
		}},
		{"an origin that is not valid", signals.RuleSubjectEntry, func(r *signals.OpenRequest) {
			r.Origin = signals.QuerySubject{PluginID: testPlugin, Subject: invalid}
		}},
		{"an origin with no owner", signals.RuleSubjectEntry, func(r *signals.OpenRequest) { r.Origin.PluginID = "" }},
		{"no signal", signals.RuleRequest, func(r *signals.OpenRequest) { r.Signals = nil }},
		// Logs and events frames carry no signal id, so a session answers for exactly one signal.
		{"two signals", signals.RuleRequest, func(r *signals.OpenRequest) {
			r.Signals = []string{"pod.logs", "pod.events"}
		}},
		{"the same signal twice", signals.RuleRequest, func(r *signals.OpenRequest) {
			r.Signals = []string{"pod.logs", "pod.logs"}
		}},
		{"more signals than a query holds", signals.RuleRequest, func(r *signals.OpenRequest) {
			r.Signals = signalsOf(signals.MaxSignals + 1)
		}},
		{"a signal id that breaks the grammar", signals.RuleFieldName, func(r *signals.OpenRequest) {
			r.Signals = []string{"Pod.Logs"}
		}},
		{"a signal id that is not UTF-8", signals.RuleFieldName, func(r *signals.OpenRequest) {
			r.Signals = []string{"\xff"}
		}},
		{"a negative start", signals.RuleWindow, func(r *signals.OpenRequest) { r.Since = -1 }},
		{"a start beyond the safe integer", signals.RuleWindow, func(r *signals.OpenRequest) {
			r.Since = signals.MaxSafeInt + 1
		}},
		{"a negative tail", signals.RuleWindow, func(r *signals.OpenRequest) { r.Tail = -1 }},
		{"a tail beyond the safe integer", signals.RuleWindow, func(r *signals.OpenRequest) {
			r.Tail = signals.MaxSafeInt + 1
		}},
		{"a selection that breaks a cap", signals.RuleRequest, withSelection(func(s *signals.Selection) {
			s.Include = idsOf("s", signals.MaxSelectionRefs+1)
		})},
	}
}

func TestOpenRequestValidate(t *testing.T) {
	require.NoError(t, validOpen().Validate())
	for _, tc := range openCases() {
		t.Run(tc.name, func(t *testing.T) {
			err := openWith(tc.change).Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff", "a refusal holds no text that the caller sent")
		})
	}
}

func TestAnOpenRequestIsAcceptedFor(t *testing.T) {
	for name, change := range map[string]func(*signals.OpenRequest){
		"the connection alone as its origin": func(r *signals.OpenRequest) {
			r.Origin = signals.QuerySubject{PluginID: testPlugin, Subject: clusterWide()}
		},
		"a container of a pod as its origin": func(r *signals.OpenRequest) {
			r.Origin = signals.QuerySubject{PluginID: testPlugin, Subject: container("api-1", "app")}
		},
		"a start and a tail at the safe integer": func(r *signals.OpenRequest) {
			r.Since, r.Tail = signals.MaxSafeInt, signals.MaxSafeInt
		},
		"a session that selects nothing": func(r *signals.OpenRequest) { r.Selection = signals.Selection{} },
		"the previous instance, with no follow": func(r *signals.OpenRequest) {
			r.Previous, r.Follow = true, false
		},
		"one signal of dotted words": func(r *signals.OpenRequest) { r.Signals = []string{"pod.events.warning"} },
	} {
		require.NoError(t, openWith(change).Validate(), name)
	}
}

type selectionCase struct {
	name   string
	change func(*signals.Selection)
}

func selectionCases() []selectionCase {
	return []selectionCase{
		{"more rules than the cap", func(s *signals.Selection) { s.Rules = rulesOf(signals.MaxSelectionRules + 1) }},
		{"a rule text over the cap", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Text: strings.Repeat("t", signals.MaxSelectionTextBytes+1)}}
		}},
		{"a rule text that is not UTF-8", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Text: "\xff"}}
		}},
		{"more filters than the cap", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: filtersOf(signals.MaxRuleFilters + 1)}}
		}},
		{"a filter with no key", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Values: []string{"v"}}}}}
		}},
		{"a filter key that a window refuses", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Key: "__proto__", Values: []string{"v"}}}}}
		}},
		{"a filter key over the cap", func(s *signals.Selection) {
			key := strings.Repeat("k", signals.MaxSourceLabelKeyBytes+1)
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Key: key}}}}
		}},
		{"a filter key that is not UTF-8", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Key: "\xff"}}}}
		}},
		{"more filter values than the cap", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{
				{Key: "k", Values: valuesOf(signals.MaxFilterValues + 1)},
			}}}
		}},
		{"a filter value over the cap", func(s *signals.Selection) {
			value := strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Key: "k", Values: []string{value}}}}}
		}},
		{"a filter value that is not UTF-8", func(s *signals.Selection) {
			s.Rules = []signals.SourceRule{{Where: []signals.DimensionFilter{{Key: "k", Values: []string{"\xff"}}}}}
		}},
		{"more references than the cap, included", func(s *signals.Selection) {
			s.Include = idsOf("s", signals.MaxSelectionRefs+1)
		}},
		{"more references than the cap, in both lists", func(s *signals.Selection) {
			s.Include = idsOf("s", signals.MaxSelectionRefs)
			s.Exclude = []string{"x"}
		}},
		{"an empty reference", func(s *signals.Selection) { s.Include = []string{""} }},
		{"an excluded reference that is empty", func(s *signals.Selection) { s.Exclude = []string{""} }},
		{"a reference over the cap", func(s *signals.Selection) {
			s.Include = []string{strings.Repeat("s", signals.MaxSourceIDBytes+1)}
		}},
		{"a reference that is not UTF-8", func(s *signals.Selection) { s.Exclude = []string{"\xff"} }},
		{"a negative limit", func(s *signals.Selection) { s.Limit = -1 }},
		{"a limit over the ceiling", func(s *signals.Selection) { s.Limit = signals.MaxSourceLimitCeiling + 1 }},
	}
}

func TestSelectionValidate(t *testing.T) {
	require.NoError(t, signals.Selection{}.Validate(), "the selection that selects nothing")
	require.NoError(t, signals.DefaultSelection().Validate())
	for _, tc := range selectionCases() {
		t.Run(tc.name, func(t *testing.T) {
			var s signals.Selection
			tc.change(&s)
			err := s.Validate()
			requireRule(t, err, signals.RuleRequest)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

func TestTheDefaultSelectionIsTheDefaultRuleAlone(t *testing.T) {
	want := signals.Selection{Rules: []signals.SourceRule{{DefaultsOnly: true}}}
	require.Equal(t, want, signals.DefaultSelection())
}

func TestSelectionValidatesWhatLogsV2Selects(t *testing.T) {
	s := signals.Selection{
		Rules: []signals.SourceRule{
			{DefaultsOnly: true, Text: "api", Where: []signals.DimensionFilter{
				{Key: "namespace", Values: []string{"default", "kube-system"}},
				{Key: "container", Values: []string{"sidecar"}, Not: true},
				{Key: "node"},
			}},
			{},
		},
		Include: []string{"pod-1/app"},
		Exclude: []string{"pod-2/app"},
		Limit:   signals.MaxSourceLimitCeiling,
	}
	require.NoError(t, s.Validate())
}

func TestSelectionResultValidate(t *testing.T) {
	require.NoError(t, signals.SelectionResult{Revision: 1, Limit: 1}.Validate())
	require.NoError(t, signals.SelectionResult{Revision: 9, Limit: signals.MaxSourceLimitCeiling}.Validate())
	requireRule(t, signals.SelectionResult{Revision: 1, Limit: 0}.Validate(), signals.RuleRows)
	requireRule(t, signals.SelectionResult{Revision: 1, Limit: -1}.Validate(), signals.RuleRows)
	requireRule(t, signals.SelectionResult{Revision: 1, Limit: signals.MaxSourceLimitCeiling + 1}.Validate(),
		signals.RuleRows)
}

func validSourcesRequest() signals.SourcesRequest {
	return signals.SourcesRequest{
		Text:   "api",
		Where:  []signals.DimensionFilter{{Key: "namespace", Values: []string{"default"}}},
		States: []signals.SourceState{signals.StateStreaming, signals.StateWaiting},
		Cursor: "page-2",
		Limit:  signals.MaxPageSize,
	}
}

type sourcesCase struct {
	name   string
	rule   signals.Rule
	change func(*signals.SourcesRequest)
}

func sourcesCases() []sourcesCase {
	return []sourcesCase{
		{"a text over the cap", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.Text = strings.Repeat("t", signals.MaxSelectionTextBytes+1)
		}},
		{"a text that is not UTF-8", signals.RuleRequest, func(r *signals.SourcesRequest) { r.Text = "\xff" }},
		{"more filters than the cap", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.Where = filtersOf(signals.MaxRuleFilters + 1)
		}},
		{"a filter with no key", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.Where = []signals.DimensionFilter{{}}
		}},
		{"a filter key that a window refuses", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.Where = []signals.DimensionFilter{{Key: "constructor"}}
		}},
		{"a state that is no word", signals.RuleEnum, func(r *signals.SourcesRequest) {
			r.States = []signals.SourceState{"sleeping"}
		}},
		{"a state that is repeated", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.States = []signals.SourceState{signals.StateFailed, signals.StateFailed}
		}},
		{"a cursor that is not UTF-8", signals.RuleCursor, func(r *signals.SourcesRequest) { r.Cursor = "\xff" }},
		{"a cursor over the cap", signals.RuleCursor, func(r *signals.SourcesRequest) {
			r.Cursor = strings.Repeat("c", signals.MaxPageCursorBytes+1)
		}},
		{"a negative limit", signals.RuleRequest, func(r *signals.SourcesRequest) { r.Limit = -1 }},
		{"a limit over the largest page", signals.RuleRequest, func(r *signals.SourcesRequest) {
			r.Limit = signals.MaxPageSize + 1
		}},
	}
}

func TestSourcesRequestValidate(t *testing.T) {
	require.NoError(t, validSourcesRequest().Validate())
	require.NoError(t, signals.SourcesRequest{}.Validate(), "the first page, of every state but removed")
	every := signals.SourcesRequest{States: signals.SourceStates()}
	require.NoError(t, every.Validate(), "every state, once")
	for _, tc := range sourcesCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := validSourcesRequest()
			tc.change(&r)
			err := r.Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

func validFacetValuesRequest() signals.FacetValuesRequest {
	return signals.FacetValuesRequest{Key: "namespace", Text: "kube", Cursor: "next", Limit: signals.MaxPageSize}
}

func TestFacetValuesRequestValidate(t *testing.T) {
	require.NoError(t, validFacetValuesRequest().Validate())
	require.NoError(t, signals.FacetValuesRequest{Key: "namespace"}.Validate())
	for _, tc := range []struct {
		name   string
		rule   signals.Rule
		change func(*signals.FacetValuesRequest)
	}{
		{"no key", signals.RuleRequest, func(r *signals.FacetValuesRequest) { r.Key = "" }},
		{"a key over the cap", signals.RuleRequest, func(r *signals.FacetValuesRequest) {
			r.Key = strings.Repeat("k", signals.MaxSourceLabelKeyBytes+1)
		}},
		{"a key that is not UTF-8", signals.RuleRequest, func(r *signals.FacetValuesRequest) { r.Key = "\xff" }},
		{"a key that a window refuses", signals.RuleRequest, func(r *signals.FacetValuesRequest) { r.Key = "prototype" }},
		{"a text over the cap", signals.RuleRequest, func(r *signals.FacetValuesRequest) {
			r.Text = strings.Repeat("t", signals.MaxSelectionTextBytes+1)
		}},
		{"a text that is not UTF-8", signals.RuleRequest, func(r *signals.FacetValuesRequest) { r.Text = "\xff" }},
		{"a cursor that is not UTF-8", signals.RuleCursor, func(r *signals.FacetValuesRequest) { r.Cursor = "\xff" }},
		{"a cursor over the cap", signals.RuleCursor, func(r *signals.FacetValuesRequest) {
			r.Cursor = strings.Repeat("c", signals.MaxPageCursorBytes+1)
		}},
		{"a negative limit", signals.RuleRequest, func(r *signals.FacetValuesRequest) { r.Limit = -1 }},
		{"a limit over the largest page", signals.RuleRequest, func(r *signals.FacetValuesRequest) {
			r.Limit = signals.MaxPageSize + 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validFacetValuesRequest()
			tc.change(&r)
			err := r.Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

func validSourceInfo() signals.SourceInfo {
	return signals.SourceInfo{
		ID:      "pod-1/app",
		Kind:    "container",
		Label:   "pod-1 / app",
		Labels:  []signals.Label{{Key: "namespace", Value: "default"}},
		Default: true,
		State:   signals.StateStreaming,
	}
}

type sourceInfoCase struct {
	name   string
	rule   signals.Rule
	change func(*signals.SourceInfo)
}

func sourceInfoCases() []sourceInfoCase {
	return []sourceInfoCase{
		{"no id", signals.RuleSourceEntry, func(s *signals.SourceInfo) { s.ID = "" }},
		{"an id over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.ID = strings.Repeat("s", signals.MaxSourceIDBytes+1)
		}},
		{"an id that is not UTF-8", signals.RuleSourceEntry, func(s *signals.SourceInfo) { s.ID = "\xff" }},
		{"a kind over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Kind = strings.Repeat("k", signals.MaxSourceKindBytes+1)
		}},
		{"a label over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Label = strings.Repeat("l", signals.MaxSourceLabelBytes+1)
		}},
		{"a label that is not UTF-8", signals.RuleSourceEntry, func(s *signals.SourceInfo) { s.Label = "\xff" }},
		{"more labels than the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Labels = labelSet(signals.MaxLabels+1, 4, 4)
		}},
		{"a label key over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Labels = labelSet(1, signals.MaxSourceLabelKeyBytes+1, 4)
		}},
		{"a label value over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Labels = labelSet(1, 4, signals.MaxSourceLabelValueBytes+1)
		}},
		{"a label key that is repeated", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.Labels = []signals.Label{{Key: "a", Value: "1"}, {Key: "a", Value: "2"}}
		}},
		{"a state that is no word", signals.RuleEnum, func(s *signals.SourceInfo) { s.State = "asleep" }},
		{"no state", signals.RuleEnum, func(s *signals.SourceInfo) { s.State = "" }},
		{"a waiting reason that is no word", signals.RuleEnum, func(s *signals.SourceInfo) {
			s.State, s.WaitingReason = signals.StateWaiting, "bored"
		}},
		{"a waiting reason on a source that is not waiting", signals.RuleEnum, func(s *signals.SourceInfo) {
			s.WaitingReason = signals.WaitingLimit
		}},
		{"a waiting reason of a code that no word has", signals.RuleEnum, func(s *signals.SourceInfo) {
			s.State, s.WaitingReason = signals.StateWaiting, signals.WaitingReasonFromCode(99)
		}},
		{"a failure code over the cap", signals.RuleSourceEntry, func(s *signals.SourceInfo) {
			s.State, s.FailureCode = signals.StateFailed, strings.Repeat("c", signals.MaxNameBytes+1)
		}},
		{"a failure message over the cap", signals.RuleMessage, func(s *signals.SourceInfo) {
			s.State, s.FailureMessage = signals.StateFailed, strings.Repeat("m", signals.MaxMessageBytes+1)
		}},
		{"an ended message that is not UTF-8", signals.RuleMessage, func(s *signals.SourceInfo) {
			s.State, s.EndedMessage = signals.StateEnded, "\xff"
		}},
	}
}

func TestSourceInfoValidate(t *testing.T) {
	require.NoError(t, validSourceInfo().Validate())
	for _, state := range signals.SourceStates() {
		s := validSourceInfo()
		s.State = state
		if state == signals.StateWaiting {
			s.WaitingReason = signals.WaitingBreaker
		}
		require.NoError(t, s.Validate(), "a source that is %s", state)
	}
	waitingForNoReason := validSourceInfo()
	waitingForNoReason.State = signals.StateWaiting
	require.NoError(t, waitingForNoReason.Validate(), "a waiting source that the plugin gave no reason")
	for _, tc := range sourceInfoCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := validSourceInfo()
			tc.change(&s)
			err := s.Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

func validSourcePage() signals.SourcePage {
	return signals.SourcePage{
		Sources:  []signals.SourceInfo{validSourceInfo(), validSourceInfo()},
		Next:     "cursor",
		Total:    new(120),
		Matching: new(2),
		Facets: []signals.Facet{{
			Key:    "namespace",
			Values: []signals.FacetValue{{Value: "default", Count: new(2)}, {Value: "kube-system"}},
			More:   true,
		}},
	}
}

func TestSourcePageValidate(t *testing.T) {
	require.NoError(t, validSourcePage().Validate())
	require.NoError(t, signals.SourcePage{}.Validate(), "an empty last page")
	for _, tc := range []struct {
		name   string
		rule   signals.Rule
		field  string
		row    int
		change func(*signals.SourcePage)
	}{
		{"more sources than a page holds", signals.RuleRows, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Sources = make([]signals.SourceInfo, signals.MaxPageSize+1)
			for i := range p.Sources {
				p.Sources[i] = validSourceInfo()
			}
		}},
		{"a source that breaks a rule", signals.RuleSourceEntry, signals.TableSources, 1, func(p *signals.SourcePage) {
			p.Sources[1].ID = ""
		}},
		{"a source in no state", signals.RuleEnum, signals.TableSources, 0, func(p *signals.SourcePage) {
			p.Sources[0].State = ""
		}},
		{"a cursor over the cap", signals.RuleCursor, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Next = strings.Repeat("c", signals.MaxPageCursorBytes+1)
		}},
		{"a negative total", signals.RuleRows, "", signals.NoRow, func(p *signals.SourcePage) { p.Total = new(-1) }},
		{"a negative match count", signals.RuleRows, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Matching = new(-1)
		}},
		{"more facets than the cap", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets = make([]signals.Facet, signals.MaxFacets+1)
			for i := range p.Facets {
				p.Facets[i] = signals.Facet{Key: "k" + strconv.Itoa(i)}
			}
		}},
		{"a facet with no key", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) { p.Facets[0].Key = "" }},
		{"a facet key that a window refuses", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets[0].Key = "__proto__"
		}},
		{"a facet key over the cap", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets[0].Key = strings.Repeat("k", signals.MaxSourceLabelKeyBytes+1)
		}},
		{"more facet values than the cap", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets[0].Values = make([]signals.FacetValue, signals.MaxFacetValues+1)
		}},
		{"a facet value over the cap", signals.RuleLabels, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets[0].Values[0].Value = strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)
		}},
		{"a facet count below zero", signals.RuleRows, "", signals.NoRow, func(p *signals.SourcePage) {
			p.Facets[0].Values[0].Count = new(-1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := validSourcePage()
			tc.change(&p)
			err := p.Validate()
			refusal := requireRefusal(t, err, tc.rule)
			require.Equal(t, tc.field, refusal.Field)
			require.Equal(t, tc.row, refusal.Row)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

func TestFacetValuePageValidate(t *testing.T) {
	page := signals.FacetValuePage{
		Values: []signals.FacetValue{{Value: "default", Count: new(3)}, {Value: ""}},
		Next:   "default",
	}
	require.NoError(t, page.Validate())
	require.NoError(t, signals.FacetValuePage{}.Validate())

	long := page
	long.Values = make([]signals.FacetValue, signals.MaxPageSize+1)
	requireRule(t, long.Validate(), signals.RuleRows)
	value := page
	value.Values = []signals.FacetValue{{Value: strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)}}
	requireRule(t, value.Validate(), signals.RuleLabels)
	count := page
	count.Values = []signals.FacetValue{{Value: "a", Count: new(-1)}}
	requireRule(t, count.Validate(), signals.RuleRows)
	cursor := page
	cursor.Next = "\xff"
	requireRule(t, cursor.Validate(), signals.RuleCursor)
}

func TestSessionEventValidate(t *testing.T) {
	summary := signals.Summary{
		Total: new(10), Selected: new(4), Streaming: 3, FailureClass: "unavailable",
		Limit: signals.DefaultSourceLimit, Ceiling: signals.SourceLimitCeiling, Revision: 2,
	}
	for name, event := range map[string]signals.SessionEvent{
		"a source that changed state": {Kind: signals.SessionSource, Source: validSourceInfo()},
		"a source that caught up":     {Kind: signals.SessionCaughtUp, SourceID: "pod-1/app"},
		"the counts":                  {Kind: signals.SessionSummary, Summary: summary},
		"a session that is ready":     {Kind: signals.SessionReady},
		"a session that ended": {
			Kind: signals.SessionEnded, Cause: signals.EndFailed, Message: "the connection was retired",
		},
		"a session that ended with no words": {Kind: signals.SessionEnded, Cause: signals.EndClosed},
		"entries that are retired": {Kind: signals.SessionRetired, Retired: signals.Retirement{
			Subjects: make([]uint32, signals.MaxTableEntries), Sources: make([]uint32, signals.MaxTableEntries),
		}},
		"a retirement of nothing": {Kind: signals.SessionRetired},
	} {
		require.NoError(t, event.Validate(), name)
	}
	for name, tc := range map[string]struct {
		rule  signals.Rule
		event signals.SessionEvent
	}{
		"no kind":                {signals.RuleEnum, signals.SessionEvent{}},
		"a kind that is no word": {signals.RuleEnum, signals.SessionEvent{Kind: "tick"}},
		"a source that breaks a rule": {signals.RuleSourceEntry, signals.SessionEvent{
			Kind: signals.SessionSource, Source: func() signals.SourceInfo { s := validSourceInfo(); s.ID = ""; return s }(),
		}},
		"a caught-up report that names no source": {
			signals.RuleSourceEntry, signals.SessionEvent{Kind: signals.SessionCaughtUp},
		},
		"a caught-up id over the cap": {signals.RuleSourceEntry, signals.SessionEvent{
			Kind: signals.SessionCaughtUp, SourceID: strings.Repeat("s", signals.MaxSourceIDBytes+1),
		}},
		"a count below zero": {signals.RuleRows, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{Failed: new(-1)},
		}},
		"a dropped count below zero": {signals.RuleRows, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{Dropped: new(-1)},
		}},
		"a dropped count over the cap on sources": {signals.RuleRows, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{Dropped: new(signals.MaxSourceCount + 1)},
		}},
		"a streaming count below zero": {signals.RuleRows, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{Streaming: -1},
		}},
		"a limit over the ceiling": {signals.RuleRows, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{Limit: signals.MaxSourceLimitCeiling + 1},
		}},
		"a failure class over the cap": {signals.RuleMessage, signals.SessionEvent{
			Kind: signals.SessionSummary, Summary: signals.Summary{FailureClass: strings.Repeat("c", signals.MaxNameBytes+1)},
		}},
		"a retirement of more subjects than a table frame holds": {signals.RuleTableSize, signals.SessionEvent{
			Kind: signals.SessionRetired, Retired: signals.Retirement{Subjects: make([]uint32, signals.MaxTableEntries+1)},
		}},
		"a retirement of more sources than a table frame holds": {signals.RuleTableSize, signals.SessionEvent{
			Kind: signals.SessionRetired, Retired: signals.Retirement{Sources: make([]uint32, signals.MaxTableEntries+1)},
		}},
		// A member that its kind does not name is a mistake of the provider, and is not read.
		"a ready report that holds a source": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionReady, Source: validSourceInfo(),
		}},
		"a source report that holds an end message": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionSource, Source: validSourceInfo(), Message: "gone",
		}},
		"a source report that holds a caught-up id": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionSource, Source: validSourceInfo(), SourceID: "pod-1/app",
		}},
		"a caught-up report that holds a summary": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionCaughtUp, SourceID: "pod-1/app", Summary: signals.Summary{Streaming: 1},
		}},
		"a summary that holds a cause": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionSummary, Cause: signals.EndFailed,
		}},
		"an end that holds a summary": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionEnded, Cause: signals.EndClosed, Summary: signals.Summary{Limit: 1},
		}},
		"an end that holds a retirement": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionEnded, Cause: signals.EndClosed, Retired: signals.Retirement{Sources: []uint32{1}},
		}},
		"a retirement that holds a source": {signals.RuleEnum, signals.SessionEvent{
			Kind: signals.SessionRetired, Source: validSourceInfo(),
		}},
		"an end of no cause": {signals.RuleEnum, signals.SessionEvent{Kind: signals.SessionEnded}},
		"an end of a cause that is no word": {
			signals.RuleEnum, signals.SessionEvent{Kind: signals.SessionEnded, Cause: "boredom"},
		},
		"an end message over the cap": {signals.RuleMessage, signals.SessionEvent{
			Kind: signals.SessionEnded, Cause: signals.EndFailed, Message: strings.Repeat("m", signals.MaxMessageBytes+1),
		}},
		"an end message that is not UTF-8": {signals.RuleMessage, signals.SessionEvent{
			Kind: signals.SessionEnded, Cause: signals.EndFailed, Message: "\xff",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.event.Validate()
			requireRule(t, err, tc.rule)
			require.NotContains(t, err.Error(), "\xff")
		})
	}
}

// The words of the stream vocabularies are the words of logs v2's enums in their order, so a code of one is the code of
// the other, and a list only grows at its end.
func TestTheStreamVocabulariesKeepTheirCodes(t *testing.T) {
	states := []string{
		"available", "waiting", "pending", "connecting", "streaming", "reconnecting", "ended", "failed", "removed",
	}
	for i, word := range states {
		require.Equal(t, i+1, signals.SourceState(word).Code(), word)
		require.Equal(t, signals.SourceState(word), signals.SourceStateFromCode(i+1))
	}
	require.Zero(t, signals.SourceState("").Code())
	require.Empty(t, signals.SourceStateFromCode(0))
	require.Empty(t, signals.SourceStateFromCode(len(states)+1))
	require.Len(t, signals.SourceStates(), len(states))

	require.Equal(t, 1, signals.WaitingLimit.Code())
	require.Equal(t, 2, signals.WaitingBreaker.Code())
	require.Zero(t, signals.WaitingReason("").Code(), "no reason has no code")
	require.Empty(t, signals.WaitingReasonFromCode(0), "code 0 is no reason")
	require.Equal(t, signals.WaitingReasonUnknown, signals.WaitingReasonFromCode(3), "a code that no word has")
	require.Zero(t, signals.WaitingReasonUnknown.Code(), "and the mark of it is no word")

	kinds := []string{"source", "caughtUp", "summary", "ready", "ended", "retired"}
	for i, word := range kinds {
		require.Equal(t, i+1, signals.SessionEventKind(word).Code(), word)
		require.Equal(t, signals.SessionEventKind(word), signals.SessionEventKindFromCode(i+1))
	}
	causes := []string{"closed", "completed", "pluginStopped", "connectionLost", "failed"}
	for i, word := range causes {
		require.Equal(t, i+1, signals.EndCause(word).Code(), word)
		require.Equal(t, signals.EndCause(word), signals.EndCauseFromCode(i+1))
	}
	require.Empty(t, signals.EndCauseFromCode(99))

	// A caller may keep and change what a list function returns.
	list := signals.SourceStates()
	list[0] = ""
	require.Equal(t, signals.StateAvailable, signals.SourceStates()[0])
}

// A provider that has only Query is complete, so the optional halves are interfaces of their own and the two calls of
// Provider are all that it has.
func TestProviderKeepsItsTwoCallsAndTheStreamIsAnOptionalHalf(t *testing.T) {
	require.Equal(t, 2, reflect.TypeFor[signals.Provider]().NumMethod(), "Describe and Query")
	require.Equal(t, 1, reflect.TypeFor[signals.Streamer]().NumMethod(), "Open")
	require.Equal(t, 4, reflect.TypeFor[signals.Session]().NumMethod(), "Update, two lists and Close")
	require.Equal(t, 3, reflect.TypeFor[signals.Sink]().NumMethod(), "Next, Send and Report: never an ack")
	for _, name := range []string{"Ack", "Acknowledge"} {
		_, onSession := reflect.TypeFor[signals.Session]().MethodByName(name)
		_, onSink := reflect.TypeFor[signals.Sink]().MethodByName(name)
		require.False(t, onSession || onSink, "a provider never sees an ack")
	}
}

func TestEverySessionCallReturnsOneErrorOnceTheSessionHasEnded(t *testing.T) {
	require.Error(t, signals.ErrSessionEnded)
	wrapped := fmt.Errorf("send: %w", signals.ErrSessionEnded)
	require.ErrorIs(t, wrapped, signals.ErrSessionEnded)
	require.NotErrorIs(t, signals.ErrSessionEnded, context.Canceled, "the end of a session is not a context's")
	require.True(t, strings.HasPrefix(signals.ErrSessionEnded.Error(), "signals: "))
}

func TestSelectionSizeCountsEveryText(t *testing.T) {
	require.Zero(t, signals.Selection{}.Size())
	require.Zero(t, signals.DefaultSelection().Size())
	s := signals.Selection{
		Rules: []signals.SourceRule{{
			Text: "abc", Where: []signals.DimensionFilter{{Key: "kk", Values: []string{"v", "vv"}}},
		}},
		Include: []string{"i1", "i22"},
		Exclude: []string{"x"},
		Limit:   500,
	}
	require.Equal(t, len("abc")+len("kk")+len("v")+len("vv")+len("i1")+len("i22")+len("x"), s.Size())
}

// Update with a limit of zero keeps the limit that the session has, and only Open takes zero for the default. A limit
// is never above the session's ceiling.
func TestAppliedLimit(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		limit, current, ceiling, want int
	}{
		{"an update that says nothing keeps the limit", 0, 37, 100, 37},
		{"an open that says nothing takes the default", 0, signals.DefaultSourceLimit, 100, signals.DefaultSourceLimit},
		{"a limit is taken", 5, 37, 100, 5},
		{"a limit over the ceiling is clamped", 500, 37, 100, 100},
		{"a limit at the ceiling", 100, 20, 100, 100},
		{"a kept limit over a lowered ceiling is clamped", 0, 150, 100, 100},
		{"a ceiling of a resource that declares one", 900, 20, signals.MaxSourceLimitCeiling, 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := signals.Selection{Limit: tc.limit}
			require.Equal(t, tc.want, s.AppliedLimit(tc.current, tc.ceiling))
		})
	}
}

// Every count that a report or a page gives is held at its cap, and one past it is refused.
func TestEveryCountIsBounded(t *testing.T) {
	summaryWith := func(change func(*signals.Summary)) error {
		var s signals.Summary
		change(&s)
		return signals.SessionEvent{Kind: signals.SessionSummary, Summary: s}.Validate()
	}
	for name, count := range map[string]func(int) error{
		"the total":    func(n int) error { return summaryWith(func(s *signals.Summary) { s.Total = &n }) },
		"the selected": func(n int) error { return summaryWith(func(s *signals.Summary) { s.Selected = &n }) },
		"the waiting":  func(n int) error { return summaryWith(func(s *signals.Summary) { s.Waiting = &n }) },
		"the pending":  func(n int) error { return summaryWith(func(s *signals.Summary) { s.Pending = &n }) },
		"the failed":   func(n int) error { return summaryWith(func(s *signals.Summary) { s.Failed = &n }) },
		"the total of a page": func(n int) error {
			p := validSourcePage()
			p.Total = &n
			return p.Validate()
		},
		"the matches of a page": func(n int) error {
			p := validSourcePage()
			p.Matching = &n
			return p.Validate()
		},
		"the count of a value of a facet of a page": func(n int) error {
			p := validSourcePage()
			p.Facets[0].Values[0].Count = &n
			return p.Validate()
		},
		"the count of a value of a page of values": func(n int) error {
			return signals.FacetValuePage{Values: []signals.FacetValue{{Value: "v", Count: &n}}}.Validate()
		},
	} {
		require.NoError(t, count(signals.MaxSourceCount), name+" at the cap")
		requireRule(t, count(signals.MaxSourceCount+1), signals.RuleRows)
		requireRule(t, count(math.MaxInt), signals.RuleRows)
	}
	streaming := func(n int) error { return summaryWith(func(s *signals.Summary) { s.Streaming = n }) }
	require.NoError(t, streaming(signals.MaxSourceLimitCeiling), "the sources that stream, at the ceiling")
	requireRule(t, streaming(signals.MaxSourceLimitCeiling+1), signals.RuleRows)
	requireRule(t, streaming(math.MaxInt), signals.RuleRows)
}

func TestOnlyTheStatesThatHoldASlotHoldOne(t *testing.T) {
	for _, state := range signals.SourceStates() {
		holding := state == signals.StateConnecting || state == signals.StateStreaming ||
			state == signals.StateReconnecting
		require.Equal(t, holding, state.HoldsSlot(), state)
	}
}

// streamCap is a cap of stream_limits.go that a value holds exactly: a value that is valid at it and a value that
// breaks that cap and no other one past it.
type streamCap struct {
	constant string
	rule     signals.Rule
	atCap    func(testing.TB) error
	overCap  func(testing.TB) error
}

func ofOpen(change func(*signals.OpenRequest)) func(testing.TB) error {
	return func(testing.TB) error { return openWith(change).Validate() }
}

func ofSources(change func(*signals.SourcesRequest)) func(testing.TB) error {
	return func(testing.TB) error {
		r := validSourcesRequest()
		change(&r)
		return r.Validate()
	}
}

func ofSourcePage(change func(*signals.SourcePage)) func(testing.TB) error {
	return func(testing.TB) error {
		p := validSourcePage()
		change(&p)
		return p.Validate()
	}
}

func ofSourceInfo(change func(*signals.SourceInfo)) func(testing.TB) error {
	return func(testing.TB) error {
		s := validSourceInfo()
		change(&s)
		return s.Validate()
	}
}

func ofRule(change func(*signals.SourceRule)) func(testing.TB) error {
	return ofOpen(withSelection(func(s *signals.Selection) {
		var rule signals.SourceRule
		change(&rule)
		s.Rules = []signals.SourceRule{rule}
	}))
}

// streamCapCases are the rows of the cap table of stream_limits.go.
func streamCapCases() []streamCap {
	filter := func(change func(*signals.DimensionFilter)) func(testing.TB) error {
		return ofRule(func(r *signals.SourceRule) {
			f := signals.DimensionFilter{Key: "k", Values: []string{"v"}}
			change(&f)
			r.Where = []signals.DimensionFilter{f}
		})
	}
	return []streamCap{
		{"MaxSelectionRefs", signals.RuleRequest,
			ofOpen(withSelection(func(s *signals.Selection) {
				s.Include, s.Exclude = idsOf("i", signals.MaxSelectionRefs-1), []string{"x"}
			})),
			ofOpen(withSelection(func(s *signals.Selection) {
				s.Include, s.Exclude = idsOf("i", signals.MaxSelectionRefs), []string{"x"}
			}))},
		{"MaxSelectionBytes", signals.RuleRequest,
			ofOpen(withSelection(func(s *signals.Selection) { s.Include = refsOfBytes(signals.MaxSelectionBytes) })),
			ofOpen(withSelection(func(s *signals.Selection) {
				s.Include = append(refsOfBytes(signals.MaxSelectionBytes), "x")
			}))},
		{"MaxSourceCount", signals.RuleRows,
			ofSourcePage(func(p *signals.SourcePage) { p.Total = new(signals.MaxSourceCount) }),
			ofSourcePage(func(p *signals.SourcePage) { p.Total = new(signals.MaxSourceCount + 1) })},
		{"MaxSessionTableEntries", signals.RuleTableSize,
			func(t testing.TB) error { return fillEntries(t, 0) },
			func(t testing.TB) error { return fillEntries(t, 1) }},
		{"MaxSessionTableBytes", signals.RuleTableSize,
			func(t testing.TB) error { return fillBytes(t, 0) },
			func(t testing.TB) error { return fillBytes(t, 1) }},
		{"MaxSelectionRules", signals.RuleRequest,
			ofOpen(withSelection(func(s *signals.Selection) { s.Rules = rulesOf(signals.MaxSelectionRules) })),
			ofOpen(withSelection(func(s *signals.Selection) { s.Rules = rulesOf(signals.MaxSelectionRules + 1) }))},
		{"MaxRuleFilters", signals.RuleRequest,
			ofRule(func(r *signals.SourceRule) { r.Where = filtersOf(signals.MaxRuleFilters) }),
			ofRule(func(r *signals.SourceRule) { r.Where = filtersOf(signals.MaxRuleFilters + 1) })},
		{"MaxFilterValues", signals.RuleRequest,
			filter(func(f *signals.DimensionFilter) { f.Values = valuesOf(signals.MaxFilterValues) }),
			filter(func(f *signals.DimensionFilter) { f.Values = valuesOf(signals.MaxFilterValues + 1) })},
		{"MaxSelectionTextBytes", signals.RuleRequest,
			ofRule(func(r *signals.SourceRule) { r.Text = strings.Repeat("t", signals.MaxSelectionTextBytes) }),
			ofRule(func(r *signals.SourceRule) { r.Text = strings.Repeat("t", signals.MaxSelectionTextBytes+1) })},
		{"MaxSourceLimitCeiling", signals.RuleRequest,
			ofOpen(withSelection(func(s *signals.Selection) { s.Limit = signals.MaxSourceLimitCeiling })),
			ofOpen(withSelection(func(s *signals.Selection) { s.Limit = signals.MaxSourceLimitCeiling + 1 }))},
		{"MaxSourceKindBytes", signals.RuleSourceEntry,
			ofSourceInfo(func(s *signals.SourceInfo) { s.Kind = strings.Repeat("k", signals.MaxSourceKindBytes) }),
			ofSourceInfo(func(s *signals.SourceInfo) { s.Kind = strings.Repeat("k", signals.MaxSourceKindBytes+1) })},
		{"MaxSourceLabelBytes", signals.RuleSourceEntry,
			ofSourceInfo(func(s *signals.SourceInfo) { s.Label = strings.Repeat("l", signals.MaxSourceLabelBytes) }),
			ofSourceInfo(func(s *signals.SourceInfo) { s.Label = strings.Repeat("l", signals.MaxSourceLabelBytes+1) })},
		{"MaxPageSize", signals.RuleRows,
			ofSourcePage(func(p *signals.SourcePage) { p.Sources = sourcesOf(signals.MaxPageSize) }),
			ofSourcePage(func(p *signals.SourcePage) { p.Sources = sourcesOf(signals.MaxPageSize + 1) })},
		{"MaxFacetValues", signals.RuleLabels,
			ofSourcePage(func(p *signals.SourcePage) {
				p.Facets[0].Values = make([]signals.FacetValue, signals.MaxFacetValues)
			}),
			ofSourcePage(func(p *signals.SourcePage) {
				p.Facets[0].Values = make([]signals.FacetValue, signals.MaxFacetValues+1)
			})},
		{"MaxFacets", signals.RuleLabels,
			ofSourcePage(func(p *signals.SourcePage) { p.Facets = facetsOf(signals.MaxFacets) }),
			ofSourcePage(func(p *signals.SourcePage) { p.Facets = facetsOf(signals.MaxFacets + 1) })},
		{"MaxPageCursorBytes", signals.RuleCursor,
			ofSources(func(r *signals.SourcesRequest) { r.Cursor = strings.Repeat("c", signals.MaxPageCursorBytes) }),
			ofSources(func(r *signals.SourcesRequest) { r.Cursor = strings.Repeat("c", signals.MaxPageCursorBytes+1) })},
	}
}

// refsOfBytes returns source ids, each as long as an id may be, that hold exactly size bytes together.
func refsOfBytes(size int) []string {
	out := make([]string, 0, size/signals.MaxSourceIDBytes+1)
	for ; size >= signals.MaxSourceIDBytes; size -= signals.MaxSourceIDBytes {
		out = append(out, strings.Repeat("s", signals.MaxSourceIDBytes))
	}
	if size > 0 {
		out = append(out, strings.Repeat("s", size))
	}
	return out
}

func sourcesOf(count int) []signals.SourceInfo {
	out := make([]signals.SourceInfo, count)
	for i := range out {
		out[i] = validSourceInfo()
	}
	return out
}

func facetsOf(count int) []signals.Facet {
	out := make([]signals.Facet, count)
	for i := range out {
		out[i] = signals.Facet{Key: "k" + strconv.Itoa(i)}
	}
	return out
}

// notCheckedByAValue lists the constants of stream_limits.go that no value is refused for, and why: the reader and the
// transport keep them, and the cap table test of the plugin glue holds the rows that show it.
func notCheckedByAValue() map[string]string {
	return map[string]string{
		"MaxBatchRows":       "a reader seals its batch at it, so that no frame holds more",
		"MaxBatchBytes":      "a reader seals its batch at it, so that no frame holds more",
		"BatchDelay":         "a reader arms one deadline of it while a batch is open",
		"FlowBudgetBytes":    "a session's credit, which the transport keeps",
		"OutputBuffer":       "the room that the sessions of a plugin share, which the transport keeps",
		"DefaultSourceLimit": "what a session streams at once when it is not told",
		"SourceLimitCeiling": "what a session streams at most when its resource declares no ceiling",
		"MaxRemovedSources":  "how many removed sources a session's catalog keeps",
		"DefaultPageSize":    "the size of a page that is not asked for",
	}
}

func TestEachStreamCapIsHeldAndBroken(t *testing.T) {
	for _, tc := range streamCapCases() {
		t.Run(tc.constant, func(t *testing.T) {
			require.NoError(t, tc.atCap(t), "a value at the cap")
			requireRule(t, tc.overCap(t), tc.rule)
		})
	}
}

// Every constant of stream_limits.go is a row of streamCapCases, or is listed with the reason that no value is refused
// for it, so a cap that is added there and not here fails this test.
func TestEveryStreamCapHasARow(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "stream_limits.go", nil, 0)
	require.NoError(t, err)
	var constants []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			values, isValue := spec.(*ast.ValueSpec)
			require.True(t, isValue)
			for _, name := range values.Names {
				constants = append(constants, name.Name)
			}
		}
	}
	require.NotEmpty(t, constants)
	rows := make(map[string]bool)
	for _, tc := range streamCapCases() {
		rows[tc.constant] = true
	}
	exempt := notCheckedByAValue()
	for _, name := range constants {
		require.NotEqual(t, rows[name], exempt[name] != "",
			"%s is a row of streamCapCases or is listed in notCheckedByAValue, and not both", name)
	}
	for name := range rows {
		require.Contains(t, constants, name, "the row for %s names no constant", name)
	}
	for name := range exempt {
		require.Contains(t, constants, name, "the exemption for %s names no constant", name)
	}
}
