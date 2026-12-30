package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func testText(s string) resourcev2.Value { return resourcev2.Value{Kind: "string", String: s} }

func TestAnEndAlwaysArrives(t *testing.T) {
	control := strings.Repeat("\x01", 1<<20)
	fields := map[string]string{}
	for i := range 40 {
		fields[fmt.Sprintf("%02d", i)+control] = control
	}
	many := make([]string, 40)
	for i := range many {
		many[i] = control
	}
	rec := func(v resourcev2.Value) *resourcev2.Record {
		if v.Kind != "map" { // The root of a body is a map, or the record is dropped for that alone.
			v = resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"x": v}}
		}
		return &resourcev2.Record{Reference: *testRef("a"), Body: v}
	}
	end := func(f resourcev2.RunFacts, r *resourcev2.Reason) resourcev2.RunReport {
		return resourcev2.Finished(
			resourcev2.RunEnd{Outcome: resourcev2.Succeeded, Effect: resourcev2.EffectAll, Reason: r, RunFacts: f},
		)
	}
	handle := func(n int) resourcev2.Handle { return resourcev2.Handle{Format: 1, Data: make([]byte, n)} }
	with := func(r resourcev2.RunReport, h resourcev2.Handle) resourcev2.RunReport { r.Handle = h; return r }
	cases := map[string]resourcev2.RunReport{
		"every text of control characters": with(
			end(
				resourcev2.RunFacts{
					Reference: testRef(strings.Repeat("a", 3900)),
					Warnings:  many,
					Objects:   []resourcev2.RunObject{{Label: control}},
				},
				&resourcev2.Reason{Word: control, Message: control, Fields: fields},
			),
			handle(resourcev2.MaxHandleBytes),
		),
		"a body that is not UTF-8": end(resourcev2.RunFacts{Record: rec(testText("a\xffb"))}, nil),
		"a map key that is not UTF-8": end(
			resourcev2.RunFacts{
				Record: rec(resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"a\xff": testText("x")}}),
			},
			nil,
		),
		"an ID that is not UTF-8": end(
			resourcev2.RunFacts{
				Reference: testRef("a\xffb"),
				Record:    &resourcev2.Record{Reference: *testRef("a\xffb"), Body: testText("x")},
			},
			nil,
		),
		"more at its limit": end(
			resourcev2.RunFacts{More: math.MaxUint32, Objects: make([]resourcev2.RunObject, 9000)},
			nil,
		),
		"going, effect is a page": with(
			resourcev2.Going(resourcev2.Handle{}, resourcev2.RunStatus{Effect: resourcev2.Effect(control)}),
			handle(3),
		),
		"going, state is a page": with(
			resourcev2.Going(resourcev2.Handle{}, resourcev2.RunStatus{State: resourcev2.State(control)}),
			handle(3),
		),
		"cannot tell with a long handle": {
			Cannot: &resourcev2.CannotReport{},
			Handle: handle(resourcev2.MaxHandleBytes + 1),
		},
	}
	for _, n := range []int{-1, 0, 1} {
		cases[fmt.Sprint("handle ", n)] = with(end(resourcev2.RunFacts{}, nil), handle(resourcev2.MaxHandleBytes+n))
	}
	backs := []int{0, 40, 100, 150, 180, 200, 250, 300, 1000, 10 << 10, 20 << 10, 200 << 10, 12 << 20, 20 << 20}
	for _, back := range backs {
		cases[fmt.Sprint("record ", back, " bytes under 32 MiB")] = with(
			end(resourcev2.RunFacts{Record: rec(testText(strings.Repeat("x", resourcev2.MaxMessageBytes-back)))}, nil),
			handle(resourcev2.MaxHandleBytes),
		)
	}
	for name, report := range cases {
		t.Run(name, func(t *testing.T) {
			c := notes(t, resourcev2.Registration[noteClient]{
				Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
					return report, nil
				},
			}, &noteClient{place: "A"})
			ctx, _ := started(t, c)
			head := noteHead("A")
			a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
			if err != nil {
				t.Errorf("the answer is lost: %.200v", err)
				again, failed := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
				t.Logf("a look: %v %.200v", again, failed)
				return
			}
			if (a.Report.End != nil) != (report.End != nil) {
				t.Errorf("%v became %v", report, a.Report)
			}
			if f := a.Report.End; f != nil {
				t.Logf(
					"warnings %d, objects %d, more %d, record %v, reference %v",
					len(f.Warnings),
					len(f.Objects),
					f.More,
					f.Record != nil,
					f.Reference != nil,
				)
				if report.End.More == math.MaxUint32 {
					require.Equal(t, uint32(math.MaxUint32), f.More, "it began again at 0")
				}
			}
		})
	}
}

func TestTextsAtTheirLimit(t *testing.T) {
	for _, n := range []int{255, 256, 257} {
		for _, r := range []string{"x", "é", "€", "<"} {
			text := strings.Repeat(r, 300)[:n]
			c := notes(
				t,
				resourcev2.Registration[noteClient]{
					Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
						return testEnd(
							resourcev2.Succeeded,
							resourcev2.EffectAll,
							resourcev2.RunFacts{
								Warnings: []string{text},
								Objects: []resourcev2.RunObject{
									{Label: text},
									{Reference: testRef(strings.Repeat("i", 3700+n))},
								},
							},
						), nil
					},
				},
				&noteClient{place: "A"},
			)
			ctx, _ := started(t, c)
			a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
			require.NoError(t, err)
			require.LessOrEqual(t, len(a.Report.End.Warnings[0]), 256)
			require.Equal(t, strings.ToValidUTF8(text[:min(n, 256)], ""), a.Report.End.Objects[0].Label)
			require.Len(t, a.Report.End.Objects, 2)
		}
	}
}

