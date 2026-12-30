package plugin

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type noteClient struct{ place string }

func notes(t *testing.T, r resourcev2.Registration[noteClient], client *noteClient) *Client {
	t.Helper()
	r.Type = "note"
	if r.CreateFacts.Unsaid() != "" {
		r.CreateFacts = resourcev2.CreateFacts{
			Naming:      resourcev2.NamedByEither,
			Overwrites:  resourcev2.No,
			AnswersOnce: resourcev2.No,
			Effects:     resourcev2.NoEffects(),
		}
	}
	representation := resourcev2.Representation{ID: "native", Revision: "1"}
	c, err := resourcev2.NewController(resourcev2.Config[noteClient]{
		Registrations: []resourcev2.Registration[noteClient]{r},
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
			LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{{ID: "one"}}, nil },
			CreateClient:    func(context.Context, types.Connection) (*noteClient, error) { return client, nil },
			DestroyClient:   func(context.Context, *noteClient) error { return nil },
			Reached:         func(_ context.Context, c *noteClient) (string, error) { return c.place, nil },
		},
	})
	require.NoError(t, err)
	s := grpc.NewServer(ServerOptions()...)
	RegisterServer(s, c)
	out := NewClient(pipe(t, s))
	_, err = out.LoadConnections(t.Context())
	require.NoError(t, err)
	return out
}

func noteHead(place string) resourcev2.WriteHead {
	return resourcev2.WriteHead{
		Route: resourcev2.AccessRoute{Connection: "one"},
		RunID: resourcev2.NewRunID(),
		Verb:  resourcev2.VerbCreate,
		Place: place,
		Target: resourcev2.TypeActionTarget{
			Provider:  "p",
			Authority: "h",
			Type:      "note",
			Scope:     resourcev2.QueryScope{},
		},
	}
}

func started(t *testing.T, c *Client) (context.Context, types.ConnectionStatus) {
	t.Helper()
	status, err := c.StartConnection(t.Context(), "one")
	require.NoError(t, err)
	catalog, err := c.Catalog(t.Context(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	require.NoError(t, err)
	require.Len(t, catalog.Types[0].Writes, 1)
	return resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), status
}

func cloneHead(t *testing.T, head *resourcepb.WriteHead) *resourcepb.WriteHead {
	t.Helper()
	clone, ok := proto.Clone(head).(*resourcepb.WriteHead)
	require.True(t, ok)
	return clone
}

// Each new message is admitted by the transport, full and empty.
func TestTheWireAdmitsEachMessage(t *testing.T) {
	head, bad := resourcev2.ToProtoWriteHead(noteHead("account:A"))
	require.NoError(t, bad)
	h := &resourcepb.RunHandle{Format: 1, Data: []byte("x")}
	report := &resourcepb.RunReport{ReportJson: []byte("{}"), Record: []byte("x"), Handle: h}
	refused := &resourcepb.RunRefusal{
		Code:    "CONFLICT",
		Message: "m",
		Word:    "w",
		Asked:   true,
		Fields:  []*resourcepb.FieldProblem{{Path: "/a", Message: "b"}},
	}
	for _, m := range []proto.Message{
		h, &resourcepb.RunHandle{},
		&resourcepb.ObserveRunRequest{Head: head, Handle: h}, &resourcepb.ObserveRunRequest{Head: head},
		&resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Report{Report: report}},
		&resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Refused{Refused: refused}},
		&resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Paused{Paused: "signIn"}},
		&resourcepb.ObserveRunResponse{
			Answer: &resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Refused{Refused: refused}},
		},
		&resourcepb.WriteInput{Head: head},
		&resourcepb.WriteDeclaration{Verb: "create", ConsentJson: []byte("{}")},
	} {
		raw, err := proto.Marshal(m)
		require.NoError(t, err)
		require.NoError(t, ValidateWire(raw, m.ProtoReflect().Descriptor()), "%T", m)
	}
}

