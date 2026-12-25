package resourcev2

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func done(id string) ActivityItem { return ActivityItem{ID: id, Title: "x", State: ActivityDone} }

// What is only shown never costs the report: a part that is wrong is left out and counted.
func TestAPartThatIsWrongIsLeftOutAndCounted(t *testing.T) {
	long := strings.Repeat("x", maxActivityIDBytes+1)
	for name, item := range map[string]ActivityItem{
		"no ID": done(""), "an ID of no UTF-8": done("\xff"), "an ID that is too long": done(long),
		"an ID twice":          done("good"),
		"a state there is not": {ID: "i", Title: "x", State: "exploded"}, "no state": {ID: "i", Title: "x"},
		"nothing to show": {ID: "\x01", Title: "\x02", State: ActivityDone},
	} {
		got := runPresentation(ActivityRun{Items: []ActivityItem{done("good"), item}}).WithBoundedRun()
		if err := ValidateActivityPresentation(got); err != nil {
			t.Fatalf("%s costs the report: %v", name, err)
		}
		if got.Run == nil || len(got.Run.Items) != 1 || got.Run.Items[0].ID != "good" || got.Run.MoreItems != 1 {
			t.Errorf("%s: %+v", name, got.Run)
		}
	}
}

// A link or a time that is wrong costs only itself.
func TestADetailThatIsWrongCostsOnlyItself(t *testing.T) {
	linked := done("i")
	linked.Resource = &ResourceReference{}
	got := runPresentation(ActivityRun{
		Phases: []ActivityPhase{{ID: "p", Title: "x", State: ActivityDone, Started: "yesterday"}},
		Items:  []ActivityItem{linked},
	}).WithBoundedRun()
	if err := ValidateActivityPresentation(got); err != nil {
		t.Fatal(err)
	}
	if got.Run == nil || got.Run.Phases[0].Started != "" || len(got.Run.Items) != 1 ||
		got.Run.Items[0].Resource != nil {
		t.Fatalf("%+v", got.Run)
	}
}

// Two IDs that are the same in their first bytes are two parts: neither hides the other.
func TestAnIDIsNeverCut(t *testing.T) {
	prefix := strings.Repeat("x", maxActivityIDBytes)
	failed := done(prefix + "b")
	failed.State = ActivityFailed
	got := BoundActivityRun(ActivityRun{Items: []ActivityItem{done(prefix + "a"), failed}})
	if len(got.Items) != 0 || got.MoreItems != 2 {
		t.Fatalf("%d items, %d more", len(got.Items), got.MoreItems)
	}
}

func TestATotalThatIsNotKnownStaysSo(t *testing.T) {
	got := BoundActivityRun(
		ActivityRun{Groups: []ActivityGroup{{ID: "g", Title: "x", State: ActivityFailed, Failed: 3}}},
	)
	if got.Groups[0].Total != 0 || got.Groups[0].Failed != 3 {
		t.Fatalf("%+v", got.Groups[0])
	}
	if err := ValidateActivityPresentation(runPresentation(got)); err != nil {
		t.Fatal(err)
	}
}

func TestTheCountOfWhatIsLeftOutDoesNotWrap(t *testing.T) {
	run := ActivityRun{MoreItems: math.MaxUint32 - 1}
	for i := range MaxActivityItems + 100 {
		run.Items = append(run.Items, done(strings.Repeat("i", i+1)))
	}
	if got := BoundActivityRun(run); got.MoreItems != math.MaxUint32 {
		t.Fatalf("%d more", got.MoreItems)
	}
}

func TestASequenceOfATerminalLeavesNothing(t *testing.T) {
	for _, dirty := range []string{
		"a\x1b]0;title\ab", "a\x1b]0;title\x1b\\b", "a\u009d0;title\u009cb", "a\x1b]8;;https://x\x1b\\b", "a\u009b31mb",
		"a\x1b(Bb", "a\x1bP1$r\x1b\\b", "a\x1bcb",
	} {
		if got := activityLine(dirty, MaxActivityLogLineBytes); got != "ab" {
			t.Errorf("%q leaves %q", dirty, got)
		}
	}
	if got := activityLine("a\x1b]0;no end", MaxActivityLogLineBytes); got != "a" {
		t.Errorf("a sequence without an end leaves %q", got)
	}
}

// A run that a later SDK wrote in another way is none, and the report around it is whole.
func TestARunThatCannotBeReadIsNone(t *testing.T) {
	for name, tc := range map[string]struct {
		run  string
		want bool
	}{
		"another shape": {`{"items":{"i":1}}`, false}, "a count below zero": {`{"moreItems":-1}`, false},
		"nothing":        {`{}`, false},
		"a bad address":  {`{"items":[{"id":"i","title":"x","state":"done","resource":{"address":{"nope":1}}}]}`, false},
		"a later member": {`{"items":[{"id":"i","title":"x","state":"done","later":1}],"more":{}}`, true},
	} {
		var p ActivityPresentation
		if err := json.Unmarshal([]byte(`{"title":"Import","run":`+tc.run+`}`), &p); err != nil {
			t.Fatalf("%s costs the report: %v", name, err)
		}
		p = p.WithReceivedRun()
		if err := ValidateActivityPresentation(p); err != nil {
			t.Fatalf("%s costs the report: %v", name, err)
		}
		if p.Title != "Import" || (p.Run != nil) != tc.want {
			t.Errorf("%s: %+v", name, p.Run)
		}
	}
}
