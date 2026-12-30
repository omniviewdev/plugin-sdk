package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

var (
	harmless = resourcev2.CreateFacts{ //nolint:gochecknoglobals // A value, read-only.
		Naming:      resourcev2.NamedByPerson,
		Overwrites:  resourcev2.No,
		AnswersOnce: resourcev2.No,
		Effects:     resourcev2.NoEffects(),
	}
	//nolint:gochecknoglobals // A table, read-only.
	paid = []resourcev2.SideEffect{{ID: "s", Does: "creates", Label: "Snapshot", Costs: resourcev2.Yes}}
)

func noteConfig(
	client *noteClient,
	reached bool,
	registrations ...resourcev2.Registration[noteClient],
) resourcev2.Config[noteClient] {
	representation := resourcev2.Representation{ID: "native", Revision: "1"}
	cfg := resourcev2.Config[noteClient]{
		Registrations: registrations,
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{
				Provider: "p",
				Revision: "1",
				Coverage: resourcev2.Coverage{Kind: "complete"},
				Types: []resourcev2.ResourceType{{
					Type: "note", Representations: []resourcev2.Representation{representation}, DefaultRepresentation: "native",
					Capabilities: []resourcev2.Capability{
						{Operation: resourcev2.OperationCreate, Scope: resourcev2.QueryScope{}},
					},
				}},
			}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[noteClient]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "one"}, {ID: "two"}}, nil
			},
			CreateClient:  func(context.Context, types.Connection) (*noteClient, error) { return client, nil },
			DestroyClient: func(context.Context, *noteClient) error { return nil },
		},
	}
	if reached {
		cfg.Lifecycle.Reached = func(_ context.Context, c *noteClient) (string, error) { return c.place, nil }
	}
	return cfg
}

func serveNotes(t *testing.T, cfg resourcev2.Config[noteClient]) *Client {
	t.Helper()
	c, err := resourcev2.NewController(cfg)
	require.NoError(t, err)
	s := grpc.NewServer(ServerOptions()...)
	RegisterServer(s, c)
	out := NewClient(pipe(t, s))
	_, err = out.LoadConnections(t.Context())
	require.NoError(t, err)
	return out
}

func storesNothing(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
	return resourcev2.Stored(resourcev2.Record{}), nil
}

func catalogOf(t *testing.T, c *Client, connection string) (resourcev2.Catalog, error) {
	t.Helper()
	_, err := c.StartConnection(t.Context(), connection)
	require.NoError(t, err)
	return c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: connection}})
}

func factsOf(t *testing.T, c *Client, connection string) resourcev2.CreateFacts {
	t.Helper()
	catalog, err := catalogOf(t, c, connection)
	require.NoError(t, err)
	require.Len(t, catalog.Types[0].Writes, 1)
	facts, err := resourcev2.ReadCreateFacts(catalog.Types[0].Writes[0].Consent)
	require.NoError(t, err)
	return facts
}

func TestEachConnectionIsToldItsOwnFacts(t *testing.T) {
	dangerous := harmless
	dangerous.Overwrites, dangerous.Effects = resourcev2.Yes, paid
	c := serveNotes(t, noteConfig(
		&noteClient{},
		false,
		resourcev2.Registration[noteClient]{
			Type:        "note",
			Connection:  "one",
			Create:      storesNothing,
			CreateFacts: dangerous,
		},
		resourcev2.Registration[noteClient]{
			Type:        "note",
			Connection:  "two",
			Create:      storesNothing,
			CreateFacts: harmless,
		},
	))
	require.Equal(t, dangerous, factsOf(t, c, "one"))
	require.Equal(t, harmless, factsOf(t, c, "two"))
	// Two that serve one connection are told as the more dangerous one.
	c = serveNotes(t, noteConfig(&noteClient{}, false,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: dangerous},
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless}))
	require.Equal(t, dangerous, factsOf(t, c, "one"))
}

func TestAResolvedCreateIsHeldToTheSameRules(t *testing.T) {
	resolved := resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless}
	cfg := noteConfig(&noteClient{}, false)
	cfg.ResolveRegistration = func(
		context.Context, resourcev2.AccessRoute, string,
	) (resourcev2.Registration[noteClient], error) {
		return resolved, nil
	}
	c := serveNotes(t, cfg)
	require.Equal(t, harmless, factsOf(t, c, "one"))
	resolved.CreateFacts = resourcev2.CreateFacts{}
	withheld := func(why string) {
		catalog, err := catalogOf(t, c, "two")
		require.NoError(t, err)
		require.Empty(t, catalog.Types[0].Writes, why)
		require.Empty(t, catalog.Types[0].Capabilities, why)
	}
	withheld("a create that says nothing was served")
	resolved.CreateFacts = harmless
	resolved.ObserveRun = func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
		return resourcev2.CannotTell(), nil
	}
	withheld("a look without Reached was served")
}

