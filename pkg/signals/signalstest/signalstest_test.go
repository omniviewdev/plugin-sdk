package signalstest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
)

// ruleOf returns the rules of the violations, once each.
func rulesOf(violations []signalstest.Violation) []signalstest.Rule {
	var rules []signalstest.Rule
	for _, v := range violations {
		if !slices.Contains(rules, v.Rule) {
			rules = append(rules, v.Rule)
		}
	}
	return rules
}

func summary(violations []signalstest.Violation) string {
	lines := make([]string, len(violations))
	for i, v := range violations {
		lines[i] = v.String()
	}
	return strings.Join(lines, "\n")
}

// A provider that is made from the minimal one, and the fixtures that fit it.
type build func() (signals.Provider, signalstest.Fixtures)

func wrapping(wrap func(*minimal.Provider) signals.Provider) build {
	return func() (signals.Provider, signalstest.Fixtures) {
		p, fx := newMinimal()
		return wrap(p), fx
	}
}

func edits(edit func(*signals.Catalog)) build {
	return wrapping(func(p *minimal.Provider) signals.Provider { return editsCatalog{base{p}, edit} })
}

func rows(frame func(signals.QueryRequest) signals.Frame) build {
	return wrapping(func(p *minimal.Provider) signals.Provider { return answersRows{base{p}, frame} })
}

func streaming(run func(context.Context, signals.OpenRequest, signals.Sink)) build {
	return wrapping(func(p *minimal.Provider) signals.Provider { return streams{base{p}, run} })
}

// A read of raw samples is a shape that a series claims. A provider that never returns from one, and never looks at its
// context, is failed by the kit and not waited for.
func TestAProviderThatNeverReturnsFromARawReadIsFailed(t *testing.T) {
	defer signalstest.SetPatience(100 * time.Millisecond)()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	p, fx := newMinimal()
	violations := signalstest.Check(t, loopsOnRawSamples{base{p}, stop}, fx)
	require.Contains(t, rulesOf(violations), signalstest.RuleShape, summary(violations))
}

// Which signal a failure is about is said by its place in the catalog and not by its id: the id is the provider's text.
func TestAFailureNamesNoSignalByTheProvidersWords(t *testing.T) {
	m, fx := newMinimal()
	for i := range fx.Numbers {
		fx.Numbers[i].Signal = secretIDs()[fx.Numbers[i].Signal]
	}
	for i := range fx.Series {
		fx.Series[i].Signal = secretIDs()[fx.Series[i].Signal]
	}
	violations := signalstest.Check(t, renames{base{m}}, fx)
	require.Contains(t, rulesOf(violations), signalstest.RuleGap, summary(violations))
	for _, v := range violations {
		require.NotContains(t, v.String(), "secret")
	}
}

// A catalog that describes more signals than a request may ask for is read in requests that are valid.
func TestMoreSignalsThanARequestMayAskForAreReadInBatches(t *testing.T) {
	p, fx := edits(func(c *signals.Catalog) {
		for i := range signals.MaxSignals + 4 {
			d := c.Descriptors[0]
			d.ID = fmt.Sprintf("minimal.extra_%d", i)
			c.Descriptors = append(c.Descriptors, d)
		}
	})()
	violations := signalstest.Check(t, p, fx)
	require.Empty(t, violations, summary(violations))
}

func TestTheMinimalProviderPasses(t *testing.T) {
	p, fx := newMinimal()
	violations := signalstest.Check(t, p, fx)
	require.Empty(t, violations, summary(violations))
	signalstest.Run(t, p, fx)
}

func TestAProviderWithSettingsThatKeepsTheContractPasses(t *testing.T) {
	p, fx := configured(func(p *configurable) signals.Provider { return p })()
	violations := signalstest.Check(t, p, fx)
	require.Empty(t, violations, summary(violations))
}

