package plugin

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A provider that is no Controller bounds nothing, and a later one has words of its own.
func TestADirectProviderIsReadLikeAController(t *testing.T) {
	long := resourcev2.RunReport{
		Handle: resourcev2.Handle{Format: 1, Data: make([]byte, resourcev2.MaxHandleBytes+1)},
		End: &resourcev2.RunEnd{
			Outcome: resourcev2.Failed, Effect: resourcev2.EffectAll,
			Reason: &resourcev2.Reason{Code: "CONFLICT", Message: strings.Repeat("x", 200<<10)},
		},
	}
	p, err := resourcev2.ToProtoRunAnswer(resourcev2.RunAnswer{Report: &long})
	require.NoError(t, err)
	a, err := answerOf(p)
	require.NoError(t, err)
	require.Equal(t, resourcev2.Failed, a.Report.End.Outcome)
	require.Empty(t, a.Report.Handle.Data)
	a, err = answerOf(&resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Paused{Paused: "restart"}})
	require.NoError(t, err)
	require.Equal(t, resourcev2.PausedNoContact, a.Paused)
	// Its refusal is proof too, and must arrive.
	p, err = resourcev2.ToProtoRunAnswer(resourcev2.RunAnswer{
		Refused: &resourcev2.Refusal{Reason: resourcev2.Reason{Code: "CONFLICT", Message: "a\xffb"}},
	})
	require.NoError(t, err)
	_, err = proto.Marshal(p)
	require.NoError(t, err)
	require.Equal(t, "ab", p.GetRefused().GetMessage())
}

// A Controller bounds a report, and the wire bounds it again. The warning about the handle stays.
func TestBoundedTwiceSaysTheSame(t *testing.T) {
	report := resourcev2.Finished(resourcev2.RunEnd{
		Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectAll,
		RunFacts: resourcev2.RunFacts{Warnings: slices.Repeat([]string{"w"}, 40)},
	})
	report.Handle = resourcev2.Handle{Format: 1, Data: make([]byte, resourcev2.MaxHandleBytes+1)}
	c := notes(t, resourcev2.Registration[noteClient]{
		Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			return report, nil
		},
	}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.Len(t, a.Report.End.Warnings, 32)
	require.Contains(t, a.Report.End.Warnings[0], "handle")
}

// "Kept" takes no change back that was seen, and is learned where nothing was known.
func TestKeptTakesNoChangeBack(t *testing.T) {
	end := func(change string) resourcev2.RunEnd {
		return resourcev2.RunEnd{Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectAll, RunFacts: resourcev2.RunFacts{
			Objects: []resourcev2.RunObject{{Label: "Snapshot", Effect: "s", Change: change}},
		}}
	}
	require.Equal(t, "created", end("created").Joined(end("kept")).Objects[0].Change)
	require.Equal(t, "kept", end("").Joined(end("kept")).Objects[0].Change)
}

// A provider with Write and without Mutate is admitted for a write, and not for a mutation.
func TestAWriteNeedsNoMutate(t *testing.T) {
	facts, err := json.Marshal(harmless)
	require.NoError(t, err)
	provider := &writeOnly{catalog: resourcev2.Catalog{
		Provider: "p", Revision: "1", Coverage: resourcev2.Coverage{Kind: "complete"},
		Types: []resourcev2.ResourceType{{
			Type: "note", DefaultRepresentation: "native",
			Representations: []resourcev2.Representation{{ID: "native", Revision: "1"}},
			Capabilities:    []resourcev2.Capability{{Operation: resourcev2.OperationCreate, Scope: resourcev2.QueryScope{}}},
			Writes:          []resourcev2.WriteDeclaration{{Verb: resourcev2.VerbCreate, Consent: facts}},
		}},
	}}
	ctx := resourcev2.WithCatalogRevision(t.Context(), "1")
	_, err = resourcev2.AdmitOperation(ctx, provider, resourcev2.WriteRequest{WriteHead: noteHead("A")})
	require.NoError(t, err)
}

type writeOnly struct {
	cutWriter

	catalog resourcev2.Catalog
}

func (w *writeOnly) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return w.catalog, nil
}

// RunAnswer has exactly one of the three. What says none is an error, also when the arm of a pause is there and empty.
func TestAnAnswerThatSaysNothingIsAnError(t *testing.T) {
	for name, p := range map[string]*resourcepb.RunAnswer{
		"no answer":     (&resourcepb.ObserveRunResponse{}).GetAnswer(),
		"no arm":        {},
		"an empty word": {Answer: &resourcepb.RunAnswer_Paused{}},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := answerOf(p)
			require.Error(t, err, "report %v, refused %v, paused %q", a.Report, a.Refused, a.Paused)
		})
	}
}
