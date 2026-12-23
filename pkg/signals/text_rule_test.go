package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// The text rule: a text that a provider returns, and that a person or an agent may read, holds no control character
// (C0, DEL and C1), no format character (Unicode category Cf: the marks, embeddings, overrides and isolates of the
// bidirectional algorithm, the zero-width characters, the byte order mark, the tag characters) and no line or paragraph
// separator. Validate refuses such a text by the rule of the kind of text it is, and a builder replaces each of those
// characters with U+FFFD and says so with CauseUTF8.

// unsafeCharacters are characters the rule refuses, each with the name that a failure shows.
func unsafeCharacters() []struct{ name, text string } {
	return []struct{ name, text string }{
		{"NUL", "\x00"},
		{"tab", "\t"},
		{"newline", "\n"},
		{"carriage return", "\r"},
		{"escape", "\x1b[31m"},
		{"delete", "\x7f"},
		{"C1 next line", "\u0085"},
		{"C1 last", "\u009f"},
		{"soft hyphen", "\u00ad"},
		{"zero width space", "\u200b"},
		{"zero width joiner", "\u200d"},
		{"left-to-right mark", "\u200e"},
		{"right-to-left override", "\u202e"},
		{"word joiner", "\u2060"},
		{"bidi isolate", "\u2066"},
		{"byte order mark", "\ufeff"},
		{"line separator", "\u2028"},
		{"paragraph separator", "\u2029"},
		{"tag character", "\U000e0041"},
	}
}

// plainTexts are texts that the rule accepts. A space, other scripts, accents and symbols are text.
func plainTexts() []string {
	return []string{
		"Pod CPU usage",
		"ünïcode ✓ 日本語 ŝ",
		"  spaced  ",
		"a\u00a0b",
		"\uFFFD",
	}
}

// textKind is a kind of text that a provider returns, and the check that holds it: check puts text in the place and
// returns what Validate says. A kind whose text is not free (a unit is one of a registry) says so.
type textKind struct {
	name  string
	rule  signals.Rule
	check func(t testing.TB, text string) error
	// registry is true for a kind whose accepted texts are a fixed list, so that no plain text is accepted for it.
	registry bool
}

func frameKind(name string, rule signals.Rule, base frameFn, set func(*signals.Frame, string)) textKind {
	return textKind{name: name, rule: rule, check: func(t testing.TB, text string) error {
		f := with(base, func(f *signals.Frame) { set(f, text) })(t)
		return f.Validate(nil)
	}}
}

func descriptorKind(name string, rule signals.Rule, set func(*signals.Descriptor, string)) textKind {
	return textKind{name: name, rule: rule, check: func(_ testing.TB, text string) error {
		return descriptorWith(func(d *signals.Descriptor) { set(d, text) }).Validate()
	}}
}

func valueField(f *signals.Frame) *signals.Field { return &f.Fields[seriesValue] }

// validInfo is a source of a session that Validate accepts.
func validInfo() signals.SourceInfo {
	return signals.SourceInfo{
		ID: "api-1/main", State: signals.StateStreaming, Labels: []signals.Label{{Key: "k", Value: "v"}},
	}
}

func infoKind(name string, rule signals.Rule, set func(*signals.SourceInfo, string)) textKind {
	return textKind{name: name, rule: rule, check: func(_ testing.TB, text string) error {
		info := validInfo()
		set(&info, text)
		return info.Validate()
	}}
}