func TestAProviderThatStaysOnItsOriginPasses(t *testing.T) {
	p, fx := overHTTP(sameOrigin)()
	violations := signalstest.Check(t, p, fx)
	require.Empty(t, violations, summary(violations))
}

// Every rule that the kit checks has a provider that breaks it, and the kit fails that provider with the rule.
func TestEveryBrokenProviderFailsWithItsRule(t *testing.T) {
	cases := []struct {
		name  string
		rule  signalstest.Rule
		build build
	}{
		{"a form that has a setting for a token", signalstest.RuleCredential, settings(alsoAsksFor("token"))},
		{"a form that has a setting for a client secret", signalstest.RuleCredential,
			settings(alsoAsksFor("client_secret"))},
		{"a credential in a value of the list", signalstest.RuleCredential, settings(returnsACredential)},
		{"a slot that the plugin did not declare", signalstest.RuleCredential, settings(namesAnUndeclaredSlot)},
		{"a test of values that are not saved that uses a credential", signalstest.RuleCredential,
			configured(func(p *configurable) signals.Provider { return testsWithTheCredential{p} })},
		{"a datasource that is saved and not listed", signalstest.RuleConfigure, settings(forgetsWhatItSaves)},
		{"a datasource that is deleted and still listed", signalstest.RuleConfigure,
			configured(func(p *configurable) signals.Provider { return keepsWhatItDeletes{p} })},
		{"a delete that cannot be sent again", signalstest.RuleConfigure,
			configured(func(p *configurable) signals.Provider { return refusesToDeleteTwice{p} })},
		{"a save that adds a datasource each time that it is sent", signalstest.RuleConfigure,
			configured(func(p *configurable) signals.Provider { return addsOnEverySave{p} })},
		{"a credential that follows a redirect to another origin", signalstest.RuleCredential, overHTTP(nil)},
		{"a catalog that fails when a datasource is unreachable", signalstest.RuleCatalog,
			configured(func(p *configurable) signals.Provider { return describeNeedsItsSource{p} })},
		{"a discovery of more values than were asked for", signalstest.RuleDiscover, settings(discoversTooMany)},
		{"a preview of another connection", signalstest.RulePreview, settings(previewsAnotherConnection)},
		{"a save that ends the open sessions", signalstest.RuleReconfigure,
			configured(func(p *configurable) signals.Provider { return endsSessionsOnSave{p, &lastSession{}} })},
		{"settings that the fixtures do not drive", signalstest.RuleFixtures,
			wrapping(func(p *minimal.Provider) signals.Provider { return newConfigurable(p) })},
		{"a gap of a current value answered with a zero", signalstest.RuleGap,
			wrapping(func(p *minimal.Provider) signals.Provider { return zeroForNumericGap{base{p}} })},
		{"a gap in a series answered with a zero", signalstest.RuleGap,
			wrapping(func(p *minimal.Provider) signals.Provider { return zeroForSeriesGap{base{p}} })},
		{"observedAt taken from the clock of the call", signalstest.RuleObservedAt,
			wrapping(func(p *minimal.Provider) signals.Provider { return stampsTheCall{base{p}} })},
		{"a pair that is not answered", signalstest.RulePair,
			wrapping(func(p *minimal.Provider) signals.Provider { return skipsAPair{base{p}} })},
		{"a signal that the catalog does not describe answered with a value", signalstest.RuleUndescribed,
			wrapping(func(p *minimal.Provider) signals.Provider { return answersUndescribed{base{p}} })},
		{"labels that change between two reads", signalstest.RuleLabels,
			wrapping(func(p *minimal.Provider) signals.Provider { return &changingLabels{base: base{p}} })},
		{"a deadline that is ignored", signalstest.RuleDeadline, func() (signals.Provider, signalstest.Fixtures) {
			p, fx := newMinimal()
			slow := &ignoresTheDeadline{base: base{p}}
			fx.Hold = slow.Hold
			return slow, fx
		}},
		{"a Describe that fails", signalstest.RuleCatalog,
			wrapping(func(p *minimal.Provider) signals.Provider { return failsDescribe{base{p}} })},
		{"a signal id that is not an id", signalstest.RuleCatalog,
			edits(func(c *signals.Catalog) { c.Descriptors[0].ID = "Not An Id" })},
		{"a display name with an escape sequence", signalstest.RuleText,
			edits(func(c *signals.Catalog) { c.Descriptors[0].Display = "Restarts\x1b[31m" })},
		{"a log body with a title escape in an answer", signalstest.RuleBody, rows(escapeInBody)},
		{"rows in the wrong order", signalstest.RuleSort, rows(ascending)},
		{"a series whose times fall", signalstest.RuleSort,
			wrapping(func(p *minimal.Provider) signals.Provider { return descendingSeries{base{p}} })},
		{"more rows than were asked for", signalstest.RuleBudget, rows(overTheLimit)},
		{"a selection of rows that is not heeded", signalstest.RuleSelection,
			wrapping(func(p *minimal.Provider) signals.Provider { return ignoresTheSelection{base{p}} })},
		{"a summary that counts more dropped sources than a report may", signalstest.RuleFrame,
			streaming(countsTooManyDropped)},
		{"a table entry sent twice", signalstest.RuleTables, streaming(repeatsAnEntry)},
		{"a sequence number sent twice", signalstest.RuleSequence, streaming(repeatsASequenceNumber)},
		{"a log body with a title escape in a frame", signalstest.RuleBody, streaming(sendsAnEscape)},
		{"more than the first credit sent before Open returns", signalstest.RulePreOpen,
			wrapping(func(p *minimal.Provider) signals.Provider { return preOpen{base{p}} })},
		{"a line dropped when the host gives no credit", signalstest.RuleCredit,
			wrapping(func(p *minimal.Provider) signals.Provider { return dropsWhenOutOfCredit{base{p}} })},
		{"a session that does not end when its source does", signalstest.RuleEnd,
			wrapping(func(p *minimal.Provider) signals.Provider { return neverEnds{base{p}} })},
		{"a session that does not stop when it is closed", signalstest.RuleCancel,
			wrapping(func(p *minimal.Provider) signals.Provider { return ignoresClose{base{p}} })},
		{"a signal that streams, from a provider that has no Open", signalstest.RuleOpen,
			wrapping(func(p *minimal.Provider) signals.Provider { return notAStreamer{p} })},
		{"a known signal that is answered with a status for the kind and no value", signalstest.RuleValue,
			wrapping(func(p *minimal.Provider) signals.Provider { return answersNothing{base{p}} })},
		{"the end of a session reported twice", signalstest.RuleEnd,
			wrapping(func(p *minimal.Provider) signals.Provider { return endsTwice{base{p}} })},
		{"a frame sent after the end of a session", signalstest.RuleEnd,
			wrapping(func(p *minimal.Provider) signals.Provider { return sendsAfterItsEnd{base{p}} })},
		{"the whole source read while the host gives no credit", signalstest.RuleCredit,
			wrapping(func(p *minimal.Provider) signals.Provider { return readsAhead{base{p}} })},
		{"a worker that still reads the source after the stream was cancelled", signalstest.RuleCancel,
			wrapping(func(p *minimal.Provider) signals.Provider { return keepsAWorker{base{p}} })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, fx := c.build()
			violations := signalstest.Check(t, p, fx)
			t.Log(summary(violations))
			require.Contains(t, rulesOf(violations), c.rule, summary(violations))
		})
	}
}

