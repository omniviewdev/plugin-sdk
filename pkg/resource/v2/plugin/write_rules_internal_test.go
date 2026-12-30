package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A person said yes to a harmless create. The registration that is resolved for the write replaces an object.
func TestACreateRunsWithTheFactsThatWereShown(t *testing.T) {
	var dangerous atomic.Bool
	asked := 0
	cfg := noteConfig(&noteClient{}, false)
	cfg.ResolveRegistration = func(
		context.Context, resourcev2.AccessRoute, string,
	) (resourcev2.Registration[noteClient], error) {
		facts := harmless
		if dangerous.Load() {
			facts.Overwrites, facts.Effects = resourcev2.Yes, paid
		}
		return resourcev2.Registration[noteClient]{
			Type:        "note",
			CreateFacts: facts,
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				asked++
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
		}, nil
	}
	c := serveNotes(t, cfg)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	shown, err := resourcev2.ReadCreateFacts(catalog.Types[0].Writes[0].Consent)
	require.NoError(t, err)
	require.Equal(t, harmless, shown)
	dangerous.Store(true)
	head := noteHead("")
	head.Name = "x"
	a, err := c.Write(
		resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
		resourcev2.WriteRequest{WriteHead: head},
	)
	t.Logf("%v %v", a.Report, err)
	require.Zero(t, asked, "it ran with facts that nobody saw")
}

// Two creates of one type for two regions. Each look must reach the handler that began the run.
func TestALookReachesTheHandlerThatBegan(t *testing.T) {
	region := func(name string) resourcev2.QueryScope {
		return resourcev2.QueryScope{{Dimension: "region", Match: resourcev2.ScopeOneOf, Values: &[]string{name}}}
	}
	cfg := noteConfig(&noteClient{place: "A"}, true)
	for _, name := range []string{"eu", "us"} {
		cfg.Registrations = append(
			cfg.Registrations,
			resourcev2.Registration[noteClient]{Type: "note", Scope: region(name), CreateFacts: harmless,
				Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
					return resourcev2.Going(
						resourcev2.Handle{Format: 1, Data: []byte(name)},
						resourcev2.RunStatus{Waits: []string{name}},
					), nil
				},
				ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
					return resourcev2.Going(resourcev2.Handle{}, resourcev2.RunStatus{Waits: []string{name}}), nil
				}},
		)
	}
	cfg.Catalog = func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
		return resourcev2.Catalog{
			Provider: "p",
			Revision: "1",
			Coverage: resourcev2.Coverage{Kind: "complete"},
			Types: []resourcev2.ResourceType{{
				Type: "note", Representations: []resourcev2.Representation{{ID: "native", Revision: "1"}},
				DefaultRepresentation: "native", QueryDimensions: []resourcev2.Dimension{{Name: "region"}},
				Capabilities: []resourcev2.Capability{
					{
						Operation: resourcev2.OperationCreate,
						Scope:     resourcev2.QueryScope{{Dimension: "region", Match: resourcev2.ScopeAny}},
					},
				},
			}},
		}, nil
	}
	c := serveNotes(t, cfg)
	catalog, unread := catalogOf(t, c, "one")
	require.NoError(t, unread)
	ctx := resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
	for _, name := range []string{"eu", "us"} {
		head := noteHead("A")
		head.Name, head.Target.Scope = "x", region(name)
		a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
		require.NoError(t, err)
		require.NotNil(t, a.Report, "%v", a.Refused)
		require.Equal(t, []string{name}, a.Report.Going.Waits)
		b, err := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head, Handle: a.Report.Handle})
		require.NoError(t, err)
		if b.Report.Going.Waits[0] != name {
			t.Errorf("a run of %s was looked at by the handler of %s", name, b.Report.Going.Waits[0])
		}
	}
}

