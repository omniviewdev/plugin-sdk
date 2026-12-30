package plugin

import (
	"context"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The same facts in another order, as a map of the author gives them, are no other catalog. Reads must go on.
func TestTheOrderOfEffectsMovesNoCatalog(t *testing.T) {
	a := resourcev2.SideEffect{ID: "a", Does: "creates", Label: "A", Costs: resourcev2.No}
	b := resourcev2.SideEffect{ID: "b", Does: "creates", Label: "B", Costs: resourcev2.No}
	var n atomic.Int32
	cfg := noteConfig(&noteClient{}, false)
	plain := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, r resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
		out, err := plain(ctx, r)
		out.Types[0].Capabilities = append(
			out.Types[0].Capabilities,
			resourcev2.Capability{Operation: resourcev2.OperationGet, Scope: resourcev2.QueryScope{}},
		)
		return out, err
	}
	cfg.ResolveRegistration = func(
		context.Context, resourcev2.AccessRoute, string,
	) (resourcev2.Registration[noteClient], error) {
		facts := harmless
		facts.Effects = []resourcev2.SideEffect{a, b}
		if n.Add(1)%2 == 0 {
			facts.Effects = []resourcev2.SideEffect{b, a}
		}
		return resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: facts,
			Get: func(_ context.Context, _ *noteClient, r resourcev2.GetRequest) (resourcev2.Record, error) {
				return resourcev2.Record{
					Reference:      r.Reference,
					Representation: resourcev2.Representation{ID: "native", Revision: "1"},
					Coverage:       resourcev2.Coverage{Kind: "complete"},
					Body:           resourcev2.Value{Kind: "map"},
				}, nil
			}}, nil
	}
	c := serveNotes(t, cfg)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	for range 3 {
		_, err = c.Get(
			resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
			resourcev2.GetRequest{Route: resourcev2.AccessRoute{Connection: "one"}, Representation: "native",
				Reference: resourcev2.ResourceReference{
					Address: resourcev2.ResourceAddress{Provider: "p", Authority: "h", Type: "note", ID: "x"},
				}},
		)
		require.NoError(t, err, "a read fails for the order of side effects")
	}
}

// The host makes the authority anew at a reconnect, and puts today's one into the head of a look.
func TestANewAuthorityDoublesNoObject(t *testing.T) {
	facts := harmless
	facts.Naming, facts.Effects = resourcev2.NamedByEither, paid
	object := resourcev2.RunFacts{
		Reference: testRef("a"),
		Objects:   []resourcev2.RunObject{{Label: "Snapshot", Effect: "s", Reference: testRef("s-1")}},
	}
	c := notes(t, resourcev2.Registration[noteClient]{CreateFacts: facts,
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return testEnd(resourcev2.Unknown, resourcev2.EffectSome, object), nil
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			return testEnd(resourcev2.Succeeded, resourcev2.EffectAll, object), nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head := noteHead("A")
	_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	head.Target.Authority = "h2"
	a, err := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
	require.NoError(t, err)
	for _, o := range a.Report.End.Objects {
		t.Log(o.Label, o.Reference.Address.Authority, o.Reference.Address.ID)
	}
	require.Len(t, a.Report.End.Objects, 1, "one snapshot is told as more")
	require.Equal(t, "h2", a.Report.End.Reference.Address.Authority)
}

// Two registrations overlap: the one with the create has the look of the run.
func TestALookPrefersTheRegistrationWithTheCreate(t *testing.T) {
	look := func(name string) func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
		return func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			return resourcev2.Going(resourcev2.Handle{}, resourcev2.RunStatus{Waits: []string{name}}), nil
		}
	}
	c := serveNotes(t, noteConfig(
		&noteClient{place: "A"},
		true,
		resourcev2.Registration[noteClient]{
			Type:        "note",
			Create:      storesNothing,
			CreateFacts: harmless,
			ObserveRun:  look("own"),
		},
		resourcev2.Registration[noteClient]{Type: "note", ObserveRun: look("other")},
	))
	_, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	a, err := c.ObserveRun(t.Context(), resourcev2.RunRef{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.Equal(t, []string{"own"}, a.Report.Going.Waits)
}

// A label with a byte that is no UTF-8: the host shows the create, and each write says that the facts have changed.
func TestFactsThatAreShownCanBeWritten(t *testing.T) {
	facts := harmless
	facts.Effects = []resourcev2.SideEffect{{ID: "s", Does: "creates", Label: "Snap\xffshot", Costs: resourcev2.No}}
	cfg := noteConfig(
		&noteClient{},
		false,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: facts},
	)
	if _, err := resourcev2.NewController(cfg); err != nil {
		return // Said to the author.
	}
	c := serveNotes(t, cfg)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	head := noteHead("")
	head.Name = "x"
	a, err := c.Write(
		resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
		resourcev2.WriteRequest{WriteHead: head},
	)
	require.NoError(t, err)
	require.Nil(t, a.Refused)
}

// A stop during a hook that does not hear its context: the client is destroyed when the hook has returned.
func TestAStopDuringASlowReached(t *testing.T) {
	var destroyed atomic.Bool
	used := make(chan bool, 1)
	in, out := make(chan struct{}, 1), make(chan struct{})
	cfg := noteConfig(
		&noteClient{},
		true,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless},
	)
	var n atomic.Int32
	cfg.Lifecycle.Reached = func(context.Context, *noteClient) (string, error) {
		if n.Add(1) == 1 {
			return "A", nil
		}
		in <- struct{}{}
		<-out
		used <- destroyed.Load()
		return "A", nil
	}
	cfg.Lifecycle.DestroyClient = func(context.Context, *noteClient) error { destroyed.Store(true); return nil }
	c := serveNotes(t, cfg)
	_, err := c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	ctx, giveUp := context.WithCancel(t.Context())
	checked, stopped := make(chan struct{}), make(chan error, 1)
	go func() { _, _ = c.CheckConnection(ctx, "one"); close(checked) }()
	<-in
	giveUp()
	<-checked // The caller is gone, and the hook still works.
	go func() { _, stopErr := c.StopConnection(t.Context(), "one"); stopped <- stopErr }()
	require.Never(t, destroyed.Load, 50*time.Millisecond, time.Millisecond)
	close(out)
	require.False(t, <-used, "the hook held a client that was destroyed")
	require.NoError(t, <-stopped)
	require.True(t, destroyed.Load())
}