func TestRefusalsAndPausesCrossTheWire(t *testing.T) {
	var answer error
	c := notes(t, resourcev2.Registration[noteClient]{
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return resourcev2.RunReport{}, answer
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			return resourcev2.RunReport{}, answer
		},
	}, &noteClient{place: "A"})
	ctx, status := started(t, c)
	require.Equal(t, "A", status.Place)
	answer = resourcev2.Refuse("CONFLICT", "The name is taken.", map[string]string{"/name": "is taken"})
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.Equal(
		t,
		resourcev2.Refusal{
			Reason: resourcev2.Reason{
				Code:    "CONFLICT",
				Message: "The name is taken.",
				Fields:  map[string]string{"/name": "is taken"},
			},
			Asked: true,
		},
		*a.Refused,
	)

	for _, unproved := range []error{resourcev2.NewError("CONFLICT", "unmarked"), context.DeadlineExceeded} {
		answer = unproved
		_, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
		require.Error(t, err)
		require.False(t, resourcev2.IsWriteRefused(err), "%v was taken for a proof", unproved)
	}
	for _, place := range []string{"", "B"} {
		a, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead(place)})
		require.NoError(t, err)
		require.False(t, a.Refused.Asked)
	}
	for code, paused := range map[string]string{
		"UNAUTHORIZED": resourcev2.PausedSignIn, "FORBIDDEN": resourcev2.PausedNotAllowed,
		"UNSUPPORTED": resourcev2.PausedUnreadable, "PROVIDER_ERROR": resourcev2.PausedNoContact,
	} {
		answer = resourcev2.NewError(code, "x")
		a, err = c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: noteHead("A")})
		require.NoError(t, err)
		require.Equal(t, paused, a.Paused)
	}
	a, err = c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: noteHead("B")})
	require.NoError(t, err)
	require.Equal(t, resourcev2.PausedAnotherPlace, a.Paused)
}