func TestAnOlderHostIsToldTheTruth(t *testing.T) {
	asked := 0
	try := func(facts resourcev2.CreateFacts, end resourcev2.RunEnd) error {
		c := serveNotes(
			t,
			noteConfig(&noteClient{}, false, resourcev2.Registration[noteClient]{Type: "note", CreateFacts: facts,
				Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
					asked++
					return resourcev2.Finished(end), nil
				}}),
		)
		catalog, err := catalogOf(t, c, "one")
		require.NoError(t, err)
		_, err = c.Mutate(resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), resourcev2.MutationRequest{
			Route: resourcev2.AccessRoute{
				Connection: "one",
			}, Operation: "create", Input: resourcev2.Value{Kind: "null"},
			Reference: resourcev2.ResourceReference{
				Address: resourcev2.ResourceAddress{Provider: "p", Authority: "h", Type: "note", ID: "x"},
			},
		})
		return err
	}
	overwrites, costs, removes := harmless, harmless, harmless
	overwrites.Overwrites, costs.Effects = resourcev2.Yes, paid
	changes := harmless
	changes.Effects = []resourcev2.SideEffect{{ID: "c", Does: "changes", Label: "Route table", Costs: resourcev2.No}}
	removes.Effects = []resourcev2.SideEffect{{ID: "r", Does: "removes", Label: "Old one", Costs: resourcev2.No}}
	for _, facts := range []resourcev2.CreateFacts{overwrites, costs, removes, changes} {
		require.True(
			t,
			resourcev2.IsWriteRefused(
				try(facts, resourcev2.RunEnd{Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectAll}),
			),
		)
	}
	require.Zero(t, asked, "it ran without a word about what it does")
	reason := &resourcev2.Reason{Code: "RESOURCE_LIMIT", Message: "The quota is used up."}
	err := try(harmless, resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectNone, Reason: reason})
	require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
	require.ErrorContains(t, err, "quota")
	err = try(harmless, resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectSome, Reason: reason})
	require.False(t, resourcev2.IsWriteRefused(err))
	require.NotContains(t, err.Error(), "goes on")
}