// A provider is held to the rule that it breaks and not to one that it keeps: the minimal provider with one thing
// broken fails with that rule, and with the rules that follow from it, and passes the ones that it keeps.
func TestABrokenProviderIsNotFailedForWhatItKeeps(t *testing.T) {
	p, fx := newMinimal()
	violations := signalstest.Check(t, wrappingSkip(p), fx)
	require.Equal(t, []signalstest.Rule{signalstest.RulePair}, rulesOf(violations), summary(violations))
}

func wrappingSkip(p *minimal.Provider) signals.Provider { return skipsAPair{base{p}} }

func TestFixturesThatCannotCheckAreAViolationAndNothingElseRuns(t *testing.T) {
	for name, edit := range map[string]func(*signalstest.Fixtures){
		"no way to hold the source": func(fx *signalstest.Fixtures) { fx.Hold = nil },
		"a subject that is not there": func(fx *signalstest.Fixtures) {
			fx.Numbers = append(fx.Numbers, signalstest.Number{Signal: minimal.Now, Subject: 9, Gap: true})
		},
		"a window with no step": func(fx *signalstest.Fixtures) { fx.Window.Step = 0 },
		"a time of observation that is the instant of the call": func(fx *signalstest.Fixtures) {
			fx.Numbers[0].ObservedAt = fx.At
		},
		"no connection": func(fx *signalstest.Fixtures) { fx.Connection = "" },
	} {
		t.Run(name, func(t *testing.T) {
			p, fx := newMinimal()
			edit(&fx)
			violations := signalstest.Check(t, p, fx)
			require.Equal(t, []signalstest.Rule{signalstest.RuleFixtures}, rulesOf(violations), summary(violations))
		})
	}
}

