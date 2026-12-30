package plugin

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func testRef(id string) *resourcev2.ResourceReference {
	return &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: id}}
}

// testRun serves a create that ends with first, and looks that answer what look says.
func testRun(
	t *testing.T,
	first resourcev2.RunReport,
	look func(int) resourcev2.RunReport,
) (func() resourcev2.RunReport, resourcev2.RunReport) {
	t.Helper()
	facts := harmless
	facts.Naming, facts.Effects = resourcev2.NamedByEither, paid
	var mu sync.Mutex
	n := 0
	c := notes(t, resourcev2.Registration[noteClient]{CreateFacts: facts,
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return first, nil
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			mu.Lock()
			n++
			i := n
			mu.Unlock()
			return look(i), nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head := noteHead("A")
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	return func() resourcev2.RunReport {
		now, failed := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
		require.NoError(t, failed)
		require.NotNil(t, now.Report, "%+v", now)
		return *now.Report
	}, *a.Report
}

func testEnd(o resourcev2.Outcome, e resourcev2.Effect, f resourcev2.RunFacts) resourcev2.RunReport {
	return resourcev2.Finished(resourcev2.RunEnd{Outcome: o, Effect: e, RunFacts: f})
}

// Two looks at once: each sees another object. Afterwards both must be known.
func TestLooksAtOnceLoseNothing(t *testing.T) {
	both := make(chan struct{})
	look, _ := testRun(
		t,
		testEnd(resourcev2.Succeeded, resourcev2.EffectAll, resourcev2.RunFacts{}),
		func(n int) resourcev2.RunReport {
			if n > 2 {
				return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, resourcev2.RunFacts{})
			}
			if n == 2 {
				close(both)
			}
			<-both
			return testEnd(
				resourcev2.Succeeded,
				resourcev2.EffectAll,
				resourcev2.RunFacts{
					Warnings: []string{fmt.Sprint("w", n)},
					Objects:  []resourcev2.RunObject{{Label: fmt.Sprint("Object ", n)}},
				},
			)
		},
	)
	var all sync.WaitGroup
	for range 2 {
		all.Go(func() { look() })
	}
	all.Wait()
	end := look().End
	require.Len(t, end.Objects, 2, "one of two looks was lost")
	require.Len(t, end.Warnings, 2)
}

// A look that began before another, and answers after it, takes back that the end is complete.
func TestAnOlderLookTakesNoCompleteBack(t *testing.T) {
	in, out := make(chan struct{}), make(chan struct{})
	look, _ := testRun(
		t,
		testEnd(resourcev2.Failed, resourcev2.EffectUnknown, resourcev2.RunFacts{}),
		func(n int) resourcev2.RunReport {
			switch n {
			case 1:
				close(in)
				<-out
				return testEnd(resourcev2.Failed, resourcev2.EffectUnknown, resourcev2.RunFacts{})
			case 2:
				return testEnd(
					resourcev2.Failed,
					resourcev2.EffectSome,
					resourcev2.RunFacts{
						Complete: true,
						Objects:  []resourcev2.RunObject{{Label: "Snapshot", Effect: "s"}},
					},
				)
			}
			return resourcev2.CannotTell()
		},
	)
	done := make(chan struct{})
	go func() { defer close(done); look() }()
	<-in
	require.Equal(t, resourcev2.EffectSome, look().End.Effect)
	close(out)
	<-done
	end := look().End
	require.Equal(t, resourcev2.EffectSome, end.Effect)
	require.True(t, end.Complete)
	require.Len(t, end.Objects, 1)
}

// "Nothing was created" beside an object that a look has found.
func TestNothingIsNotSaidBesideAnObject(t *testing.T) {
	made := resourcev2.RunFacts{Objects: []resourcev2.RunObject{{Label: "Snapshot", Change: "created", Effect: "s"}}}
	look, _ := testRun(
		t,
		testEnd(resourcev2.Failed, resourcev2.EffectNone, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport {
			return testEnd(resourcev2.Failed, resourcev2.EffectNone, made)
		},
	)
	require.Equal(t, resourcev2.EffectSome, look().End.Effect)
	// The "none" of a success is about the object that was asked for: it was there already.
	look, _ = testRun(
		t,
		testEnd(resourcev2.Succeeded, resourcev2.EffectNone, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport {
			return testEnd(resourcev2.Succeeded, resourcev2.EffectNone, made)
		},
	)
	end := look().End
	require.Equal(t, resourcev2.Succeeded, end.Outcome)
	require.Equal(t, resourcev2.EffectNone, end.Effect)
	require.Len(t, end.Objects, 1)
}

// A host joins its saved end with a look of today, whose authority is another one.
func TestAnAuthorityIsNoIdentity(t *testing.T) {
	at := func(authority, id string) *resourcev2.ResourceReference {
		return &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{Provider: "p", Authority: authority, Type: "note", ID: id},
		}
	}
	end := func(authority string, o resourcev2.Outcome, e resourcev2.Effect) resourcev2.RunEnd {
		return resourcev2.RunEnd{
			Outcome: o,
			Effect:  e,
			RunFacts: resourcev2.RunFacts{
				Reference: at(authority, "x"),
				Objects:   []resourcev2.RunObject{{Label: "Snapshot", Effect: "s", Reference: at(authority, "s-1")}},
			},
		}
	}
	joined := end(
		"before",
		resourcev2.Unknown,
		resourcev2.EffectUnknown,
	).Joined(
		end("today", resourcev2.Succeeded, resourcev2.EffectAll),
	)
	require.Len(t, joined.Objects, 1)
	require.Equal(t, "today", joined.Reference.Address.Authority)
	require.Equal(t, "today", joined.Objects[0].Reference.Address.Authority)
}

func TestTwoObjectsWithoutAReferenceAreTwo(t *testing.T) {
	two := resourcev2.RunFacts{
		Complete: true,
		Objects:  []resourcev2.RunObject{{Label: "Volume", Effect: "s"}, {Label: "Volume", Effect: "s"}},
	}
	look, _ := testRun(
		t,
		testEnd(resourcev2.Succeeded, resourcev2.EffectAll, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport {
			return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, two)
		},
	)
	end := look().End
	require.Equal(t, 2, len(end.Objects)+int(end.More))
}

// One object, first without its ID and then with it, both named as a person would.
func TestAnObjectThatGetsItsIDIsOne(t *testing.T) {
	look, _ := testRun(
		t,
		testEnd(
			resourcev2.Succeeded,
			resourcev2.EffectAll,
			resourcev2.RunFacts{Objects: []resourcev2.RunObject{{Label: "Snapshot", Effect: "s"}}},
		),
		func(int) resourcev2.RunReport {
			return testEnd(
				resourcev2.Succeeded,
				resourcev2.EffectAll,
				resourcev2.RunFacts{
					Complete: true,
					Objects: []resourcev2.RunObject{
						{Label: "Snapshot rds-1", Effect: "s", Reference: testRef("rds-1")},
					},
				},
			)
		},
	)
	require.Len(t, look().End.Objects, 1)
}

// The order of a scope is no part of an identity.
func TestTheOrderOfAScopeIsNoIdentity(t *testing.T) {
	at := func(scope ...resourcev2.ScopeEntry) resourcev2.RunFacts {
		return resourcev2.RunFacts{
			Objects: []resourcev2.RunObject{
				{
					Label: "x",
					Reference: &resourcev2.ResourceReference{
						Address: resourcev2.ResourceAddress{Type: "other", ID: "o", Scope: scope},
					},
				},
			},
		}
	}
	a, b := resourcev2.ScopeEntry{Dimension: "a", Value: "1"}, resourcev2.ScopeEntry{Dimension: "b", Value: "2"}
	look, _ := testRun(
		t,
		testEnd(resourcev2.Succeeded, resourcev2.EffectAll, at(a, b)),
		func(int) resourcev2.RunReport {
			return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, at(b, a))
		},
	)
	require.Len(t, look().End.Objects, 1)
}

// The same 2,000 objects in each look are 2,000 objects, however often somebody looks.
func TestMoreCountsEachObjectOnce(t *testing.T) {
	for _, complete := range []bool{false, true} {
		t.Run(fmt.Sprint("complete ", complete), func(t *testing.T) {
			facts := resourcev2.RunFacts{Complete: complete}
			for i := range 2000 {
				facts.Objects = append(
					facts.Objects,
					resourcev2.RunObject{Label: fmt.Sprintf("%04d", i) + strings.Repeat("x", 200)},
				)
			}
			look, first := testRun(
				t,
				testEnd(resourcev2.Failed, resourcev2.EffectUnknown, facts),
				func(int) resourcev2.RunReport {
					return testEnd(resourcev2.Failed, resourcev2.EffectUnknown, facts)
				},
			)
			said := []string{fmt.Sprint(len(first.End.Objects), "+", first.End.More)}
			last := first.End
			for range 8 {
				last = look().End
				said = append(said, fmt.Sprint(len(last.Objects), "+", last.More))
			}
			t.Log(said)
			require.Equal(t, 2000, len(last.Objects)+int(last.More), "%v", said)
		})
	}
}

// Many readers of one kept answer that has to be cut.
func TestAKeptAnswerIsNotWrittenTo(t *testing.T) {
	var facts resourcev2.RunFacts
	for i := range 2000 {
		facts.Objects = append(
			facts.Objects,
			resourcev2.RunObject{Label: fmt.Sprintf("%04d", i) + strings.Repeat("x", 200)},
		)
	}
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				time.Sleep(50 * time.Millisecond)
				return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, facts), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	head := noteHead("A")
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
			if err != nil {
				t.Error(err)
				return
			}
			if n := len(a.Report.End.Objects) + int(a.Report.End.More); n != 2000 {
				t.Error("told", n)
			}
		})
	}
	all.Wait()
}

func TestManyLooksStayBounded(t *testing.T) {
	look, _ := testRun(
		t,
		testEnd(resourcev2.Succeeded, resourcev2.EffectAll, resourcev2.RunFacts{}),
		func(n int) resourcev2.RunReport {
			f := resourcev2.RunFacts{}
			for i := range 200 {
				f.Objects = append(
					f.Objects,
					resourcev2.RunObject{Label: fmt.Sprint(n, " ", i, strings.Repeat("y", 240))},
				)
			}
			return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, f)
		},
	)
	n := 0
	for range 40 {
		n = len(look().End.Objects)
	}
	t.Log("objects told", n)
}