func TestALookNeedsTheAccount(t *testing.T) {
	look := func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
		return resourcev2.Stored(resourcev2.Record{}), nil
	}
	_, err := resourcev2.NewController(
		noteConfig(
			&noteClient{},
			false,
			resourcev2.Registration[noteClient]{
				Type:        "note",
				Create:      storesNothing,
				CreateFacts: harmless,
				ObserveRun:  look,
			},
		),
	)
	require.ErrorContains(t, err, "Reached")

	client := &noteClient{place: "A"}
	c := serveNotes(
		t,
		noteConfig(
			client,
			true,
			resourcev2.Registration[noteClient]{
				Type:        "note",
				Create:      storesNothing,
				CreateFacts: harmless,
				ObserveRun:  look,
			},
		),
	)
	_, err = catalogOf(t, c, "one")
	require.NoError(t, err)
	a, err := c.ObserveRun(t.Context(), resourcev2.RunRef{WriteHead: noteHead("")})
	require.NoError(t, err)
	require.NotNil(t, a.Report.Cannot, "an account that nobody knew proves nothing")
	require.True(t, a.Report.Cannot.Final)

	// A later version of the plugin that lost its hook.
	c = serveNotes(
		t,
		noteConfig(
			client,
			false,
			resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless},
		),
	)
	_, err = catalogOf(t, c, "one")
	require.NoError(t, err)
	a, err = c.ObserveRun(t.Context(), resourcev2.RunRef{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.Equal(t, resourcev2.PausedUnreadable, a.Paused)
}

func TestALaterLookCompletesAnEnd(t *testing.T) {
	facts := harmless
	facts.Naming, facts.Effects = resourcev2.NamedByEither, paid
	asked, fails := 0, false
	c := notes(t, resourcev2.Registration[noteClient]{CreateFacts: facts,
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return resourcev2.Finished(
				resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectUnknown},
			), nil
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			if asked++; fails {
				return resourcev2.RunReport{}, errors.New("no contact")
			}
			return resourcev2.Finished(resourcev2.RunEnd{Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectSome,
				RunFacts: resourcev2.RunFacts{
					Complete: true,
					Objects:  []resourcev2.RunObject{{Label: "Snapshot rds-1", Effect: "s"}},
				}}), nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head := noteHead("A")
	_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	fails = true
	a, err := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
	require.NoError(t, err)
	require.Equal(t, resourcev2.Failed, a.Report.End.Outcome, "a look without contact hides an end that is known")
	fails = false
	a, err = c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
	require.NoError(t, err)
	require.Equal(t, 2, asked)
	require.Equal(t, resourcev2.Failed, a.Report.End.Outcome, "the outcome stays")
	require.Equal(t, resourcev2.EffectSome, a.Report.End.Effect)
	require.True(t, a.Report.End.Complete)
	require.Len(t, a.Report.End.Objects, 1)
	_, err = c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
	require.NoError(t, err)
	require.Equal(t, 2, asked, "a complete end is asked again")
}

func TestAnEndCanAlwaysBeSent(t *testing.T) {
	long, handle := strings.Repeat(
		"é",
		20<<20,
	), resourcev2.Handle{
		Format: 1,
		Data:   make([]byte, resourcev2.MaxHandleBytes+1),
	}
	stored := resourcev2.Stored(resourcev2.Record{})
	stored.Handle = handle
	many := map[string]string{}
	for i := range 1000 {
		many[fmt.Sprintf("/%d", i)] = long[:1000]
	}
	for name, c := range map[string]struct {
		report resourcev2.RunReport
		err    error
	}{
		"text that is none": {err: resourcev2.Refuse("CONFLICT", "a\xffb")},
		"a page of HTML":    {err: resourcev2.Refuse("CONFLICT", long, many)},
		"a long handle":     {report: stored},
		"a long reason": {report: resourcev2.Finished(resourcev2.RunEnd{
			Outcome: resourcev2.Failed, Effect: resourcev2.EffectNone,
			Reason: &resourcev2.Reason{Message: long, Fields: many},
		})},
		"long waits": {report: resourcev2.Going(
			resourcev2.Handle{Format: 1, Data: []byte("x")},
			resourcev2.RunStatus{Waits: []string{long, "b\xff"}},
		)},
	} {
		t.Run(name, func(t *testing.T) {
			client := notes(
				t,
				resourcev2.Registration[noteClient]{
					Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
						return c.report, c.err
					},
				},
				&noteClient{place: "A"},
			)
			ctx, _ := started(t, client)
			head := noteHead("A")
			a, err := client.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
			require.NoError(t, err)
			if c.err != nil {
				require.Equal(t, "CONFLICT", a.Refused.Code)
				require.LessOrEqual(t, len(a.Refused.Fields), 32)
				a, err = client.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
				require.NoError(t, err)
				require.NotNil(t, a.Refused)
				return
			}
			require.Equal(t, c.report.End != nil, a.Report.End != nil)
			if a.Report.End != nil {
				require.Equal(t, c.report.End.Outcome, a.Report.End.Outcome)
			}
		})
	}
}

func TestTouchedObjectsKeepTheirReference(t *testing.T) {
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				return resourcev2.Finished(
					resourcev2.RunEnd{
						Outcome: resourcev2.Succeeded,
						Effect:  resourcev2.EffectAll,
						RunFacts: resourcev2.RunFacts{Objects: []resourcev2.RunObject{
							{
								Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: "b"}},
								Label:     "Second",
							},
							{
								Reference: &resourcev2.ResourceReference{
									Address: resourcev2.ResourceAddress{Type: "other", ID: "c"},
								},
							},
						}},
					},
				), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.Len(t, a.Report.End.Objects, 2)
	for i, want := range []string{"note b", "other c"} {
		got := a.Report.End.Objects[i].Reference.Address
		require.Equal(t, want, got.Type+" "+got.ID)
		require.Equal(t, "p h", got.Provider+" "+got.Authority)
	}
}

