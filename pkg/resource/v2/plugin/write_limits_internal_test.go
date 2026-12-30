package plugin

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func looked(t *testing.T, first, later resourcev2.RunEnd) resourcev2.RunEnd {
	t.Helper()
	facts := harmless
	facts.Naming, facts.Effects = resourcev2.NamedByEither, paid
	c := notes(t, resourcev2.Registration[noteClient]{CreateFacts: facts,
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return resourcev2.Finished(first), nil
		},
		ObserveRun: func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
			return resourcev2.Finished(later), nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head := noteHead("A")
	_, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
	require.NoError(t, err)
	a, err := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
	require.NoError(t, err)
	return *a.Report.End
}

func TestALaterLookTakesNothingBack(t *testing.T) {
	snapshot := resourcev2.RunObject{Label: "Snapshot", Effect: "s"}
	at := func(id string) *resourcev2.ResourceReference {
		return &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: id}}
	}
	end := looked(
		t,
		resourcev2.RunEnd{
			Outcome:  resourcev2.Succeeded,
			Effect:   resourcev2.EffectAll,
			RunFacts: resourcev2.RunFacts{Objects: []resourcev2.RunObject{snapshot}, Warnings: []string{"costs"}},
		},
		resourcev2.RunEnd{
			Outcome: resourcev2.Succeeded,
			Effect:  resourcev2.EffectAll,
			RunFacts: resourcev2.RunFacts{
				Objects: []resourcev2.RunObject{
					{Reference: at("s-1"), Label: "Snapshot", Effect: "s"},
					{Reference: at("x"), Label: "Other"},
				},
				Complete: true,
			},
		},
	)
	require.Len(t, end.Objects, 2, "the same object is one")
	require.Equal(t, "s-1", end.Objects[0].Reference.Address.ID)
	require.Equal(t, []string{"costs"}, end.Warnings)
	require.True(t, end.Complete)

	end = looked(
		t,
		resourcev2.RunEnd{
			Outcome:  resourcev2.Unknown,
			Effect:   resourcev2.EffectSome,
			RunFacts: resourcev2.RunFacts{Reference: at("a"), Objects: []resourcev2.RunObject{snapshot}},
		},
		resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectUnknown},
	)
	require.Equal(t, resourcev2.Failed, end.Outcome)
	require.Equal(t, resourcev2.EffectSome, end.Effect)
	require.Equal(t, "a", end.Reference.Address.ID)
	require.Len(t, end.Objects, 1)

	end = looked(t,
		resourcev2.RunEnd{Outcome: resourcev2.Unknown, Effect: resourcev2.EffectSome},
		resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectNone})
	require.Equal(t, resourcev2.EffectSome, end.Effect, "what was changed is told as nothing")
}

func TestOneBadTypeCostsOnlyItsCreate(t *testing.T) {
	representation := resourcev2.Representation{ID: "native", Revision: "1"}
	mutated := 0
	cfg := noteConfig(&noteClient{}, false)
	cfg.Catalog = func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
		out := resourcev2.Catalog{Provider: "p", Revision: "1", Coverage: resourcev2.Coverage{Kind: "complete"}}
		for _, name := range []string{"note", "silent", "blind"} {
			out.Types = append(
				out.Types,
				resourcev2.ResourceType{
					Type:                  name,
					Representations:       []resourcev2.Representation{representation},
					DefaultRepresentation: "native",
					Capabilities: []resourcev2.Capability{
						{Operation: resourcev2.OperationCreate, Scope: resourcev2.QueryScope{}},
						{Operation: resourcev2.OperationDelete, Scope: resourcev2.QueryScope{}},
					},
				},
			)
		}
		return out, nil
	}
	cfg.ResolveRegistration = func(
		_ context.Context, _ resourcev2.AccessRoute, typ string,
	) (resourcev2.Registration[noteClient], error) {
		r := resourcev2.Registration[noteClient]{Type: typ, Create: storesNothing, CreateFacts: harmless,
			Mutate: func(context.Context, *noteClient, resourcev2.MutationRequest) (resourcev2.Record, error) {
				mutated++
				return resourcev2.Record{}, nil
			}}
		switch typ {
		case "silent":
			r.CreateFacts = resourcev2.CreateFacts{}
		case "blind":
			r.ObserveRun = func(context.Context, *noteClient, resourcev2.RunRef) (resourcev2.RunReport, error) {
				return resourcev2.CannotTell(), nil
			}
		}
		return r, nil
	}
	c := serveNotes(t, cfg)
	catalog, unread := catalogOf(t, c, "one")
	require.NoError(t, unread)
	require.Len(t, catalog.Types, 3)
	require.Len(t, catalog.Types[0].Writes, 1)
	require.Len(t, catalog.Types[0].Capabilities, 2)
	ctx := resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
	for _, typ := range catalog.Types[1:] {
		require.Empty(t, typ.Writes)
		require.Len(t, typ.Capabilities, 1)
		require.Equal(t, resourcev2.OperationDelete, typ.Capabilities[0].Operation)
		head := noteHead("")
		head.Target.Type, head.Name = typ.Type, "x"
		a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
		require.NoError(t, err)
		require.False(t, a.Refused.Asked)
		_, err = c.Mutate(ctx, resourcev2.MutationRequest{
			Route: head.Route, Operation: "create", Input: resourcev2.Value{Kind: "null"},
			Reference: resourcev2.ResourceReference{
				Address: resourcev2.ResourceAddress{Provider: "p", Authority: "h", Type: typ.Type, ID: "x"},
			},
		})
		require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
	}
	require.Zero(t, mutated, "a create that says nothing went by Mutate")
}