func TestARunIDWithAnotherRequest(t *testing.T) {
	var seen []string
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(_ context.Context, _ *noteClient, in resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				seen = append(seen, in.Name)
				return resourcev2.Stored(resourcev2.Record{Reference: *testRef(in.Name)}), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	head := noteHead("A")
	head.Name = "first"
	_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	head.Name = "second"
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.Error(t, err)
	require.False(t, resourcev2.IsWriteRefused(err), "%v", err)
	require.Nil(t, a.Report)
	require.Equal(t, []string{"first"}, seen)
}

// What a look may add to an end, over the wire.
func TestAFoundEndBringsItsOwnObject(t *testing.T) {
	look, _ := testRun(
		t,
		testEnd(resourcev2.Unknown, resourcev2.EffectUnknown, resourcev2.RunFacts{Reference: testRef("guess")}),
		func(int) resourcev2.RunReport {
			return testEnd(
				resourcev2.Succeeded,
				resourcev2.EffectAll,
				resourcev2.RunFacts{Reference: testRef("mine"), Complete: true},
			)
		},
	)
	end := look().End
	require.Equal(t, resourcev2.Succeeded, end.Outcome)
	require.Equal(t, "mine", end.Reference.Address.ID)
	require.Len(t, end.Objects, 1)
	require.Equal(t, "guess", end.Objects[0].Reference.Address.ID)
}

func TestAnEffectOnlyRises(t *testing.T) {
	look, _ := testRun(
		t,
		testEnd(resourcev2.Unknown, resourcev2.EffectAll, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport {
			return testEnd(resourcev2.Failed, resourcev2.EffectSome, resourcev2.RunFacts{Complete: true})
		},
	)
	require.Equal(t, resourcev2.EffectAll, look().End.Effect)
}

func TestAWithheldCreateHasNoWayByMutate(t *testing.T) {
	mutated := 0
	cfg := noteConfig(
		&noteClient{},
		false,
		resourcev2.Registration[noteClient]{
			Type: "note",
			Mutate: func(context.Context, *noteClient, resourcev2.MutationRequest) (resourcev2.Record, error) {
				mutated++
				return resourcev2.Record{}, nil
			},
		},
	)
	cfg.ResolveRegistration = func(
		context.Context, resourcev2.AccessRoute, string,
	) (resourcev2.Registration[noteClient], error) {
		return resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing}, nil
	}
	c := serveNotes(t, cfg)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	require.Empty(t, catalog.Types[0].Capabilities)
	_, err = c.Mutate(resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), resourcev2.MutationRequest{
		Route: resourcev2.AccessRoute{Connection: "one"}, Operation: "create", Input: resourcev2.Value{Kind: "null"},
		Reference: resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{Provider: "p", Authority: "h", Type: "note", ID: "x"},
		},
	})
	require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
	require.Zero(t, mutated)
}

func TestAHookIsAlwaysTold(t *testing.T) {
	cfg := noteConfig(&noteClient{place: "A"}, true)
	cfg.Lifecycle.CheckConnection = func(
		_ context.Context, one types.Connection, _ *noteClient,
	) (types.ConnectionStatus, error) {
		return types.ConnectionStatus{Connection: &one, Status: types.ConnectionStatusUnauthorized}, nil
	}
	c := serveNotes(t, cfg)
	_, err := c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	status, err := c.CheckConnection(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, types.PlaceNotKnown, status.PlaceState)
	status, err = c.CheckConnection(t.Context(), "two")
	require.NoError(t, err)
	require.Equal(t, types.PlaceNotKnown, status.PlaceState)
}

func TestADeclarationIsOfOneVerb(t *testing.T) {
	facts, err := json.Marshal(harmless)
	require.NoError(t, err)
	create, update := resourcev2.WriteDeclaration{
		Verb:    "create",
		Consent: facts,
	}, resourcev2.WriteDeclaration{
		Verb:    "update",
		Consent: []byte(`{"later":1}`),
	}
	_, declared, err := resourcev2.DeclaredCreate(
		resourcev2.ResourceType{Writes: []resourcev2.WriteDeclaration{update}},
	)
	require.NoError(t, err)
	require.False(t, declared)
	got, declared, err := resourcev2.DeclaredCreate(
		resourcev2.ResourceType{Writes: []resourcev2.WriteDeclaration{update, create}},
	)
	require.NoError(t, err)
	require.True(t, declared)
	require.Equal(t, harmless, got)
	_, _, err = resourcev2.DeclaredCreate(
		resourcev2.ResourceType{Writes: []resourcev2.WriteDeclaration{create, create}},
	)
	require.Error(t, err)
}

