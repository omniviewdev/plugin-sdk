package resourcev2

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func recordEnd(o Outcome, e Effect, id string, bytes int) RunEnd {
	r := Record{
		Reference: ResourceReference{
			Address: ResourceAddress{Provider: "p", Authority: "h", Type: "note", ID: id},
		}, Representation: Representation{ID: "native", Revision: "1"},
		Coverage: Coverage{
			Kind: "complete",
		}, Body: Value{Kind: "map", Map: map[string]Value{"x": {Kind: "string", String: strings.Repeat("x", bytes)}}},
	}
	return RunEnd{Outcome: o, Effect: e, RunFacts: RunFacts{Record: &r, Reference: &r.Reference}}
}

func manyObjects(from, n int) []RunObject {
	var out []RunObject
	for i := range n {
		out = append(
			out,
			RunObject{
				Label: "x",
				Reference: &ResourceReference{
					Address: ResourceAddress{Provider: "p", Authority: "h", Type: "note", ID: strconv.Itoa(from + i)},
				},
			},
		)
	}
	return out
}

// A look can replace a small record with a large one, and a record with none.
func TestTheBudgetCountsTheRecordThatIsKept(t *testing.T) {
	m := &runMemory{}
	r, _ := m.start("a", [32]byte{})
	m.finish(r, RunAnswer{Report: &RunReport{End: new(recordEnd(Unknown, EffectSome, "guess", 1))}}, true, nil)
	m.settled(r, recordEnd(Unknown, EffectSome, "guess", 100<<10))
	require.Greater(t, m.held, 100<<10)
	require.Len(t, m.records, 1)
	found := recordEnd(Succeeded, EffectAll, "found", 1)
	found.Record = nil
	m.settled(r, found)
	require.Zero(t, m.held)
	require.Empty(t, m.records)
}

// Creates that end at the same time, each with a record of half the budget.
func TestAWaitingCallerGetsItsRecord(t *testing.T) {
	const callers = 6
	in, out := make(chan struct{}, callers), make(chan struct{})
	c, ctx := testController(t, func(context.Context, *testClient, WriteRequest) (RunReport, error) {
		in <- struct{}{}
		<-out
		end := recordEnd(Succeeded, EffectAll, "a", 4<<20)
		return Finished(end), nil
	})
	c.runs.held = memoryRecords // Another record holds it all: each one that comes pushes out the one before it.
	c.runs.records = []*begunRun{{size: memoryRecords, answer: RunAnswer{Report: &RunReport{End: &RunEnd{}}}}}
	got := make(chan RunAnswer, callers)
	for range callers {
		go func() {
			a, _ := c.Write(ctx, WriteRequest{WriteHead: testHead()})
			got <- a
		}()
	}
	for range callers {
		<-in
	}
	close(out)
	for range callers {
		a := <-got
		require.NotNil(t, a.Report)
		require.NotNil(t, a.Report.End.Record)
	}
}

func TestObjectsAreBounded(t *testing.T) {
	first := RunReport{
		End: &RunEnd{
			Outcome:  Unknown,
			Effect:   EffectSome,
			RunFacts: RunFacts{Objects: manyObjects(0, maxObjects+5), Complete: true},
		},
	}.bounded()
	require.Len(t, first.End.Objects, maxObjects)
	require.EqualValues(t, 5, first.End.More)
	require.False(t, first.End.Complete)
	seen := CannotTell(manyObjects(0, maxObjects+5)...).bounded()
	require.Len(t, seen.Cannot.Seen, maxObjects)
	// Each look brings the same others again.
	end := *first.End
	for range 3 {
		end = end.Joined(
			RunEnd{
				Outcome:  Unknown,
				Effect:   EffectSome,
				RunFacts: RunFacts{Objects: manyObjects(maxObjects, 7), Complete: true},
			},
		)
		require.Len(t, end.Objects, maxObjects)
		require.EqualValues(t, 7, end.More)
		require.False(t, end.Complete)
	}
}

func TestADigestTellsEachInput(t *testing.T) {
	head := testHead()
	in := func(r string) WriteRequest { // JSON writes six bytes for each of these, which is over the limit of its encoder.
		return WriteRequest{
			WriteHead: head,
			Input: Value{
				Kind: "map",
				Map:  map[string]Value{"a": {Kind: "string", String: strings.Repeat(r, 6<<20)}},
			},
		}
	}
	require.NoError(t, ValidateValue(in("<").Input))
	require.NotEqual(t, in("<").digest(), in(">").digest())
	first, second := in("<"), in("<")
	require.Equal(t, first.digest(), second.digest())
}

// "It was there already", and then a look that is not sure of the end.
func TestAVagueLookTakesNoSuccessBack(t *testing.T) {
	first := RunEnd{Outcome: Succeeded, Effect: EffectNone}
	for _, later := range []RunEnd{{Outcome: Unknown, Effect: EffectSome}, {Outcome: Failed, Effect: EffectSome}} {
		joined := first.Joined(later)
		require.Equal(t, Succeeded, joined.Outcome, "after %v", later)
		require.Equal(t, EffectNone, joined.Effect, "after %v", later)
	}
}
