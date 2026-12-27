package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/ext"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A message of thousands of placeholders is never written much past its cap.
func TestAMessageIsNotBuiltPastItsCap(t *testing.T) {
	data := widgetCheck()
	data.When = "true"
	data.Evidence = map[string]string{"x": "self.facts.long"}
	data.Message = strings.Repeat("{evidence.x}{self.facts.long}", 2000)
	p, _ := load(t, data).Program(Env{})
	b := newBinding(passthrough{})
	b.reset(widget(facts{"long": text(strings.Repeat("é", 1000))}))
	out, spent, err := b.evaluate(context.Background(), p, request{params: nil, now: epoch(), fired: nil}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var written strings.Builder
	b.meter = meter{spent: 0}
	b.render(context.Background(), p.segments, out[0].Result.Evidence, &written)
	if written.Len() > check.MaxMessageBytes+1 {
		t.Fatalf("%d bytes written", written.Len())
	}
	// Every placeholder that reads the subject still runs, so the cost is that of the whole message.
	if b.meter.spent < 2000 || spent < b.meter.spent {
		t.Fatalf("cost %d, of the message %d", spent, b.meter.spent)
	}
	if got := out[0].Result.Message; len(got) > check.MaxMessageBytes || !strings.HasSuffix(got, ellipsis) {
		t.Fatalf("message of %d bytes", len(got))
	}
}

func TestReleaseForgetsTheKeysAndTheBuffer(t *testing.T) {
	data := eachCheck()
	data.When = "true"
	data.Evidence = map[string]string{"x": "p"}
	p, _ := load(t, data).Program(Env{})
	b := newBinding(passthrough{})
	b.reset(pods("secret-one", "secret-two"))
	if _, _, err := b.evaluate(context.Background(), p, request{params: nil, now: epoch(), fired: nil}, nil); err != nil {
		t.Fatal(err)
	}
	b.release()
	if len(b.keys) != 0 || len(b.json) != 0 || bytes.Contains(b.json[:cap(b.json)], []byte("secret")) {
		t.Fatalf("held after release: %d keys, %q", len(b.keys), b.json[:cap(b.json)])
	}
}

// The prefilter says what CEL would, and counts what it decided.
func TestPrefilterGivesTheResultOfTheProgram(t *testing.T) {
	rows := []struct {
		predicate string
		anchored  bool
	}{
		{`self.facts.status == "failed"`, true},
		{`"failed" == self.facts.status`, true},
		{`self.facts.status in ["failed", "degraded"]`, true},
		{`has(self.facts.score) && self.facts.score > 50`, true},
		{`self.facts.status == "failed" && self.facts.score > 50`, true},
		{`self.facts.score > 50 && self.facts.status in ["failed"]`, true},
		{`self.facts["status"] == "failed" && has(self.facts.score)`, true},
		{`self.facts.status == "failed" || self.facts.score > 50`, false},
		{`self.facts.status != "failed"`, false},
		{`self.facts.status == params.wanted`, false},
		{`self.facts.status.startsWith("fail") && self.facts.score > 50`, false},
	}
	for _, row := range rows {
		data := widgetCheck()
		data.When = row.predicate
		data.Params = map[string]check.Param{"wanted": {
			Schema: action.SchemaProperty{Type: action.SchemaString}, Default: json.RawMessage(`"failed"`),
		}}
		c := load(t, data)
		p, _ := c.Program(Env{})
		anchors := c.anchors
		r := request{params: c.params.defaults, now: epoch(), fired: nil}
		var decided, counted uint64
		for _, f := range factCombinations() {
			judge := func(with []Anchor) check.Result {
				c.anchors = with
				b := newBinding(passthrough{})
				b.reset(widget(f))
				out, _, err := b.evaluate(context.Background(), p, r, nil)
				if err != nil {
					t.Fatal(err)
				}
				counted += b.takePrefiltered()
				return out[0].Result
			}
			with, without := judge(anchors), judge(nil)
			if with.Outcome != without.Outcome || with.Reason != without.Reason || with.Detail != without.Detail {
				t.Fatalf("%s on %v: the prefilter gives %s/%s, the program %s/%s", row.predicate, f,
					with.Outcome, with.Reason, without.Outcome, without.Reason)
			}
			if with.Cost == 0 && without.Outcome == check.OutcomeClear {
				decided++
			}
		}
		if (len(anchors) > 0) != row.anchored || row.anchored != (decided > 0) || counted != decided {
			t.Fatalf("%s: anchors %v, %d decided without CEL, %d counted", row.predicate, anchors, decided, counted)
		}
	}
}

// factCombinations is every combination of a status that is a text, another text, a number or absent with a
// score that is a number, another number, a text or absent.
func factCombinations() []facts {
	statuses := []resourcev2.FactValue{text("failed"), text("ok"), resourcev2.NumberFact(3), {}}
	scores := []resourcev2.FactValue{resourcev2.NumberFact(70), resourcev2.NumberFact(10), text("high"), {}}
	var all []facts
	for _, status := range statuses {
		for _, score := range scores {
			f := facts{}
			if status.Kind() != "" {
				f["status"] = status
			}
			if score.Kind() != "" {
				f["score"] = score
			}
			all = append(all, f)
		}
	}
	return all
}

type typedStatus struct {
	Name         string `cel:"name"`
	RestartCount int64  `cel:"restartCount"`
}

type typedBody struct {
	ContainerStatuses []typedStatus `cel:"containerStatuses"`
}

// An element of a list that the body types is checked against that type.
func TestAnElementOfATypedBodyHasItsType(t *testing.T) {
	env := Env{Body: &Body{
		Options: []cel.EnvOption{
			ext.NativeTypes(reflect.TypeFor[typedBody](), ext.ParseStructTags(true)),
			cel.Variable(resourceVar, cel.ObjectType("eval.typedBody")),
		},
		ContentKey: "typed",
	}}
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Each = &check.Each{In: "self.body.containerStatuses", As: "c", Key: "", Part: "container"}
	data.When = `c.restartCount > 3`
	if _, issues := load(t, data).Program(env); len(issues) != 0 {
		t.Fatal(issues)
	}
	data.When = `c.restartCounts > 3`
	_, issues := load(t, data).Program(env)
	if len(issues) != 1 || issues[0].Field != "when" || !strings.HasPrefix(issues[0].Message, "undefined field") {
		t.Fatalf("issues = %v", issues)
	}
}

// A value is followed 32 levels down and no further. CEL measures a value 5 levels deep, but it remembers the
// size of each list once measured, so a literal that is built level by level reaches the encoder.
func TestEvidenceHasADepthCap(t *testing.T) {
	var value ref.Val = types.Int(1)
	for depth := 1; depth <= 40; depth++ {
		value = types.NewRefValList(types.DefaultTypeAdapter, []ref.Val{value})
		_, err := encodeJSON(nil, value, MaxEvidenceBytes)
		if want := depth > 32; errors.Is(err, errUnrepresentable) != want {
			t.Fatalf("depth %d: %v", depth, err)
		}
	}
}

// Evidence that a literal nests deeper than the cap has no JSON form.
func TestANestedLiteralReachesTheDepthCap(t *testing.T) {
	data := widgetCheck()
	data.When = "true"
	data.Evidence = map[string]string{
		"x": strings.Repeat("[", maxJSONDepth+1) + "self.facts.n" + strings.Repeat("]", maxJSONDepth+1),
	}
	got := evaluate(t, load(t, data), widget(facts{"n": resourcev2.NumberFact(1)})).Evidence[0]
	if got.Reason != check.ReasonInvalid || got.Value != nil {
		t.Fatalf("%+v", got)
	}
}

// seen records what a Redactor is given of a subject.
type seen struct {
	source    any
	sensitive bool
}

func (s *seen) Redact(_ context.Context, subject *Subject, _ string, v json.RawMessage) (json.RawMessage, error) {
	s.source, s.sensitive = subject.Source, subject.Sensitive
	return v, nil
}

func TestTheRedactorIsGivenTheSubject(t *testing.T) {
	data := widgetCheck()
	data.When = "true"
	data.Evidence = map[string]string{"x": `"y"`}
	p, _ := load(t, data).Program(Env{})
	redactor := &seen{source: nil, sensitive: false}
	b := newBinding(redactor)
	b.reset(Subject{Source: "the-source", Sensitive: true, Facts: nil, Body: nil})
	if _, _, err := b.evaluate(context.Background(), p, request{params: nil, now: epoch(), fired: nil}, nil); err != nil {
		t.Fatal(err)
	}
	if redactor.source != "the-source" || !redactor.sensitive {
		t.Fatalf("given %v, %v", redactor.source, redactor.sensitive)
	}
}

// A body is held to the rule of the protocol before it is converted.
func TestABodyIsAdmittedByTheRuleOfTheProtocol(t *testing.T) {
	epoch := resourcev2.Value{Kind: "timestamp", Timestamp: "1970-01-01T00:00:00Z"}
	fits := []resourcev2.Value{{Kind: "string", String: strings.Repeat("s", resourcev2.MaxDocumentBytes-100)}}
	for range 8 {
		fits = append(fits, epoch)
	}
	for _, row := range []struct {
		name  string
		value resourcev2.Value
		want  failure
	}{
		{"a list that fits the wire", resourcev2.Value{Kind: "list", List: fits}, noFailure()},
		{
			"a string of the byte limit, over it once framed",
			resourcev2.Value{Kind: "string", String: strings.Repeat("s", resourcev2.MaxDocumentBytes)},
			failure{reason: check.ReasonOverBudget, detail: detailBodySize},
		},
		{
			"a kind of a megabyte", resourcev2.Value{Kind: strings.Repeat("k", 1<<20)},
			failure{reason: check.ReasonInvalid, detail: detailBodyValue},
		},
		{
			"a payload of another kind", resourcev2.Value{Kind: "null", String: "x"},
			failure{reason: check.ReasonInvalid, detail: detailBodyValue},
		},
	} {
		if got := admitBody(row.value); got != row.want {
			t.Errorf("%s: %+v, want %+v", row.name, got, row.want)
		}
	}
}

// cancellingFacts ends the context of the evaluation when a fact is read.
type cancellingFacts struct {
	facts

	cancel context.CancelFunc
}

func (c cancellingFacts) Lookup(name string) (resourcev2.FactValue, bool) {
	c.cancel()
	return c.facts.Lookup(name)
}

// A context that ends while the facts are read gives no verdict, whichever way the evaluation returns.
func TestAContextThatEndsInPreparationGivesNoVerdict(t *testing.T) {
	prefiltered := widgetCheck()
	missing := widgetCheck()
	missing.When = `self.facts.other == "x"`
	tooLong := eachCheck()
	list := make([]string, MaxEachElements+1)
	for name, row := range map[string]struct {
		data  check.Check
		facts facts
	}{
		"decided by an anchor":     {prefiltered, facts{"status": text("ok")}},
		"a fact is absent":         {missing, facts{}},
		"the list of each is long": {tooLong, facts{"pods": resourcev2.StringsFact(list)}},
	} {
		p, _ := load(t, row.data).Program(Env{})
		ctx, cancel := context.WithCancel(context.Background())
		b := newBinding(passthrough{})
		b.reset(Subject{Source: nil, Sensitive: false, Facts: cancellingFacts{row.facts, cancel}, Body: nil})
		out, spent, err := b.evaluate(ctx, p, request{params: nil, now: epoch(), fired: nil}, nil)
		if !errors.Is(err, context.Canceled) || len(out) != 0 || spent != 0 || b.takePrefiltered() != 0 {
			t.Errorf("%s: %d results, %d units, %v", name, len(out), spent, err)
		}
	}
}

// A body read that fails because its context ended is not remembered.
func TestACancelledBodyReadIsReadAgain(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.When = "self.body.ok"
	p, _ := load(t, data).Program(Env{})
	ctx, cancel := context.WithCancel(context.Background())
	subject := widget(nil)
	subject.Body = func(got context.Context) (resourcev2.Value, error) {
		cancel()
		if err := got.Err(); err != nil {
			return resourcev2.Value{}, err
		}
		return vObject(map[string]resourcev2.Value{"ok": {Kind: "bool", Bool: true}}), nil
	}
	b := newBinding(passthrough{})
	b.reset(subject)
	r := request{params: nil, now: epoch(), fired: nil}
	if _, _, err := b.evaluate(ctx, p, r, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	out, _, err := b.evaluate(context.Background(), p, r, nil)
	if err != nil || out[0].Result.Outcome != check.OutcomeFire {
		t.Fatalf("%+v, %v", out, err)
	}
}