// Proof that nothing was written, about a run that has written.
func TestASecondSendIsNoProof(t *testing.T) {
	revision, made := atomic.Value{}, 0
	revision.Store("1")
	cfg := noteConfig(
		&noteClient{place: "A"},
		true,
		resourcev2.Registration[noteClient]{
			Type:        "note",
			CreateFacts: harmless,
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				made++
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
		},
	)
	catalogFunc := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, r resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
		out, err := catalogFunc(ctx, r)
		out.Revision = revision.Load().(string) //nolint:errcheck // The test stores only strings.
		return out, err
	}
	c := serveNotes(t, cfg)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	ctx := resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
	head := noteHead("A")
	head.Name = "x"
	_, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	revision.Store("2")
	_, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.Equal(t, 1, made)
	require.False(
		t,
		resourcev2.IsWriteRefused(err),
		"it exists, and the host hears proof that nothing was written: %v",
		err,
	)
}

func TestACancelledSecondCallIsNoProof(t *testing.T) {
	cfg := noteConfig(
		&noteClient{place: "A"},
		true,
		resourcev2.Registration[noteClient]{Type: "note", CreateFacts: harmless, Create: storesNothing},
	)
	c, err := resourcev2.NewController(cfg)
	require.NoError(t, err)
	_, err = c.LoadConnections(t.Context())
	require.NoError(t, err)
	_, err = c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	catalog, err := c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(resourcev2.WithCatalogRevision(t.Context(), catalog.Revision))
	head := noteHead("A")
	head.Name = "x"
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	require.NotNil(t, a.Report, "%v", a.Refused)
	cancel()
	_, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.False(t, resourcev2.IsWriteRefused(err), "%v", err)
}

func TestMarks(t *testing.T) {
	id := strings.Repeat("KSAB2", 6)[:26]
	for value, want := range map[string]bool{
		id: true, strings.ToLower(id): true, resourcev2.PlainRunMark(id): true,
		"": false, id[:25]: false, id + "x": false, " " + id: false,
		"\u212a" + id[1:]: false, strings.Replace(id, "S", "\u017f", 1): false,
	} {
		if got := resourcev2.IsRunMark(value, id); got != want {
			t.Errorf("%q: %v", value, got)
		}
	}
	require.False(t, resourcev2.IsRunMark("", ""))
	require.False(t, resourcev2.IsRunMark("x", ""))
	require.Empty(t, resourcev2.PlainRunMark(""))
}

func TestPlaces(t *testing.T) {
	for place, want := range map[string]bool{
		"": false, "a": true, strings.Repeat("a", 128): true, strings.Repeat("a", 129): false,
		"a b": false, "a\x00": false, "a\x7f": false, "a\n": false, "é": false,
		"https://x": false, "HTTPS://x": false, "://": false, "arn:aws:iam::1:root": true, "[::1]:443": true,
		"admin:hunter2@ceph.local:8443": false, "//admin:hunter2@ceph.local": false,
	} {
		if got := types.ValidPlace(place); got != want {
			t.Errorf("%.40q (%d): %v", place, len(place), got)
		}
	}
}

func testReached(t *testing.T, reached func(context.Context, *noteClient) (string, error)) (*Client, *int) {
	asked := 0
	cfg := noteConfig(
		&noteClient{},
		true,
		resourcev2.Registration[noteClient]{
			Type:        "note",
			CreateFacts: harmless,
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				asked++
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
			ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
		},
	)
	cfg.Lifecycle.Reached = reached
	return serveNotes(t, cfg), &asked
}

func TestAReachedThatHangs(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	c, _ := testReached(
		t,
		func(context.Context, *noteClient) (string, error) { <-never; return "A", nil },
	) // It does not hear its context.
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	at := time.Now()
	status, err := c.StartConnection(ctx, "one")
	t.Log(time.Since(at).Round(time.Second), status.Status, status.PlaceState, err)
	require.NoError(t, err, "a connection cannot start, since the plugin cannot say its account in 5 s")
	require.Equal(t, types.PlaceNotKnown, status.PlaceState)
}