// What the kit says of a provider is in its own words: the bytes that a provider sends, and the text of its errors,
// never reach a failure, so that a hostile or a secret text of a provider's does not go into a log of a CI run.
func TestAFailureNeverHoldsTheBytesOrTheErrorTextOfTheProvider(t *testing.T) {
	const canary = "CANARY-7f3a"
	secret := errors.New(canary)
	cases := map[string]build{
		"a display name": edits(func(c *signals.Catalog) { c.Descriptors[0].Display = canary + "\x1b[31m" }),
		"a signal id":    edits(func(c *signals.Catalog) { c.Descriptors[0].ID = canary + " Not An Id" }),
		"the text of an error": wrapping(func(p *minimal.Provider) signals.Provider {
			return failsQuery{base{p}, signals.NotFound(secret)}
		}),
		"an answer for a signal that was not described": wrapping(func(p *minimal.Provider) signals.Provider {
			return answersUndescribed{base{p}}
		}),
	}
	for name, fromMinimal := range cases {
		t.Run(name, func(t *testing.T) {
			p, fx := fromMinimal()
			violations := signalstest.Check(t, p, fx)
			require.NotEmpty(t, violations)
			for _, v := range violations {
				require.NotContains(t, v.String(), canary)
				require.NotContains(t, v.String(), "\x1b")
			}
		})
	}
}

// A call goes through the glue as well as straight to the provider, and an error of the provider reads as the kind
// that the host would read it as.
func TestAProviderErrorIsSeenThroughTheGlueAsItsKind(t *testing.T) {
	p, fx := newMinimal()
	violations := signalstest.Check(t, failsQuery{base{p}, signals.NotFound(errors.New("gone"))}, fx)
	var over []string
	for _, v := range violations {
		if v.Rule == signalstest.RuleAnswer {
			over = append(over, v.Over)
			require.Contains(t, v.Detail, "NotFound")
		}
	}
	require.ElementsMatch(t, []string{"in-process", "wire"}, over, summary(violations))
}

func TestTheKitSaysTheSameThingTwice(t *testing.T) {
	m, fx := newMinimal()
	p := skipsAPair{base{m}}
	first := summary(signalstest.Check(t, p, fx))
	second := summary(signalstest.Check(t, p, fx))
	require.NotEmpty(t, first)
	require.Equal(t, first, second)
}

func TestAViolationReadsAsItsRule(t *testing.T) {
	v := signalstest.Violation{Rule: signalstest.RuleGap, Over: "wire", Detail: "a zero stands for a gap"}
	require.Equal(t, "signalstest: rule gap (wire): a zero stands for a gap", v.String())
}
