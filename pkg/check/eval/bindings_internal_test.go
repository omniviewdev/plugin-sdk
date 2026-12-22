package eval

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The values of a history share one budget of nodes, asked before a value is decoded: what follows the value
// that spends it is not read.
func TestAHistoryIsNotDecodedPastItsNodes(t *testing.T) {
	zeros := json.RawMessage("[" + strings.Repeat("0,", 7999) + "0]")
	broken := json.RawMessage("{")
	huge := json.RawMessage("[" + strings.Repeat("0,", 300000) + "0")
	changes := make([]check.HistoryChange, 0, 41)
	versions := make([]check.HistoryVersion, 0, 41)
	for range 40 {
		changes = append(changes, check.HistoryChange{Before: zeros, After: zeros})
		versions = append(versions, check.HistoryVersion{Value: zeros})
	}
	changes = append(changes, check.HistoryChange{Before: broken, After: nil})
	versions = append(versions, check.HistoryVersion{Value: broken})
	history := func(kind check.HistoryKind) check.Binding {
		return check.Binding{History: &check.History{Of: "self", Field: "a", Window: "1h", Kind: kind}}
	}
	for name, row := range map[string]struct {
		kind  check.HistoryKind
		given BindingValue
	}{
		"changes":   {check.HistoryChanges, BindingValue{Changes: changes}},
		"versions":  {check.HistoryVersions, BindingValue{Versions: versions}},
		"one value": {check.HistoryVersions, BindingValue{Versions: []check.HistoryVersion{{Value: huge}}}},
	} {
		if _, fail := convertBinding(history(row.kind), &row.given); fail.reason != check.ReasonOverBudget {
			t.Errorf("%s: %+v", name, fail)
		}
	}
	// The count is that of the values, whatever a text holds.
	text := json.RawMessage(`{"a":[1,[],{},",[{\"",{"b":2}]}`)
	if got := jsonNodes(text); got != 8 {
		t.Errorf("%d nodes", got)
	}
}

// The nodes that hold a related object are counted with its facts, before any list is built.
func TestRelatedNodesAreChargedBeforeTheyAreBuilt(t *testing.T) {
	declaration := check.Binding{Related: &check.Related{
		Follow: []check.Hop{{Rel: "owns", Dir: check.DirectionIn}},
	}}
	for name, size := range map[string]int{"a list": resourcev2.MaxValueNodes - 1, "a list that fits alone": 262138} {
		given := BindingValue{Related: []check.RelatedNode{{Facts: map[string]resourcev2.FactValue{
			"f": resourcev2.StringsFact(make([]string, size)),
		}}}}
		if _, fail := convertBinding(declaration, &given); fail.reason != check.ReasonOverBudget {
			t.Errorf("%s: %+v", name, fail)
		}
	}
}

func TestNothingIsReadAfterABodyReadThatCancels(t *testing.T) {
	data := widgetCheck()
	data.Needs = []check.Need{check.NeedBody}
	data.Bind = map[string]check.Binding{"a": {Detector: &check.Detector{Name: "d"}}}
	data.When = `self.body.x == 1 && self.facts.first == "x" && a`
	p, _ := load(t, data).Program(Env{})
	ctx, cancel := context.WithCancel(context.Background())
	facts := &countingFacts{facts: facts{"first": text("x")}, asked: map[string]int{}}
	reader := &cancellingReader{cancel: cancel, asked: nil}
	b := newBinding(passthrough{})
	b.reset(Subject{
		Source: nil, Sensitive: false, Facts: facts, Bindings: reader,
		Body: func(context.Context) (resourcev2.Value, error) {
			cancel()
			return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}}, nil
		},
	})
	_, _, err := b.evaluate(ctx, p, request{params: nil, now: epoch(), fired: nil}, nil)
	if !errors.Is(err, context.Canceled) || len(facts.asked) != 0 || len(reader.asked) != 0 {
		t.Fatalf("facts %v, bindings %v, %v", facts.asked, reader.asked, err)
	}
}

// A read is looked for in a set, so that an expression of a thousand reads is not searched a thousand times over.
func TestTheReadsOfAFieldAreHeldOnce(t *testing.T) {
	reads := make([]factRead, 1000)
	for i := range reads {
		reads[i].name = "f" + strconv.Itoa(i)
	}
	var list readList
	list.add("when", reads)
	list.add("when", reads)
	if len(list.reads) != len(reads) || len(list.seen) != len(reads) || list.reads[999].name != "f999" {
		t.Errorf("%d reads, %d in the set", len(list.reads), len(list.seen))
	}
}

// cancellingReader ends the context of the evaluation as it answers, and records what it was asked.
type cancellingReader struct {
	cancel context.CancelFunc
	asked  []string
}

func (c *cancellingReader) Binding(_ context.Context, _ *Subject, r BindingRequest) (BindingValue, error) {
	c.asked = append(c.asked, r.Name)
	c.cancel()
	return BindingValue{Count: 1}, nil
}

func TestNothingIsReadOrConvertedAfterACancellation(t *testing.T) {
	count := check.Binding{History: &check.History{Of: "self", Field: "a", Window: "1h", Kind: check.HistoryCount}}
	data := widgetCheck()
	data.Bind = map[string]check.Binding{"a": count, "b": count}
	data.When = "a > 0"
	data.Bind["b"] = check.Binding{Detector: &check.Detector{Name: "d"}}
	p, _ := load(t, data).Program(Env{})
	ctx, cancel := context.WithCancel(context.Background())
	reader := &cancellingReader{cancel: cancel, asked: nil}
	b := newBinding(passthrough{})
	b.reset(Subject{Source: nil, Sensitive: false, Facts: nil, Body: nil, Bindings: reader})
	_, _, err := b.evaluate(ctx, p, request{params: nil, now: epoch(), fired: nil}, nil)
	if !errors.Is(err, context.Canceled) || len(reader.asked) != 1 || len(b.act.bound) != 0 {
		t.Fatalf("asked %v, converted %d, %v", reader.asked, len(b.act.bound), err)
	}

	// The same for a fact: the value is dropped and no other is read.
	data = widgetCheck()
	data.When = `self.facts.first == "x" && self.facts.second == "x"`
	p, _ = load(t, data).Program(Env{})
	ctx, cancel = context.WithCancel(context.Background())
	two := facts{"first": text("x"), "second": text("x")}
	b.reset(Subject{
		Source: nil, Sensitive: false, Facts: cancellingFacts{two, cancel}, Body: nil, Bindings: nil,
	})
	_, _, err = b.evaluate(ctx, p, request{params: nil, now: epoch(), fired: nil}, nil)
	if !errors.Is(err, context.Canceled) || len(b.facts) != 0 || len(b.absent) != 0 {
		t.Fatalf("facts %v, absent %v, %v", b.facts, b.absent, err)
	}
}
