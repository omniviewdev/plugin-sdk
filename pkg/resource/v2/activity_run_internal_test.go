package resourcev2

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func runPresentation(run ActivityRun) ActivityPresentation {
	return ActivityPresentation{Title: "Upgrade shop", Run: &run}
}

func encodedSize(t *testing.T, v any) int {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

// A release of 30 workloads with 40 Pods each keeps every workload, and at least one Pod of each.
func TestBoundActivityRunKeepsEveryGroup(t *testing.T) {
	var run ActivityRun
	for g := range 30 {
		group := fmt.Sprintf("group-%d", g)
		run.Groups = append(run.Groups, ActivityGroup{ID: group, Title: group, State: ActivityRunning, Total: 40})
		for i := range 40 {
			state := ActivityDone
			if i == 39 {
				state = ActivityFailed
			}
			run.Items = append(
				run.Items,
				ActivityItem{ID: fmt.Sprintf("%s/%d", group, i), Group: group, Title: "pod", State: state},
			)
		}
	}
	got := BoundActivityRun(run)
	if len(got.Groups) != 30 || len(got.Items) != MaxActivityItems || got.MoreItems != 30*40-MaxActivityItems {
		t.Fatalf("kept %d groups, %d items, %d more", len(got.Groups), len(got.Items), got.MoreItems)
	}
	failed := map[string]bool{}
	for _, item := range got.Items {
		if item.State == ActivityFailed {
			failed[item.Group] = true
		}
	}
	if len(failed) != 30 {
		t.Fatalf("the failed item of %d groups is left, want 30", len(failed))
	}
	if err := ValidateActivityPresentation(runPresentation(got)); err != nil {
		t.Fatal(err)
	}
}

// What is left keeps the order it was sent in, so nothing moves on the screen when a state changes.
func TestBoundActivityRunKeepsTheOrder(t *testing.T) {
	run := ActivityRun{}
	for i := range MaxActivityItems + 1 {
		run.Items = append(run.Items, ActivityItem{ID: fmt.Sprintf("%03d", i), Title: "x", State: ActivityDone})
	}
	run.Items[MaxActivityItems].State = ActivityBlocked
	got := BoundActivityRun(run)
	for i := 1; i < len(got.Items); i++ {
		if got.Items[i-1].ID >= got.Items[i].ID {
			t.Fatalf("item %s comes before %s", got.Items[i-1].ID, got.Items[i].ID)
		}
	}
	if got.Items[len(got.Items)-1].State != ActivityBlocked {
		t.Fatal("the blocked item was cut and a done one kept")
	}
}

func TestBoundActivityRunFitsItsBytes(t *testing.T) {
	long := strings.Repeat("é<\"", 4096)
	run := ActivityRun{}
	for i := range 300 {
		id := strconv.Itoa(i)
		run.Phases = append(run.Phases, ActivityPhase{ID: id, Title: long, State: ActivityDone, Reason: long})
		run.Groups = append(
			run.Groups,
			ActivityGroup{ID: id, Title: long, Kind: long, State: ActivityFailed, Reason: long},
		)
		run.Items = append(
			run.Items,
			ActivityItem{ID: id, Group: id, Title: long, State: ActivityFailed, Reason: long, Message: long},
		)
		run.Log = append(run.Log, long)
	}
	got := BoundActivityRun(run)
	if size := encodedSize(t, got); size > MaxActivityRunBytes {
		t.Fatalf("%d bytes, want at most %d", size, MaxActivityRunBytes)
	}
	if len(got.Phases) == 0 || len(got.Groups) == 0 || len(got.Items) == 0 || len(got.Log) == 0 {
		t.Fatalf(
			"one part took the room of another: %d phases, %d groups, %d items, %d lines",
			len(got.Phases),
			len(got.Groups),
			len(got.Items),
			len(got.Log),
		)
	}
	if err := ValidateActivityPresentation(runPresentation(got)); err != nil {
		t.Fatal(err)
	}
	if again := BoundActivityRun(got); !reflect.DeepEqual(again, got) {
		t.Fatal("a bounded run changes when it is bounded again")
	}
}

// The text of a plugin is one line of characters a person can see: it cannot colour, hide, reorder or overwrite.
func TestBoundActivityRunCleansText(t *testing.T) {
	dirty := "a\x1b[31mred\x1b[0m\r\nb\u202ec\u200bd\x00\xff\te"
	const clean = "ared bcd\uFFFD e"
	got := BoundActivityRun(ActivityRun{
		Phases: []ActivityPhase{{ID: "p", Title: dirty, State: ActivityDone, Reason: dirty}},
		Groups: []ActivityGroup{{ID: "g", Title: dirty, Kind: dirty, State: ActivityDone, Reason: dirty}},
		Items:  []ActivityItem{{ID: "i", Title: dirty, State: ActivityDone, Reason: dirty, Message: dirty}},
		Log:    []string{dirty},
	})
	for name, text := range map[string]string{
		"phase title": got.Phases[0].Title, "phase reason": got.Phases[0].Reason, "group title": got.Groups[0].Title,
		"group kind": got.Groups[0].Kind, "group reason": got.Groups[0].Reason, "item title": got.Items[0].Title,
		"item reason": got.Items[0].Reason, "item message": got.Items[0].Message, "log": got.Log[0],
	} {
		if text != clean {
			t.Errorf("%s is %q, want %q", name, text, clean)
		}
	}
}

func TestBoundActivityRunRepairsWhatDataCanBreak(t *testing.T) {
	got := BoundActivityRun(ActivityRun{
		Groups: []ActivityGroup{
			{ID: "g", State: ActivityRunning, Done: 5, Failed: 2, Total: 4},
			{ID: "g", Title: "twice", State: ActivityDone},
		},
		Items: []ActivityItem{
			{ID: "i", Group: "gone", State: ActivityDone}, {ID: "i", Title: "twice", State: ActivityDone},
		},
	})
	if len(got.Groups) != 1 || got.Groups[0].Title != "g" || got.Groups[0].Total != 0 || got.MoreGroups != 1 {
		t.Errorf("groups %+v", got.Groups)
	}
	if len(got.Items) != 1 || got.Items[0].Title != "i" || got.Items[0].Group != "" || got.MoreItems != 1 {
		t.Errorf("items %+v", got.Items)
	}
}

// The caller keeps its own run: a producer reuses and changes it between reports.
func TestBoundActivityRunDoesNotTouchItsInput(t *testing.T) {
	reference := ResourceReference{Address: ResourceAddress{Provider: "k8s", Authority: "a", Type: "pods", ID: "x"}}
	run := ActivityRun{
		Items: []ActivityItem{{ID: "i", Title: "a\tb", State: ActivityDone, Resource: &reference}},
		Log:   []string{"a\tb"},
	}
	got := BoundActivityRun(run)
	if run.Items[0].Title != "a\tb" || run.Log[0] != "a\tb" {
		t.Fatal("the input was changed")
	}
	reference.Address.ID = "y"
	run.Items[0].State = ActivityFailed
	if got.Items[0].Resource.Address.ID != "x" || got.Items[0].State != ActivityDone {
		t.Fatal("the bounded run shares memory with the input")
	}
}

func TestActivityRunIsRefused(t *testing.T) {
	const done = ActivityDone
	item := ActivityItem{ID: "i", Title: "x", State: done}
	nowhere := &ResourceReference{}
	many := make([]string, MaxActivityLogLines+1)
	for name, run := range map[string]ActivityRun{
		"a state it does not know":   {Phases: []ActivityPhase{{ID: "p", Title: "x", State: "exploded"}}},
		"no state":                   {Items: []ActivityItem{{ID: "i", Title: "x"}}},
		"a phase without an ID":      {Phases: []ActivityPhase{{Title: "x", State: done}}},
		"an item twice":              {Items: []ActivityItem{item, item}},
		"a group of no phase":        {Groups: []ActivityGroup{{ID: "g", Phase: "p", Title: "x", State: done}}},
		"an item of no group":        {Items: []ActivityItem{{ID: "i", Group: "g", Title: "x", State: done}}},
		"more done than there is":    {Groups: []ActivityGroup{{ID: "g", Title: "x", State: done, Done: 2, Total: 1}}},
		"a time that is none":        {Phases: []ActivityPhase{{ID: "p", Title: "x", State: done, Started: "yesterday"}}},
		"too many lines":             {Log: many},
		"a line that is two":         {Log: []string{"a\nb"}},
		"a colour":                   {Items: []ActivityItem{{ID: "i", Title: "\x1b[31mx", State: done}}},
		"a resource with no address": {Items: []ActivityItem{{ID: "i", Title: "x", State: done, Resource: nowhere}}},
	} {
		if err := ValidateActivityPresentation(runPresentation(run)); err == nil {
			t.Errorf("%s was admitted", name)
		}
	}
}

// A presentation that was admitted before keeps its room: the run takes only what is left.
func TestARunNeverMakesAnAdmittedPresentationTooLarge(t *testing.T) {
	p := ActivityPresentation{Title: "x", Details: strings.Repeat("\x01", 21000)}
	if err := ValidateActivityPresentation(p); err != nil {
		t.Fatal(err)
	}
	for range MaxActivityLogLines {
		if p.Run == nil {
			p.Run = &ActivityRun{}
		}
		p.Run.Log = append(p.Run.Log, strings.Repeat("y", MaxActivityLogLineBytes))
	}
	if err := ValidateActivityPresentation(p.WithBoundedRun()); err != nil {
		t.Fatal(err)
	}
}

// An upgrade that rolls back works on the same workloads twice.
func TestAGroupKeepsItsPhaseAndLosesOneThereIsNot(t *testing.T) {
	got := BoundActivityRun(ActivityRun{
		Phases: []ActivityPhase{{ID: "upgrade", State: ActivityFailed}, {ID: "rollback", State: ActivityRunning}},
		Groups: []ActivityGroup{
			{ID: "1", Phase: "upgrade", State: ActivityFailed, Message: "attempt\t2 of 3"},
			{ID: "2", Phase: "rollback", State: ActivityUnknown}, {ID: "3", Phase: "none", State: ActivityDone},
		},
	})
	phases := []string{got.Groups[0].Phase, got.Groups[1].Phase, got.Groups[2].Phase}
	if !slices.Equal(phases, []string{"upgrade", "rollback", ""}) || got.Groups[0].Message != "attempt 2 of 3" {
		t.Fatalf("%+v", got.Groups)
	}
	if err := ValidateActivityPresentation(runPresentation(got)); err != nil {
		t.Fatal(err)
	}
}

// Work whose request got no answer is as telling as what failed: it is not what a full run loses.
func TestAnUnknownItemIsKeptBeforeOneThatIsDone(t *testing.T) {
	var run ActivityRun
	for i := range MaxActivityItems {
		run.Items = append(run.Items, ActivityItem{ID: strconv.Itoa(i), State: ActivityDone})
	}
	run.Items = append(run.Items, ActivityItem{ID: "asked", State: ActivityUnknown})
	got := BoundActivityRun(run)
	if last := got.Items[len(got.Items)-1]; last.ID != "asked" {
		t.Fatalf("the last item is %+v", last)
	}
}

// A state of a later SDK does not cost an older host the report. No state at all is a mistake in any version.
func TestAHostReadsAStateItDoesNotKnowAsUnknown(t *testing.T) {
	run := ActivityRun{
		Phases: []ActivityPhase{{ID: "p", Title: "x", State: "paused"}},
		Groups: []ActivityGroup{{ID: "g", Title: "x", State: "paused"}},
		Items:  []ActivityItem{{ID: "i", Title: "x", State: "paused"}, {ID: "j", Title: "x", State: ActivityDone}},
	}
	p := runPresentation(run)
	if ValidateActivityPresentation(p) == nil {
		t.Fatal("the plugin's side admits a state there is not")
	}
	got := p.WithReceivedRun()
	if err := ValidateActivityPresentation(got); err != nil {
		t.Fatal(err)
	}
	if got.Run.Phases[0].State != ActivityUnknown || got.Run.Groups[0].State != ActivityUnknown ||
		got.Run.Items[0].State != ActivityUnknown || got.Run.Items[1].State != ActivityDone {
		t.Fatalf("%+v", got.Run)
	}
	if run.Items[0].State != "paused" {
		t.Fatal("the input was changed")
	}
	run.Items[0].State = ""
	if got = runPresentation(run).WithReceivedRun(); len(got.Run.Items) != 1 || got.Run.MoreItems != 1 {
		t.Fatalf("an item without a state: %+v", got.Run)
	}
}