// Each number that the design reserves, sent alone as a later version would, to the code of this one.
func TestEachReservedMember(t *testing.T) {
	asked := 0
	c := notes(t, resourcev2.Registration[noteClient]{
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			asked++
			return resourcev2.Stored(resourcev2.Record{}), nil
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			asked++
			return resourcev2.CannotTell(), nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head, bad := resourcev2.ToProtoWriteHead(noteHead("A"))
	require.NoError(t, bad)
	with := func(m proto.Message, number int) {
		require.Nil(
			t,
			m.ProtoReflect().Descriptor().Fields().ByNumber(protoreflect.FieldNumber(number)),
			"%d of %T is taken",
			number,
			m,
		)
		m.ProtoReflect().SetUnknown(
			protowire.AppendString(protowire.AppendTag(nil, protowire.Number(number), protowire.BytesType), "x"),
		)
	}
	send := func(in *resourcepb.WriteInput) {
		_, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Write{Write: in}})
		require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
	}
	look := func(in *resourcepb.ObserveRunRequest) {
		err := domainError(
			c.conn.Invoke(
				ctx,
				resourcepb.ResourceAncillary_ObserveRun_FullMethodName,
				in,
				&resourcepb.ObserveRunResponse{},
			),
		)
		require.Equal(t, "UNSUPPORTED", resourcev2.ErrorCode(err))
	}
	for number := 7; number <= 16; number++ { // action to previous, a free one, and objects (many in one call)
		later := cloneHead(t, head)
		with(later, number)
		send(&resourcepb.WriteInput{Head: later})
		look(&resourcepb.ObserveRunRequest{Head: later})
	}
	for number := 3; number <= 4; number++ { // patch, grant
		in := &resourcepb.WriteInput{Head: head}
		with(in, number)
		send(in)
	}
	for number := 3; number <= 5; number++ { // saved, seen, own: only for a plugin that states their word
		in := &resourcepb.ObserveRunRequest{Head: head}
		with(in, number)
		look(in)
	}
	// question, once-values, place, stamp: only for a host that announces their word
	for number := 4; number <= 7; number++ {
		r := &resourcepb.RunReport{ReportJson: []byte(`{"says":"going"}`)}
		with(r, number)
		raw, err := proto.Marshal(r)
		require.NoError(t, err)
		require.Error(t, ValidateWire(raw, r.ProtoReflect().Descriptor()))
	}
	for m, number := range map[proto.Message]int{ // Only for a host that announces "several".
		&resourcepb.RunRefusal{Code: "CONFLICT"}: 6,  // again
		&resourcepb.ResourceType{Type: "note"}:   26, // several_json
		&resourcepb.SourceRemove{}:               3,  // reported
	} {
		with(m, number)
		raw, err := proto.Marshal(m)
		require.NoError(t, err)
		require.Error(t, ValidateWire(raw, m.ProtoReflect().Descriptor()), "%T", m)
	}
	// A host that announces the later words is served as before.
	later := metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, "writes,several,plans")
	_, unread := c.Catalog(later, resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	require.NoError(t, unread)
	with(&resourcepb.SchemaTarget{}, 3) // verb
	for _, verb := range []string{"update", "delete", "act"} {
		later := cloneHead(t, head)
		later.Verb, later.RunId = verb, resourcev2.NewRunID()
		a, err := c.call(
			ctx,
			&resourcepb.Request{Operation: &resourcepb.Request_Write{Write: &resourcepb.WriteInput{Head: later}}},
		)
		require.NoError(t, err)
		require.False(t, a.GetRun().GetRefused().GetAsked())
		require.NotNil(t, a.GetRun().GetRefused())
	}
	require.Zero(t, asked)
	for _, member := range []string{"controls", "steps", "next", "by", "elsewhere"} {
		r, err := resourcev2.DecodeReport(
			[]byte(
				`{"says":"going","` + member + `":[{"a":1}],` +
					`"objects":[{"label":"x","revision":"7","elsewhere":{"connection":"c"}}]}`,
			),
		)
		require.NoError(t, err)
		require.Len(t, r.Going.Objects, 1)
	}
	for _, word := range []string{"cancelled", "superseded", "reverted"} {
		r, err := resourcev2.DecodeReport([]byte(`{"says":"ended","outcome":"` + word + `","effect":"none"}`))
		require.NoError(t, err)
		require.Equal(t, resourcev2.Unknown, r.End.Outcome)
		require.Equal(t, resourcev2.EffectUnknown, r.End.Effect)
	}
	for _, word := range []string{"asking", "waiting", "stopping", "scheduled"} {
		r, err := resourcev2.DecodeReport([]byte(`{"says":"going","state":"` + word + `"}`))
		require.NoError(t, err)
		require.NotNil(t, r.Going)
	}
	for _, call := range []string{"ControlRun", "PreviewWrite", "PlanWrites", "FindRuns"} {
		err := c.conn.Invoke(
			ctx,
			"/omniview.resource.v2.ResourceAncillary/"+call,
			&resourcepb.ObserveRunRequest{Head: head},
			&resourcepb.ObserveRunResponse{},
		)
		require.ErrorContains(t, err, "unknown method")
	}
}

