package resourcev2

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A part was seen, and then a look finds the end "it is there, and nothing was changed". The success must not be lost.
func TestAFoundSuccessIsKept(t *testing.T) {
	for _, effect := range []Effect{EffectSome, EffectAll, EffectUnknown} {
		first := RunEnd{Outcome: Unknown, Effect: effect}
		later := RunEnd{Outcome: Succeeded, Effect: EffectNone, Usable: true}
		if e := first.Joined(later); e.Outcome != Succeeded {
			t.Errorf(
				"unknown/%s, then succeeded/none: %s/%s, usable %v, after 2 looks %v",
				effect,
				e.Outcome,
				e.Effect,
				e.Usable,
				e.Joined(later),
			)
		}
	}
}

// A full list, and then a look that finds the declared, paid object. It must be told.
func TestTheDeclaredObjectIsNotCutAway(t *testing.T) {
	paid := RunObject{Label: "Final snapshot", Change: "created", Effect: "s"}
	many := manyObjects(0, maxObjects)
	first := RunReport{
		End: &RunEnd{
			Outcome:  Succeeded,
			Effect:   EffectAll,
			RunFacts: RunFacts{Objects: append(many[:maxObjects:maxObjects], paid)},
		},
	}.bounded()
	joined := RunEnd{
		Outcome:  Succeeded,
		Effect:   EffectAll,
		RunFacts: RunFacts{Objects: many},
	}.Joined(
		RunEnd{Outcome: Succeeded, Effect: EffectAll, RunFacts: RunFacts{Objects: []RunObject{paid}, Complete: true}},
	)
	for name, e := range map[string]RunEnd{"in one report": *first.End, "joined": joined} {
		found := false
		for _, o := range e.Objects {
			found = found || o.Effect == "s"
		}
		if !found {
			t.Errorf("%s: gone, more %d", name, e.More)
		}
	}
}

func TestNothingIsNotSaidWhereACreatedOneWasCut(t *testing.T) {
	first := RunEnd{Outcome: Failed, Effect: EffectNone, RunFacts: RunFacts{Objects: manyObjects(0, maxObjects)}}
	later := RunEnd{
		Outcome:  Succeeded,
		Effect:   EffectNone,
		RunFacts: RunFacts{Objects: []RunObject{{Label: "Snapshot", Change: "created"}}},
	}
	require.NotEqual(t, EffectNone, first.Joined(later).Effect)
}

// Books of the memory under random work.
func TestTheBooksAreRight(t *testing.T) {
	m := &runMemory{}
	var all sync.WaitGroup
	for i := range 300 {
		all.Go(func() {
			r, _ := m.start(strconv.Itoa(i), [32]byte{})
			m.finish(
				r,
				RunAnswer{Report: &RunReport{End: new(recordEnd(Unknown, EffectSome, "a", 1+i*2000))}},
				true,
				nil,
			)
			for j := range 4 {
				m.settled(r, recordEnd(Unknown, EffectSome, "a", 1+(i*j%300)*2000))
			}
		})
	}
	all.Wait()
	sum := 0
	seen := map[*begunRun]bool{}
	for _, r := range m.records {
		require.False(t, seen[r], "twice")
		seen[r] = true
		require.Positive(t, r.size)
		require.Equal(t, recordSize(r.answer.Report), r.size)
		sum += r.size
	}
	require.Equal(t, sum, m.held)
	require.LessOrEqual(t, m.held, memoryRecords)
	for _, r := range m.begun {
		require.Equal(t, seen[r], r.answer.Report.End.Record != nil)
	}
}

// A run is forgotten while a look for it is out. The look comes back and brings a record.
func TestAForgottenRunHoldsNothing(t *testing.T) {
	m := &runMemory{}
	r, _ := m.start("old", [32]byte{})
	m.finish(r, RunAnswer{Report: &RunReport{End: new(recordEnd(Unknown, EffectSome, "a", 1))}}, true, nil)
	r.ended = time.Now().Add(-2 * memoryAge)
	for i := range memoryLimit {
		m.start(strconv.Itoa(i), [32]byte{})
	}
	require.Nil(t, m.get("old"))
	m.settled(r, recordEnd(Succeeded, EffectAll, "a", 1<<20))
	require.Zero(t, m.held, "a run that nobody can find holds a place in the budget")
}

// First, second and a cancelled first caller at once, with the race detector.
func TestCallersAtOnce(t *testing.T) {
	c, ctx := testController(t, func(context.Context, *testClient, WriteRequest) (RunReport, error) {
		time.Sleep(time.Millisecond)
		return Stored(*recordEnd(Succeeded, EffectAll, "a", 10).Record), nil
	})
	var all sync.WaitGroup
	for i := range 300 {
		w := WriteRequest{WriteHead: testHead()}
		for j := range 3 {
			all.Go(func() {
				call, cancel := context.WithTimeout(ctx, time.Duration(1+(i+j)%3)*time.Millisecond)
				defer cancel()
				a, err := c.Write(call, w)
				if err == nil && (a.Report == nil || a.Report.End.Record == nil) {
					t.Error("no record")
				}
			})
		}
	}
	all.Wait()
}

func TestFactsAreToldInAnyOrder(t *testing.T) {
	e := func(id, label string) SideEffect { return SideEffect{ID: id, Does: "creates", Label: label, Costs: No} }
	facts := CreateFacts{
		Naming:      NamedByPerson,
		Overwrites:  No,
		AnswersOnce: No,
		Effects:     []SideEffect{e("é", "<b>&\u2028"), e("b", "x"), e("B", "\"\\"), e("a", "\ufffd")},
	}
	other := CreateFacts{
		Naming:      NamedByBackend,
		Overwrites:  Yes,
		AnswersOnce: No,
		Effects:     []SideEffect{e("z", "z"), e("b", "x")},
	}
	regs := []Registration[testClient]{{Type: "note", CreateFacts: facts}, {Type: "note", CreateFacts: other}}
	for i := range regs {
		regs[i].Create = func(context.Context, *testClient, WriteRequest) (RunReport, error) { return RunReport{}, nil }
	}
	before := fmt.Sprint(facts.Effects)
	typ := ResourceType{Type: "note"}
	require.NoError(t, declareWrites(&typ, regs))
	require.True(t, told(typ, facts))
	require.True(t, told(typ, other))
	require.Equal(t, before, fmt.Sprint(facts.Effects), "the author's list was sorted in place")
	require.NoError(t, declareWrites(&typ, regs[:1]))
	require.True(t, told(typ, facts))
	require.False(t, told(typ, other))
}