func TestAPlaceIsNoURL(t *testing.T) {
	require.False(t, types.ValidPlace("https://admin:hunter2@ceph.local:8443"))
	for _, good := range []string{"ceph.local:8443", "123456789012", "account:A", "me@example.com"} {
		require.True(t, types.ValidPlace(good), good)
	}
}

func TestAnEndOutlivesItsFacts(t *testing.T) {
	for name, r := range map[string]resourcev2.Record{
		"a long ID": {Reference: resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{ID: strings.Repeat("x", 300<<10)},
		}},
		"a huge record": {
			Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: "a"}},
			Body: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
				"x": {Kind: "string", String: strings.Repeat("x", 40<<20)},
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := notes(
				t,
				resourcev2.Registration[noteClient]{
					Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
						report := resourcev2.Stored(r)
						report.End.Objects = []resourcev2.RunObject{{Reference: &r.Reference}}
						return report, nil
					},
				},
				&noteClient{place: "A"},
			)
			ctx, _ := started(t, c)
			a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
			require.NoError(t, err)
			require.Equal(t, resourcev2.Succeeded, a.Report.End.Outcome)
			require.Nil(t, a.Report.End.Record)
			require.Len(t, a.Report.End.Objects, 1)
		})
	}
}

func TestNoLogLineHasTheSentence(t *testing.T) {
	reason := resourcev2.Reason{
		Code:    "CONFLICT",
		Word:    "taken",
		Message: "hunter2",
		Fields:  map[string]string{"/a": "hunter2"},
	}
	going := resourcev2.Going(
		resourcev2.Handle{},
		resourcev2.RunStatus{Waits: []string{"hunter2"}, RunFacts: resourcev2.RunFacts{Warnings: []string{"hunter2"}}},
	)
	ended := resourcev2.Finished(
		resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectNone, Reason: &reason},
	)
	for _, v := range []any{
		reason, &reason, resourcev2.Refusal{Reason: reason}, &resourcev2.Refusal{Reason: reason},
		going, ended, resourcev2.RunAnswer{Report: &ended},
	} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			require.NotContains(t, fmt.Sprintf(verb, v), "hunter2", "%T %s", v, verb)
		}
	}
	require.Contains(t, fmt.Sprint(ended), "CONFLICT")
	require.Contains(t, fmt.Sprint(ended), "failed")
}

func TestOneEffectHasOneMeaning(t *testing.T) {
	other := harmless
	other.Effects = []resourcev2.SideEffect{{ID: "s", Does: "removes", Label: "Old one", Costs: resourcev2.No}}
	facts := harmless
	facts.Effects = paid
	_, err := resourcev2.NewController(noteConfig(
		&noteClient{},
		false,
		resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: facts},
		resourcev2.Registration[noteClient]{
			Type:        "note",
			Connection:  "one",
			Create:      storesNothing,
			CreateFacts: other,
		},
	))
	require.ErrorContains(t, err, "two meanings")
	twice := harmless
	twice.Effects = append(append([]resourcev2.SideEffect{}, paid...), other.Effects...)
	require.Equal(t, "effects", twice.Unsaid())
	_, err = resourcev2.NewController(noteConfig(
		&noteClient{},
		false,
		resourcev2.Registration[noteClient]{Type: "note", Connection: "two", Create: storesNothing, CreateFacts: facts},
		resourcev2.Registration[noteClient]{
			Type:        "note",
			Connection:  "one",
			Create:      storesNothing,
			CreateFacts: other,
		},
	))
	require.NoError(t, err, "two connections do not meet")
}

func TestTheCodeOfAnEndIsACode(t *testing.T) {
	end := looked(
		t,
		resourcev2.RunEnd{
			Outcome: resourcev2.Failed,
			Effect:  resourcev2.EffectNone,
			Reason:  &resourcev2.Reason{Code: "password hunter2"},
		},
		resourcev2.RunEnd{Outcome: resourcev2.Failed, Effect: resourcev2.EffectNone},
	)
	require.Equal(t, "INTERNAL", end.Reason.Code)
}