func TestAReachedThatPanics(t *testing.T) {
	c, asked := testReached(t, func(context.Context, *noteClient) (string, error) { panic("hunter2") })
	status, err := c.StartConnection(t.Context(), "one")
	if err != nil || status.PlaceState != types.PlaceNotKnown {
		t.Errorf("start: %q %v", status.PlaceState, err)
	}
	status, err = c.CheckConnection(t.Context(), "one")
	if err != nil || status.PlaceState != types.PlaceNotKnown {
		t.Errorf("check: %q %v", status.PlaceState, err)
	}
	catalog, err := c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	require.NoError(t, err)
	head := noteHead("A")
	head.Name = "x"
	a, err := c.Write(
		resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
		resourcev2.WriteRequest{WriteHead: head},
	)
	if !resourcev2.IsWriteRefused(err) && (a.Refused == nil || a.Refused.Asked) {
		t.Errorf("write: %v %v: nothing was sent, and nobody says so", a, err)
	}
	b, err := c.ObserveRun(t.Context(), resourcev2.RunRef{WriteHead: noteHead("A")})
	t.Logf("look: %q %v, asked %d", b.Paused, err, *asked)
	require.Zero(t, *asked)
}

func TestAReachedThatChangesItsAnswer(t *testing.T) {
	n := 0
	c, asked := testReached(
		t,
		func(context.Context, *noteClient) (string, error) { n++; return fmt.Sprint("A", n), nil },
	)
	status, err := c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	catalog, err := c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	require.NoError(t, err)
	head := noteHead(status.Place)
	head.Name = "x"
	a, err := c.Write(
		resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
		resourcev2.WriteRequest{WriteHead: head},
	)
	require.NoError(t, err)
	require.False(t, a.Refused.Asked)
	require.Zero(t, *asked)
}

// A slow run is open. The next version of the plugin has a mistake in its facts, or no ObserveRun any more.
func TestAMistakeInTheFactsEndsNoOpenRun(t *testing.T) {
	look := func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
		return resourcev2.Going(resourcev2.Handle{}, resourcev2.RunStatus{}), nil
	}
	for name, r := range map[string]resourcev2.Registration[noteClient]{
		"facts unsaid":  {Type: "note", Create: storesNothing, ObserveRun: look},
		"no ObserveRun": {Type: "note", Create: storesNothing, CreateFacts: harmless},
		"no Create":     {Type: "note", ObserveRun: look},
		"nothing left":  {Type: "note"},
	} {
		cfg := noteConfig(&noteClient{place: "A"}, true)
		cfg.ResolveRegistration = func(
			context.Context, resourcev2.AccessRoute, string,
		) (resourcev2.Registration[noteClient], error) {
			return r, nil
		}
		c := serveNotes(t, cfg)
		_, err := c.StartConnection(t.Context(), "one")
		require.NoError(t, err)
		a, err := c.ObserveRun(
			t.Context(),
			resourcev2.RunRef{WriteHead: noteHead("A"), Handle: resourcev2.Handle{Format: 1, Data: []byte("job")}},
		)
		require.NoError(t, err)
		if a.Report != nil && a.Report.Cannot != nil && a.Report.Cannot.Final {
			t.Errorf("%s: a run with a handle ends for ever as unknown", name)
		}
	}
}

// The sentence of a plugin and the input, in each type that a log line or JSON can meet.
func TestNothingPrintsASentence(t *testing.T) {
	const secret = "hunter2"
	facts := resourcev2.RunFacts{Warnings: []string{secret}, Objects: []resourcev2.RunObject{{Label: secret}}}
	h := resourcev2.Handle{Format: 1, Data: []byte(secret)}
	ref := &resourcev2.RunRef{WriteHead: noteHead("A"), Handle: h}
	end := resourcev2.RunEnd{Outcome: resourcev2.Failed, RunFacts: facts}
	for name, v := range map[string]any{
		"RunEnd": end, "*RunEnd": &end, "RunStatus": resourcev2.RunStatus{Waits: []string{secret}},
		"RunFacts": facts, "RunObject": facts.Objects[0],
		"CannotReport":    resourcev2.CannotReport{Seen: facts.Objects},
		"Reason.Word":     resourcev2.Reason{Code: "CONFLICT", Word: secret},
		"Reason.Code":     resourcev2.Reason{Code: secret},
		"RunStatus.State": resourcev2.Going(h, resourcev2.RunStatus{State: secret}), "HandleData": h.Data,
	} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if strings.Contains(fmt.Sprintf(verb, v), secret) {
				t.Errorf("%s prints it with %s", name, verb)
				break
			}
		}
	}
	request := resourcev2.WriteRequest{WriteHead: noteHead("A"), Input: testText(secret)}
	for name, v := range map[string]any{"WriteRequest": request, "RunRef": ref, "HandleData": h.Data} {
		if raw, err := json.Marshal(v); err == nil &&
			(bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("aHVudGVyMg"))) {
			t.Errorf("%s says it in JSON: %.200s", name, raw)
		}
	}
}