// sourceKinds are the five texts of a source, whether the frame's or a descriptor's. A datasource is not native.
func sourceKinds() []textKind {
	fields := []struct {
		name string
		set  func(*signals.Source, string)
	}{
		{"the plugin id", func(s *signals.Source, v string) { s.PluginID = "p" + v }},
		{"the connection id", func(s *signals.Source, v string) { s.ConnectionID = "c" + v }},
		{"the provider id", func(s *signals.Source, v string) { s.ProviderID = "p" + v }},
		{"the datasource uid", func(s *signals.Source, v string) { s.Native, s.DatasourceUID = false, "u"+v }},
		{"the datasource kind", func(s *signals.Source, v string) { s.Native, s.DatasourceKind = false, "k"+v }},
	}
	var kinds []textKind
	for _, field := range fields {
		kinds = append(kinds,
			frameKind(field.name+" of the source of a frame", signals.RuleSource, gridBase,
				func(f *signals.Frame, s string) { field.set(&f.Meta.Source, s) }),
			descriptorKind(field.name+" of the source of a signal", signals.RuleSource,
				func(d *signals.Descriptor, s string) { field.set(&d.Source, s) }),
		)
	}
	return kinds
}

func textKinds() []textKind {
	logsSources := func(f *signals.Frame) *signals.SourceEntry { return &f.Meta.Sources[0] }
	return append(sourceKinds(), []textKind{
		frameKind("the name of a field", signals.RuleFieldName, gridBase, func(f *signals.Frame, s string) {
			valueField(f).Name = "value" + s
		}),
		frameKind("the display name of a field", signals.RuleDisplay, gridBase, func(f *signals.Frame, s string) {
			valueField(f).Display = s
		}),
		frameKind("the key of a label", signals.RuleLabels, gridBase, func(f *signals.Frame, s string) {
			valueField(f).Labels[0].Key = "k" + s
		}),
		frameKind("the value of a label", signals.RuleLabels, gridBase, func(f *signals.Frame, s string) {
			valueField(f).Labels[0].Value = s
		}),
		{name: "the unit of a field", rule: signals.RuleUnit, registry: true, check: func(t testing.TB, text string) error {
			f := with(gridBase, func(f *signals.Frame) { valueField(f).Unit = unit.ID(text) })(t)
			return f.Validate(nil)
		}},
		{name: "the message of a frame", rule: signals.RuleMessage, check: func(_ testing.TB, text string) error {
			f := signals.NoData(signals.KindLogs, signals.StatusFailed, "")
			f.Meta.Message = text
			return f.Validate(nil)
		}},
		frameKind("the plugin id of a subject", signals.RuleSubjectEntry, gridBase, func(f *signals.Frame, s string) {
			f.Meta.Subjects[0].PluginID = "plugin" + s
		}),
		frameKind("the id of a log source", signals.RuleSourceEntry, logsBase, func(f *signals.Frame, s string) {
			logsSources(f).ID = "api-1/" + s
		}),
		frameKind("the key of a label of a log source", signals.RuleSourceEntry, logsBase, func(f *signals.Frame, s string) {
			logsSources(f).Labels = []signals.Label{{Key: "k" + s, Value: "v"}}
		}),
		frameKind("the value of a label of a log source", signals.RuleSourceEntry, logsBase,
			func(f *signals.Frame, s string) { logsSources(f).Labels = []signals.Label{{Key: "k", Value: s}} }),

		descriptorKind("the display name of a signal", signals.RuleDisplay, func(d *signals.Descriptor, s string) {
			d.Display = s
		}),
		descriptorKind("the provider of a target", signals.RuleApplies, func(d *signals.Descriptor, s string) {
			d.Applies.Targets[0].Provider = "alpha" + s
		}),
		descriptorKind("the type of a target", signals.RuleApplies, func(d *signals.Descriptor, s string) {
			d.Applies.Targets[0].Type = "core/v1/Pod" + s
		}),
		// The id of a descriptor's recipe is the descriptor's, so that of a recipe of its own is one of a query.
		{name: "the id of a recipe", rule: signals.RuleRecipe, check: func(_ testing.TB, text string) error {
			r := validRecipe()
			r.ID += text
			request := validRequest()
			request.Recipes = []signals.Recipe{r}
			return request.Validate()
		}},
		descriptorKind("the evaluator of a recipe", signals.RuleRecipe, func(d *signals.Descriptor, s string) {
			r := validRecipe()
			r.ID, r.Evaluator = d.ID, r.Evaluator+s
			d.Recipe = &r
		}),
		descriptorKind("the name of a param of a recipe", signals.RuleRecipe, func(d *signals.Descriptor, s string) {
			r := validRecipe()
			r.ID = d.ID
			r.Params[0].Name += s
			d.Recipe = &r
		}),
		{name: "the unit of a signal", rule: signals.RuleUnit, registry: true, check: func(_ testing.TB, text string) error {
			return descriptorWith(func(d *signals.Descriptor) { d.Unit = unit.ID(text) }).Validate()
		}},
		{name: "the epoch of a catalog", rule: signals.RuleCatalog, check: func(_ testing.TB, text string) error {
			return signals.Catalog{Descriptors: []signals.Descriptor{validDescriptor()}, Epoch: text}.Validate()
		}},
		{name: "the cursor of a response", rule: signals.RuleCursor, check: func(_ testing.TB, text string) error {
			return signals.QueryResponse{NextCursor: text}.Validate()
		}},

		infoKind("the id of a source of a session", signals.RuleSourceEntry, func(i *signals.SourceInfo, s string) {
			i.ID += s
		}),
		infoKind("the kind of a source of a session", signals.RuleSourceEntry, func(i *signals.SourceInfo, s string) {
			i.Kind = s
		}),
		infoKind("the label of a source of a session", signals.RuleSourceEntry, func(i *signals.SourceInfo, s string) {
			i.Label = s
		}),
		infoKind("the key of a label of a source of a session", signals.RuleSourceEntry,
			func(i *signals.SourceInfo, s string) { i.Labels[0].Key += s }),
		infoKind("the value of a label of a source of a session", signals.RuleSourceEntry,
			func(i *signals.SourceInfo, s string) { i.Labels[0].Value = s }),
		infoKind("the failure code of a source", signals.RuleSourceEntry, func(i *signals.SourceInfo, s string) {
			i.State, i.FailureCode = signals.StateFailed, s
		}),
		infoKind("the failure message of a source", signals.RuleMessage, func(i *signals.SourceInfo, s string) {
			i.State, i.FailureMessage = signals.StateFailed, s
		}),
		infoKind("the ended message of a source", signals.RuleMessage, func(i *signals.SourceInfo, s string) {
			i.State, i.EndedMessage = signals.StateEnded, s
		}),
		{name: "the id of a source that caught up", rule: signals.RuleSourceEntry,
			check: func(_ testing.TB, text string) error {
				return signals.SessionEvent{Kind: signals.SessionCaughtUp, SourceID: "a" + text}.Validate()
			}},
		{name: "the failure class of a summary", rule: signals.RuleMessage, check: func(_ testing.TB, text string) error {
			return signals.SessionEvent{Kind: signals.SessionSummary, Summary: signals.Summary{FailureClass: text}}.Validate()
		}},
		{name: "the message of the end of a session", rule: signals.RuleMessage,
			check: func(_ testing.TB, text string) error {
				return signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndFailed, Message: text}.Validate()
			}},
		{name: "the key of a facet", rule: signals.RuleLabels, check: func(_ testing.TB, text string) error {
			return signals.SourcePage{Facets: []signals.Facet{{Key: "k" + text}}}.Validate()
		}},
		{name: "the value of a facet", rule: signals.RuleLabels, check: func(_ testing.TB, text string) error {
			facet := signals.Facet{Key: "k", Values: []signals.FacetValue{{Value: text}}}
			return signals.SourcePage{Facets: []signals.Facet{facet}}.Validate()
		}},
		{name: "the value of a page of the values of a facet", rule: signals.RuleLabels,
			check: func(_ testing.TB, text string) error {
				return signals.FacetValuePage{Values: []signals.FacetValue{{Value: text}}}.Validate()
			}},
		{name: "the cursor of a page of sources", rule: signals.RuleCursor, check: func(_ testing.TB, text string) error {
			return signals.SourcePage{Next: text}.Validate()
		}},
		{name: "the cursor of a page of values", rule: signals.RuleCursor, check: func(_ testing.TB, text string) error {
			return signals.FacetValuePage{Next: text}.Validate()
		}},
	}...)
}

