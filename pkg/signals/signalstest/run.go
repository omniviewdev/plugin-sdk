package signalstest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Rule is a rule of the contract of a provider that the kit checks. A failure of the kit names one.
type Rule string

// The rules. A refusal of the SDK is named by the rule of the kit that it belongs to, and says its own rule in the
// detail.
const (
	// RuleFixtures: the fixtures are not usable, so nothing was checked.
	RuleFixtures Rule = "fixtures"
	// RuleCatalog: Describe fails, or its catalog breaks a rule of the catalog.
	RuleCatalog Rule = "catalog"
	// RuleText: a text of the provider (a display name, a label, a message, a source, a cursor) breaks the text rule.
	RuleText Rule = "text"
	// RuleBody: the body of a log line breaks the log body rule.
	RuleBody Rule = "body"
	// RuleFrame: a frame breaks a rule of the frame that no other rule of the kit names.
	RuleFrame Rule = "frame"
	// RuleAnswer: Query fails where it is due to answer.
	RuleAnswer Rule = "answer"
	// RuleShape: a read of a shape that the descriptor claims (a series on a grid or of raw samples, a current value,
	// rows) does not return, or does not stop when its context is cancelled.
	RuleShape Rule = "shape"
	// RulePair: a pair of a described signal and a covered subject is not answered, or is answered twice.
	RulePair Rule = "pair"
	// RuleUndescribed: a signal that the catalog does not describe is answered with a value.
	RuleUndescribed Rule = "undescribed"
	// RuleValue: a value is not the one that the source holds.
	RuleValue Rule = "value"
	// RuleGap: a gap of the source is answered with a value, which is a zero.
	RuleGap Rule = "gap"
	// RuleObservedAt: a time of observation is not the one that the source gives.
	RuleObservedAt Rule = "observedAt"
	// RuleSort: the rows of an answer are not in the order of their kind or the order that was asked.
	RuleSort Rule = "sort"
	// RuleLabels: the labels of a series change between two reads of the same source.
	RuleLabels Rule = "labels"
	// RuleDeadline: a call that is held past its deadline does not answer with what it has and a status of failed.
	RuleDeadline Rule = "deadline"
	// RuleBudget: an answer is over a budget of a read or of a frame.
	RuleBudget Rule = "budget"
	// RuleSelection: a read of rows answers lines of a source that its selection does not cover.
	RuleSelection Rule = "selection"
	// RuleOpen: a session does not open, or the provider does not stream what its catalog says it does.
	RuleOpen Rule = "open"
	// RuleSequence: the frames of a session are not numbered 1, 2, 3 and so on, or their lines are not those of the
	// source, in order.
	RuleSequence Rule = "sequence"
	// RuleTables: a table entry of a session is sent twice, or a frame uses an entry that the session does not hold.
	RuleTables Rule = "tables"
	// RuleCredit: a session that the host gives no credit does not wait: it loses a line, or it sends past its credit.
	RuleCredit Rule = "credit"
	// RuleEnd: a session does not end when its source does, or ends in more than one report.
	RuleEnd Rule = "end"
	// RuleCancel: a session does not stop when the host closes it or cancels its stream.
	RuleCancel Rule = "cancel"
	// RulePreOpen: the provider sends from Open, before it has returned the session, more than its first credit.
	RulePreOpen Rule = "preOpen"
	// RuleEvaluate: an evaluator does not send the query that its recipe compiles to, or does not answer each subject
	// with what its source holds for it, in the unit of the recipe and with its own source.
	RuleEvaluate Rule = "evaluate"
	// RuleReady: a session of events says that it is ready before it has sent every event since the start of the request
	// that its source holds, or never says it.
	RuleReady Rule = "ready"
	// RuleConfigure: the settings break the contract: a form that is not valid or that names a secret, a datasource
	// that is saved and not read back as it was, or one that is removed and still listed.
	RuleConfigure Rule = "configure"
	// RuleReconfigure: a save or a delete of a datasource ended a live session, or lost or changed what it streams.
	RuleReconfigure Rule = "reconfigure"
	// RuleCredential: the settings handle a credential against the contract: a setting or a value that is a secret, a
	// slot that the plugin did not declare, or a test of values that are not saved that used a credential.
	RuleCredential Rule = "credential"
	// RuleDiscover: a discovery fails, or answers more than was asked or what is no label value.
	RuleDiscover Rule = "discover"
	// RulePreview: a preview fails, or answers frames over its caps or of another connection or subject.
	RulePreview Rule = "preview"
)

// Violation is one rule that a provider broke. Detail is in the words of the kit and of the SDK, and holds no byte that
// the provider sent that is not quoted.
type Violation struct {
	// Rule is the rule that the provider broke.
	Rule Rule
	// Over says where the kit found it: "in-process", or "wire" for a call through the glue of pkg/signals/plugin.
	Over string
	// Detail says what was found.
	Detail string
}

// String returns the violation as one line.
func (v Violation) String() string {
	return fmt.Sprintf("signalstest: rule %s (%s): %s", v.Rule, v.Over, v.Detail)
}