func TestConsentIsOneExactDocument(t *testing.T) {
	const facts = `{"naming":"person","overwrites":"yes","answersOnce":"no","effects":[]}`
	_, err := resourcev2.ReadCreateFacts([]byte(facts))
	require.NoError(t, err)
	for _, bad := range []string{
		facts + `{"shreds":"yes"}`,
		strings.Replace(facts, `"answersOnce"`, `"Overwrites":"no","answersOnce"`, 1),
		strings.Replace(facts, `"answersOnce"`, `"overwrites":"no","answersOnce"`, 1),
	} {
		_, err = resourcev2.ReadCreateFacts([]byte(bad))
		require.Error(t, err, bad)
	}
}

func TestNothingPrintsTheInput(t *testing.T) {
	r := resourcev2.WriteRequest{WriteHead: noteHead("A"), Input: resourcev2.Value{Kind: "string", String: "hunter2"}}
	h := resourcev2.Handle{Format: 1, Data: []byte("hunter2")}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x", "%q"} {
		for _, v := range []any{r, &r, h, &h, resourcev2.RunRef{WriteHead: r.WriteHead, Handle: h}} {
			said := fmt.Sprintf(verb, v)
			require.NotContains(t, said, "hunter2", verb)
			require.NotContains(t, said, "104 117 110", verb)
			require.NotContains(t, said, "68756e", verb)
		}
	}
}

func TestAPanicOfALookIsAPause(t *testing.T) {
	cfg := noteConfig(
		&noteClient{place: "A"},
		true,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless,
			ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) { panic("x") }},
	)
	c, err := resourcev2.NewController(cfg)
	require.NoError(t, err)
	_, err = c.LoadConnections(t.Context())
	require.NoError(t, err)
	_, err = c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	require.NotPanics(t, func() {
		require.Equal(
			t,
			resourcev2.PausedNoContact,
			c.ObserveRun(t.Context(), resourcev2.RunRef{WriteHead: noteHead("A")}).Paused,
		)
	})
}

func TestAHostAdmitsACreateWithoutAName(t *testing.T) {
	c := serveNotes(
		t,
		noteConfig(
			&noteClient{},
			false,
			resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless},
		),
	)
	catalog, err := catalogOf(t, c, "one")
	require.NoError(t, err)
	typ, err := resourcev2.AdmitCatalogOperation(catalog, resourcev2.WriteRequest{WriteHead: noteHead("")})
	require.NoError(t, err)
	require.Equal(t, "note", typ.Type)
	later := noteHead("")
	later.Target.Type = "other"
	_, err = resourcev2.AdmitCatalogOperation(catalog, resourcev2.WriteRequest{WriteHead: later})
	require.Error(t, err)
}

func TestARunIDHasOneForm(t *testing.T) {
	c := notes(t, resourcev2.Registration[noteClient]{Create: storesNothing}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	for _, id := range []string{"", "x", strings.Repeat("a", 26), strings.Repeat("1", 26)} {
		head := noteHead("A")
		head.RunID = id
		_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
		require.True(t, resourcev2.IsWriteRefused(err), "%q: %v", id, err)
	}
}

// olderHost announces all but the writes.
type olderHost struct{ grpc.ClientConnInterface }

func (o olderHost) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	for i, v := range md[featureExtensionsMetadata] {
		md[featureExtensionsMetadata][i] = strings.ReplaceAll(v, string(resourcev2.FeatureWrites), "none")
	}
	return o.ClientConnInterface.Invoke(metadata.NewOutgoingContext(ctx, md), method, in, out, opts...)
}

func TestOnlyAHostWithWritesAsksForTheAccount(t *testing.T) {
	asked := 0
	cfg := noteConfig(
		&noteClient{},
		true,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: harmless},
	)
	cfg.Lifecycle.Reached = func(context.Context, *noteClient) (string, error) { asked++; return "A", nil }
	c := serveNotes(t, cfg)
	_, err := c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, 1, asked)
	_, err = NewClient(olderHost{c.conn}).CheckConnection(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, 1, asked, "an older host pays for an answer that it cannot read")
}