// Section 4.2: lists are read item by item, and a lost item is counted.
func TestAListOfTextsIsReadItemByItem(t *testing.T) {
	r, err := resourcev2.DecodeReport(
		[]byte(
			`{"says":"ended","outcome":"succeeded","effect":"all","complete":true,` +
				`"warnings":["It is open to the internet.",{"text":"later","level":"high"}]}`,
		),
	)
	require.NoError(t, err)
	require.Equal(t, []string{"It is open to the internet."}, r.End.Warnings)
	r, err = resourcev2.DecodeReport([]byte(`{"says":"going","waits":["a person",{"text":"later"}]}`))
	require.NoError(t, err)
	require.Equal(t, []string{"a person"}, r.Going.Waits)
}

// Section 7, way C: a new kind of member inside a reason costs itself, and not the sentence.
func TestAReasonIsReadMemberByMember(t *testing.T) {
	r, err := resourcev2.DecodeReport(
		[]byte(
			`{"says":"ended","outcome":"failed","effect":"none",` +
				`"reason":{"code":"CONFLICT","message":"The name is taken.","fields":{"/name":{"text":"taken"}}}}`,
		),
	)
	require.NoError(t, err)
	require.NotNil(t, r.End.Reason)
	require.Equal(t, "The name is taken.", r.End.Reason.Message)
}

// The host's side: what cannot be sent is said to be refused, or at least to be unknown, and never sent.
func TestARequestThatCannotBeSent(t *testing.T) {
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
	name := noteHead("A")
	name.Name = "a\xff"
	for what, in := range map[string]resourcev2.WriteRequest{
		"a name that is not UTF-8":   {WriteHead: name},
		"an input that is not UTF-8": {WriteHead: noteHead("A"), Input: testText("a\xff")},
		"an input of 33 MiB":         {WriteHead: noteHead("A"), Input: testText(strings.Repeat("x", 33<<20))},
		"an input just under 32 MiB": {WriteHead: noteHead("A"), Input: testText(strings.Repeat("x", 32<<20-60))},
	} {
		_, err := c.Write(ctx, in)
		if err == nil || !resourcev2.IsWriteRefused(err) {
			t.Errorf("%s: handler asked %d, no proof: %.150v", what, asked, err)
		}
	}
	require.Zero(t, asked)
}

func TestARefusalAtItsLimit(t *testing.T) {
	c := notes(
		t,
		resourcev2.Registration[noteClient]{
			Create: func(context.Context, *noteClient, resourcev2.WriteRequest) (resourcev2.RunReport, error) {
				return resourcev2.RunReport{}, errors.Join(
					errors.New("x"),
					resourcev2.Refuse(
						"no such code",
						strings.Repeat("€", 5000),
						map[string]string{strings.Repeat("k", 300) + "1": "\xff", strings.Repeat("k", 300) + "2": ""},
					),
				)
			},
		},
		&noteClient{place: "A"},
	)
	ctx, _ := started(t, c)
	a, err := c.Write(ctx, resourcev2.WriteRequest{WriteHead: noteHead("A")})
	require.NoError(t, err)
	require.NotNil(t, a.Refused)
	t.Logf("%d bytes, fields %d, code %s", len(a.Refused.Message), len(a.Refused.Fields), a.Refused.Code)
}

// What NewController takes, the host can read: a fact is never refused by the host alone.
func TestTheFactsOfTheSDKAreReadByTheHost(t *testing.T) {
	labels := map[string]string{"not UTF-8": "Snap\xffshot", "HTML": "a<b>&\u2028", "huge": strings.Repeat("x", 1<<20)}
	for name, label := range labels {
		facts := harmless
		facts.Effects = []resourcev2.SideEffect{{ID: "s", Does: "creates", Label: label, Costs: resourcev2.No}}
		cfg := noteConfig(
			&noteClient{},
			false,
			resourcev2.Registration[noteClient]{Type: "note", Create: storesNothing, CreateFacts: facts},
		)
		if _, err := resourcev2.NewController(cfg); err != nil {
			continue // Said to the author.
		}
		c := serveNotes(t, cfg)
		catalog, err := catalogOf(t, c, "one")
		require.NoError(t, err)
		if _, err = resourcev2.ReadCreateFacts(catalog.Types[0].Writes[0].Consent); err != nil {
			t.Errorf("%s: the SDK took it, and the host says %v", name, err)
		}
	}
}

func TestAnEmptyMessageOfAWrite(t *testing.T) {
	c := notes(t, resourcev2.Registration[noteClient]{Create: storesNothing}, &noteClient{place: "A"})
	ctx, _ := started(t, c)
	head, _ := resourcev2.ToProtoWriteHead(noteHead("A"))
	noRoute := &resourcepb.WriteHead{RunId: head.GetRunId(), Verb: "create", Target: head.GetTarget()}
	for _, in := range []*resourcepb.WriteInput{nil, {}, {Head: &resourcepb.WriteHead{}}, {Head: noRoute}} {
		_, err := c.call(ctx, &resourcepb.Request{Operation: &resourcepb.Request_Write{Write: in}})
		require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
	}
}
