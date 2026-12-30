package resourcev2

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

type testClient struct{}

func testController(
	t *testing.T,
	create func(context.Context, *testClient, WriteRequest) (RunReport, error),
) (*Controller[testClient], context.Context) {
	t.Helper()
	c, err := NewController(Config[testClient]{
		Registrations: []Registration[testClient]{
			{
				Type:        "note",
				Create:      create,
				CreateFacts: CreateFacts{Naming: NamedByEither, Overwrites: No, AnswersOnce: No, Effects: NoEffects()},
			},
		},
		Catalog: func(context.Context, CatalogRequest) (Catalog, error) {
			return Catalog{Provider: "p", Revision: "1", Coverage: Coverage{Kind: "complete"}, Types: []ResourceType{{
				Type: "note", Representations: []Representation{{ID: "native", Revision: "1"}}, DefaultRepresentation: "native",
				Capabilities: []Capability{{Operation: OperationCreate, Scope: QueryScope{}}},
			}}}, nil
		},
		Lifecycle: &Lifecycle[testClient]{
			LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{{ID: "one"}}, nil },
			CreateClient:    func(context.Context, types.Connection) (*testClient, error) { return &testClient{}, nil },
			DestroyClient:   func(context.Context, *testClient) error { return nil },
		},
	})
	require.NoError(t, err)
	_, err = c.LoadConnections(t.Context())
	require.NoError(t, err)
	_, err = c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	catalog, err := c.Catalog(t.Context(), CatalogRequest{Route: AccessRoute{Connection: "one"}})
	require.NoError(t, err)
	return c, WithCatalogRevision(t.Context(), catalog.Revision)
}

func testHead() WriteHead {
	return WriteHead{
		Route:  AccessRoute{Connection: "one"},
		RunID:  NewRunID(),
		Verb:   VerbCreate,
		Target: TypeActionTarget{Provider: "p", Authority: "h", Type: "note", Scope: QueryScope{}},
	}
}

func TestOpenRunsAreNeverForgotten(t *testing.T) {
	open := make(chan struct{})
	c, ctx := testController(t, func(context.Context, *testClient, WriteRequest) (RunReport, error) {
		<-open
		return Stored(Record{}), nil
	})
	var heads []WriteHead
	for range 3000 {
		h := testHead()
		heads = append(heads, h)
		short, cancel := context.WithTimeout(ctx, time.Millisecond)
		_, _ = c.Write(short, WriteRequest{WriteHead: h})
		cancel()
	}
	forgotten := 0
	for _, h := range heads {
		if a := c.ObserveRun(ctx, RunRef{WriteHead: h}); a.Report == nil || a.Report.Going == nil {
			forgotten++
		}
	}
	t.Log("begun", len(c.runs.begun), "forgotten", forgotten)
	require.Less(t, forgotten, 30) // Some were cancelled before they began.
	close(open)
}

func TestMemoryOfKeptAnswers(t *testing.T) {
	c, ctx := testController(t, func(context.Context, *testClient, WriteRequest) (RunReport, error) {
		return Stored(
			Record{
				Reference: ResourceReference{Address: ResourceAddress{ID: "a"}},
				Body: Value{
					Kind: "map",
					Map:  map[string]Value{"x": {Kind: "string", String: strings.Repeat("x", 256<<10)}},
				},
			},
		), nil
	})
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc >> 20
	}
	before := heap()
	for range 2000 {
		a, err := c.Write(ctx, WriteRequest{WriteHead: testHead()})
		require.NoError(t, err)
		require.NotNil(t, a.Report.End.Record)
	}
	after := heap()
	t.Logf("2,000 ended creates with records of 256 KiB: %d kept, %d MiB", len(c.runs.begun), after-before)
	// A bound of bytes, or no record in an answer that has been delivered.
	require.Less(t, after-before, uint64(128))
}

func TestAHandlerThatIgnoresItsLimit(t *testing.T) {
	old := beginLimit
	beginLimit = 200 * time.Millisecond
	t.Cleanup(func() { beginLimit = old })
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	c, ctx := testController(t, func(context.Context, *testClient, WriteRequest) (RunReport, error) {
		<-never
		return Stored(Record{}), nil
	})
	h := testHead()
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err := c.Write(short, WriteRequest{WriteHead: h})
	require.Error(t, err)
	time.Sleep(500 * time.Millisecond)
	a := c.ObserveRun(ctx, RunRef{WriteHead: h})
	require.False(t, a.Report != nil && a.Report.Going != nil, "it is told as running for ever, long after its limit")
}

func TestTheLimitOfAHandlerIsUnknown(t *testing.T) {
	old := beginLimit
	beginLimit = 200 * time.Millisecond
	t.Cleanup(func() { beginLimit = old })
	c, ctx := testController(t, func(ctx context.Context, _ *testClient, _ WriteRequest) (RunReport, error) {
		<-ctx.Done()
		return RunReport{}, ctx.Err()
	})
	_, err := c.Write(ctx, WriteRequest{WriteHead: testHead()})
	require.Error(t, err)
	require.False(t, IsWriteRefused(err))
}