// moving serves a type whose registration code moves the account, once armed, at its n-th call.
func moving(t *testing.T, at int32) (*Client, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var place atomic.Pointer[string]
	place.Store(new("A"))
	var calls, handled atomic.Int32
	calls.Store(math.MaxInt16)
	stored := func() (resourcev2.RunReport, error) {
		handled.Add(1)
		return resourcev2.Stored(resourcev2.Record{}), nil
	}
	cfg := noteConfig(&noteClient{}, true)
	cfg.Lifecycle.Reached = func(context.Context, *noteClient) (string, error) { return *place.Load(), nil }
	cfg.ResolveRegistration = func(
		context.Context, resourcev2.AccessRoute, string,
	) (resourcev2.Registration[noteClient], error) {
		if calls.Add(1) == at {
			place.Store(new("B"))
		}
		return resourcev2.Registration[noteClient]{
			Type: "note", CreateFacts: harmless,
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				return stored()
			},
			ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
				return stored()
			},
		}, nil
	}
	return serveNotes(t, cfg), &calls, &handled
}

// Job 42 of another account must not be told as this one: the look compares the account after the registration code.
func TestALookComparesTheAccountLast(t *testing.T) {
	c, calls, handled := moving(t, 1)
	_, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	calls.Store(0)
	a, err := c.ObserveRun(t.Context(), resourcev2.RunRef{
		WriteHead: noteHead("A"), Handle: resourcev2.Handle{Format: 1, Data: []byte("42")},
	})
	require.NoError(t, err)
	require.Equal(t, resourcev2.PausedAnotherPlace, a.Paused, "it said %v", a.Report)
	require.Zero(t, handled.Load())
}

// The same for a create. The first call is the fence of the server, so only the later ones test the order in create.
func TestACreateComparesTheAccountLast(t *testing.T) {
	for at := int32(1); at <= 3; at++ {
		c, calls, handled := moving(t, at)
		catalog, err := catalogOf(t, c, "one")
		require.NoError(t, err)
		calls.Store(0)
		head := noteHead("A")
		head.Name = "x"
		_, err = c.Write(
			resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
			resourcev2.WriteRequest{WriteHead: head},
		)
		require.NoError(t, err)
		require.GreaterOrEqual(t, calls.Load(), at)
		require.Zero(t, handled.Load(), "moved at call %d: it wrote to B", at)
	}
}