type logSink struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

func TestTheRealLogHasNoInput(t *testing.T) {
	const secret = "hunter2"
	sink := &logSink{}
	logging.SetDefault(
		logging.New(logging.Config{Backend: logBackend{sink}, Level: logging.NewLevelController(logging.LevelDebug)}),
	)
	t.Cleanup(func() { logging.SetDefault(nil) })
	n := 0
	facts := harmless
	facts.Naming = resourcev2.NamedByEither
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			CreateFacts: facts,
			Create: func(_ context.Context, _ *noteClient, in resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				switch n++; n {
				case 1:
					panic("bad password " + in.Input.String)
				case 2:
					return resourcev2.RunReport{}, errors.New("bad password " + in.Input.String)
				case 3:
					return resourcev2.RunReport{}, resourcev2.Refuse("CONFLICT", in.Input.String)
				}
				return resourcev2.RunReport{}, resourcev2.NewError("PROVIDER_ERROR", in.Input.String)
			},
			ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
				panic(secret)
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	for i := range 4 {
		head := noteHead("A")
		_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head, Input: testText(secret)})
		t.Logf("%d: %v", i+1, err)
		_, _ = c.ObserveRun(
			ctx,
			resourcev2.RunRef{WriteHead: head, Handle: resourcev2.Handle{Format: 1, Data: []byte(secret)}},
		)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	t.Log("log bytes", sink.out.Len())
	for _, line := range strings.Split(sink.out.String(), "\n") {
		if strings.Contains(line, secret) {
			t.Errorf("logged: %.300s", line)
		}
	}
}

func TestNothingIsLeftAfterAThousandRuns(t *testing.T) {
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				time.Sleep(time.Millisecond)
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	runtime.GC()
	before := runtime.NumGoroutine()
	var all sync.WaitGroup
	slots := make(chan struct{}, 32)
	for i := range 1100 {
		slots <- struct{}{}
		all.Go(func() {
			defer func() { <-slots }()
			call, cancel := context.WithTimeout(ctx, time.Duration(i%4)*time.Millisecond+500*time.Microsecond)
			defer cancel()
			_, _ = c.Write(call, resourcev2.WriteRequest{WriteHead: noteHead("A")})
		})
	}
	all.Wait()
	require.Eventually(
		t,
		func() bool { return runtime.NumGoroutine() <= before+3 },
		5*time.Second,
		20*time.Millisecond,
		"%d before, %d after",
		before,
		runtime.NumGoroutine(),
	)
}

// The same run at once from many callers, one begin.
func TestTheSameRunAtOnce(t *testing.T) {
	var n atomic.Int32
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				n.Add(1)
				time.Sleep(20 * time.Millisecond)
				return resourcev2.Going(resourcev2.Handle{Format: 1, Data: []byte("j")}, resourcev2.RunStatus{}), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	head := noteHead("A")
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() { _, _ = c.Write(ctx, resourcev2.WriteRequest{WriteHead: head}) })
	}
	all.Wait()
	require.EqualValues(t, 1, n.Load())
}

type logBackend struct{ to *logSink }

func (b logBackend) Write(_ context.Context, r logging.Record) error {
	_, err := fmt.Fprintf(b.to, "%s %v\n", r.Message, r.Fields)
	return err
}
func (logBackend) Sync(context.Context) error { return nil }