// Run checks the provider against the fixtures, and fails t once for each violation, naming its rule. It runs every
// check twice where the check is of a call: on the provider in the process, and through pkg/signals/plugin's client
// and server over an in-memory connection, so that what survives the wire is checked too. The checks of a live session
// run through the glue only.
func Run(t *testing.T, provider signals.Provider, fixtures Fixtures) {
	t.Helper()
	for _, v := range Check(t, provider, fixtures) {
		t.Error(v.String())
	}
}

// Check is Run that returns the violations and does not fail t, for a test of the kit itself and for a caller that
// wants to say more. t is the test that the checks run under: the checks that need a bubble of testing/synctest run
// in subtests of it, which pass.
func Check(t *testing.T, provider signals.Provider, fixtures Fixtures) []Violation {
	t.Helper()
	c := &checker{report: &report{}, fx: &fixtures}
	if problems := fixtures.problems(); len(problems) > 0 {
		for _, problem := range problems {
			c.report.at(inProcess).add(RuleFixtures, "%s", problem)
		}
		return c.violations()
	}
	ctx := context.Background()

	// Describe and Query, in the process and through the glue.
	own := &queries{reporter: c.report.at(inProcess), fx: c.fx, p: provider}
	own.run(ctx)
	_, client := newMemConn(provider)
	(&queries{reporter: c.report.at(overWire), fx: c.fx, p: client}).run(ctx)
	_ = client.Close(ctx)

	// The settings, through the glue only: the glue is what holds a provider to the contract of a credential.
	switch configurer, ok := provider.(signals.Configurer); {
	case !ok && fixtures.Configure != nil:
		own.add(RuleFixtures, "the fixtures have a Configure, and the provider has no settings")
	case ok && fixtures.Configure == nil:
		own.add(RuleFixtures, "the provider has settings, and the fixtures have no Configure to drive them")
	case ok:
		r := c.report.at(overWire)
		_, glued := newMemConn(inspected{Provider: provider, configurer: configurer, r: r, fx: c.fx}, c.fx.glue()...)
		(&queries{reporter: r, fx: c.fx, p: glued}).settings(ctx, glued, configurer)
		_ = glued.Close(ctx)
	}

	// A held source, in a bubble, in the process and through the glue.
	c.deadline(t, inProcess, func() (signals.Provider, func()) { return provider, func() {} })
	c.deadline(t, overWire, func() (signals.Provider, func()) {
		_, held := newMemConn(provider)
		return held, func() { _ = held.Close(ctx) }
	})

	// A live session, through the glue.
	c.live(t, provider, own.catalog)
	return c.violations()
}

// checker is one run of the kit.
type checker struct {
	report *report
	fx     *Fixtures
}

// violations returns what the run found, in an order that does not depend on the order of the checks.
func (c *checker) violations() []Violation {
	c.report.mu.Lock()
	defer c.report.mu.Unlock()
	out := slices.Clone(c.report.list)
	slices.SortStableFunc(out, func(a, b Violation) int {
		return cmp.Or(strings.Compare(string(a.Rule), string(b.Rule)), strings.Compare(a.Over, b.Over),
			strings.Compare(a.Detail, b.Detail))
	})
	return out
}

// live runs the checks of a live session if the catalog says that a signal streams, and holds the provider to what
// the catalog says: a provider that says it streams has an Open, and fixtures that drive it.
func (c *checker) live(t *testing.T, provider signals.Provider, catalog signals.Catalog) {
	r := c.report.at(overWire)
	// The signals that stream, of events and of anything else, which is logs.
	var streams, events []string
	for i := range catalog.Descriptors {
		switch d := &catalog.Descriptors[i]; {
		case !d.Stream:
		case d.Kind == signals.KindEvents:
			events = append(events, d.ID)
		default:
			streams = append(streams, d.ID)
		}
	}
	if len(streams) == 0 && len(events) == 0 {
		return
	}
	if _, isStreamer := provider.(signals.Streamer); !isStreamer {
		r.add(RuleOpen, "the catalog says that a signal streams, and the provider has no Open")
		return
	}
	if len(streams) > 0 {
		switch {
		case c.fx.Stream == nil:
			r.add(RuleFixtures, "the catalog says that a signal streams, and the fixtures have no Stream to drive it")
		case !slices.Contains(streams, c.fx.Stream.Request.Signals[0]):
			r.add(RuleFixtures, "the request of Stream opens a signal that the catalog does not say streams")
		default:
			c.streams(t, provider)
		}
	}
	if len(events) > 0 {
		switch {
		case c.fx.Events == nil:
			r.add(RuleFixtures, "the catalog says that events stream, and the fixtures have no Events to drive them")
		case !slices.Contains(events, c.fx.Events.Request.Signals[0]):
			r.add(RuleFixtures, "the request of Events opens a signal that is not of events that the catalog says stream")
		default:
			c.eventSessions(t, provider)
		}
	}
}