func TestEveryKindOfProviderTextRefusesEveryUnsafeCharacter(t *testing.T) {
	for _, kind := range textKinds() {
		t.Run(kind.name, func(t *testing.T) {
			for _, bad := range unsafeCharacters() {
				text := "a" + bad.text + "b"
				err := kind.check(t, text)
				require.Error(t, err, bad.name)
				refusal := requireRefusal(t, err, kind.rule)
				// A refusal says what was wrong in the words of this package, and never holds a byte of what was read.
				for _, said := range []string{refusal.Error(), refusal.Field, refusal.Detail} {
					require.NotContains(t, said, bad.text, bad.name)
					require.NotContains(t, said, "a"+bad.text, bad.name)
				}
			}
		})
	}
}

func TestEveryKindOfProviderTextAcceptsPlainText(t *testing.T) {
	for _, kind := range textKinds() {
		if kind.registry {
			continue
		}
		t.Run(kind.name, func(t *testing.T) {
			for _, text := range plainTexts() {
				require.NoError(t, kind.check(t, text), "%q", text)
			}
		})
	}
}

// What a provider returns that a person does not read as a sentence, or that is data and not a label, is not held to
// this rule. A log line is held to its own rule (logbody.go: it keeps a tab and a colour and refuses an escape or a
// format character), a recipe is the evaluator's own language and the host never reads it, and the values of a string
// column are rows.
func TestTextThatIsDataIsNotHeldToTheRule(t *testing.T) {
	r := validRecipe()
	r.Expression = "sum(rate(x[5m]))\n  / on() group_left\n\tcount(y)"
	r.Params[0].Value = "5m\n"
	r.ID = validDescriptor().ID
	require.NoError(t, r.Validate())
	require.NoError(t, descriptorWith(func(d *signals.Descriptor) { d.Recipe = &r }).Validate())

	logs := logsFrame(t, 2)
	setStrings(&logs.Fields[logsBody], "a\tb\x1b[0m", "tab\there")
	require.NoError(t, logs.Validate(nil))
	setStrings(&logs.Fields[logsBody], "a\tb\x1b[0m", "\u202e")
	_ = requireRefusal(t, logs.Validate(nil), signals.RuleLogBody)

	events := with(func(t testing.TB) signals.Frame { return eventsFrame(t, 3) }, func(f *signals.Frame) {
		setStrings(&f.Fields[eventsMessage], "two\nlines", "tab\there", "plain")
	})(t)
	require.NoError(t, events.Validate(nil))
}

// A request is the host's text, which a user typed or an earlier answer gave back. The text rule is for what a provider
// returns, so a cursor that a request carries or a search that a person typed is held to length and UTF-8 only.
func TestARequestIsNotHeldToTheRuleOfProviderText(t *testing.T) {
	require.NoError(t, signals.SourcesRequest{Text: "a\tb", Cursor: "c\n"}.Validate())
	require.NoError(t, signals.Selection{Rules: []signals.SourceRule{{Text: "multi\nline"}}}.Validate())
	require.NoError(t, signals.FacetValuesRequest{Key: "k", Text: "x\ty", Cursor: "c\n"}.Validate())
}

// A text that is bytes of the wrong kind is still refused by the rule of its kind.
func TestInvalidUTF8IsStillRefusedByTheRuleOfItsKind(t *testing.T) {
	for _, kind := range textKinds() {
		t.Run(kind.name, func(t *testing.T) {
			err := kind.check(t, "a"+strings.Repeat("\xff", 2))
			requireRule(t, err, kind.rule)
		})
	}
}