// What the design reserves is added here as a later version would, and read by this one.
func TestLaterMembersBreakNothing(t *testing.T) {
	asked := 0
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				asked++
				return resourcev2.Stored(resourcev2.Record{}), nil
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	head, bad := resourcev2.ToProtoWriteHead(noteHead("A"))
	require.NoError(t, bad)

	t.Run("a member of a request is refused before the handler, with proof", func(t *testing.T) {
		later := cloneHead(t, head)
		later.ProtoReflect().SetUnknown(
			protowire.AppendString(protowire.AppendTag(nil, 7, protowire.BytesType), "scale"),
		)
		_, err := c.call(
			ctx,
			&resourcepb.Request{Operation: &resourcepb.Request_Write{Write: &resourcepb.WriteInput{Head: later}}},
		)
		require.Error(t, err)
		require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
		require.Zero(t, asked)
	})
	t.Run("a reference that the author left empty costs itself", func(t *testing.T) {
		a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
		require.NoError(t, err)
		require.Equal(t, resourcev2.Succeeded, a.Report.End.Outcome)
		require.Nil(t, a.Report.End.Reference)
	})
	t.Run("a head that a later host saved pauses its own run", func(t *testing.T) {
		later := &resourcepb.ObserveRunRequest{Head: cloneHead(t, head)}
		later.GetHead().ProtoReflect().SetUnknown(
			protowire.AppendString(protowire.AppendTag(nil, 14, protowire.BytesType), "earlier"),
		)
		out := &resourcepb.ObserveRunResponse{}
		err := domainError(c.conn.Invoke(ctx, resourcepb.ResourceAncillary_ObserveRun_FullMethodName, later, out))
		require.Equal(t, "UNSUPPORTED", resourcev2.ErrorCode(err)) // Client.ObserveRun reads it as PausedUnreadable.
	})
	t.Run("a consent fact takes the create away", func(t *testing.T) {
		const facts = `{"naming":"person","overwrites":"no","answersOnce":"no","effects":[]`
		_, err := resourcev2.ReadCreateFacts([]byte(facts + `}`))
		require.NoError(t, err)
		when := `[{"id":"s","does":"creates","label":"Snapshot","costs":"yes","when":{"option":"x"}}]`
		for _, later := range []string{
			facts + `,"shreds":"yes"}`,
			strings.Replace(facts, `"no"`, `"sometimes"`, 1) + `}`,
			strings.Replace(facts, `"overwrites":"no",`, "", 1) + `}`,
			strings.Replace(facts, `,"effects":[]`, "", 1) + `}`,
			strings.Replace(facts, `[]`, when, 1) + `}`,
		} {
			_, err = resourcev2.ReadCreateFacts([]byte(later))
			require.Error(t, err, later)
		}
	})
	t.Run("a member, a word or an item of a report costs itself", func(t *testing.T) {
		r, err := resourcev2.DecodeReport(
			[]byte(
				`{"says":"ended","outcome":"succeeded","effect":"all","complete":true,"steps":{"a":1},"reference":{"new":1},
			"objects":[{"label":"Snapshot","relation":"written","reference":{"new":1}},{"kind":"later"}]}`,
			),
		)
		require.NoError(t, err)
		require.Equal(t, resourcev2.Succeeded, r.End.Outcome)
		require.Equal(t, "Snapshot", r.End.Objects[0].Label)
		require.EqualValues(t, 1, r.End.More)
		require.False(t, r.End.Complete)
		r, err = resourcev2.DecodeReport([]byte(`{"says":"ended","outcome":"superseded","effect":"reverted"}`))
		require.NoError(t, err)
		require.Equal(t, resourcev2.Unknown, r.End.Outcome)
		require.Equal(t, resourcev2.EffectUnknown, r.End.Effect)
		r, err = resourcev2.DecodeReport([]byte(`{"says":"going","state":"asking","question":{"text":"?"}}`))
		require.NoError(t, err)
		require.NotNil(t, r.Going)
		for _, none := range []string{`{}`, `null`, `{"paused":"notAllowed"}`, `{"says":"later"}`} {
			_, err = resourcev2.DecodeReport([]byte(none))
			require.Error(t, err, none)
		}
	})
	t.Run("a record that cannot be read costs itself", func(t *testing.T) {
		raw, err := resourcev2.Finished(
			resourcev2.RunEnd{Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectAll},
		).Encode()
		require.NoError(t, err)
		a, err := answerOf(
			&resourcepb.RunAnswer{
				Answer: &resourcepb.RunAnswer_Report{
					Report: &resourcepb.RunReport{ReportJson: raw, Record: []byte("\xff\x01")},
				},
			},
		)
		require.NoError(t, err)
		require.Equal(t, resourcev2.Succeeded, a.Report.End.Outcome)
		require.Nil(t, a.Report.End.Record)
	})
}

func TestACreateMustSayItsFacts(t *testing.T) {
	_, err := resourcev2.NewController(resourcev2.Config[noteClient]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, nil
		},
		Registrations: []resourcev2.Registration[noteClient]{
			{
				Type: "note",
				Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
					return resourcev2.RunReport{}, nil
				},
				CreateFacts: resourcev2.CreateFacts{
					Naming:      resourcev2.NamedByPerson,
					Overwrites:  resourcev2.No,
					AnswersOnce: resourcev2.No,
				},
			},
		},
	})
	require.ErrorContains(t, err, "effects")
}

func TestLongReportsKeepTheirEnd(t *testing.T) {
	var many []resourcev2.RunObject
	for range 20_000 {
		many = append(many, resourcev2.RunObject{Label: strings.Repeat("x", 200)})
	}
	p, err := resourcev2.ToProtoRunAnswer(
		resourcev2.RunAnswer{
			Report: new(resourcev2.Finished(resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectSome,
				Reason: &resourcev2.Reason{
					Message: "why",
				}, RunFacts: resourcev2.RunFacts{Objects: many, Complete: true}})),
		},
	)
	require.NoError(t, err)
	require.LessOrEqual(t, len(p.GetReport().GetReportJson()), resourcev2.MaxReportBytes)
	a, err := answerOf(p)
	require.NoError(t, err)
	require.Equal(t, "why", a.Report.End.Reason.Message)
	require.Equal(t, 20_000, int(a.Report.End.More)+len(a.Report.End.Objects))
	require.False(t, a.Report.End.Complete)
}
