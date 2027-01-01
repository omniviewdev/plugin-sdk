package signals_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The golden files of the service are in testdata/wire, and each is the deterministic protobuf message of one message
// of the wire, as a plugin or a host would send it: <name>.pb. They are kept beside the golden frames and not in their
// folder, whose test says that every file in it is a frame. UPDATE_GOLDEN=1 go test ./pkg/signals -run WireGolden
// writes them.
const wireGoldenDir = "testdata/wire"

// A wireGolden is one message of the wire. build makes it from Go values, and rebuild reads a decoded message back into
// those values, checks them against what went in, and makes the message again, so that the bytes are the same.
type wireGolden struct {
	name    string
	root    string
	build   func(t testing.TB) proto.Message
	empty   func() proto.Message
	rebuild func(t testing.TB, decoded proto.Message) proto.Message
}

// valid is what every type that crosses the wire has.
type valid interface{ Validate() error }

// as returns the message as the type that a case of wireGoldens knows that it is.
func as[T proto.Message](t testing.TB, m proto.Message) T {
	t.Helper()
	v, ok := m.(T)
	require.True(t, ok)
	return v
}

// through reads the message into Go values, checks that they are the values that went in and that they are valid, and
// returns the message that they make.
func through[G valid, M proto.Message](t testing.TB, m M, want G, from func(M) (G, error), to func(G) M) M {
	t.Helper()
	got, err := from(m)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.NoError(t, got.Validate())
	return to(got)
}

func wireCatalog() signals.Catalog {
	recipe := validRecipe()
	withRecipe := descriptorWith(func(d *signals.Descriptor) {
		d.ID, recipe.ID, recipe.Unit = "cpu.recipe", "cpu.recipe", d.Unit
		d.Recipe = &recipe
		d.RangeReuse, d.RangeToCurrent = true, true
	})
	logs := signals.Descriptor{
		ID: "pod.logs", Kind: signals.KindLogs, Display: "Logs", Stream: true,
		Applies: signals.Applies{Targets: []signals.Target{{Provider: "alpha", Type: "core/v1/*"}}},
		Source: signals.Source{
			PluginID: "alpha", ConnectionID: "prod", ProviderID: "grafana", DatasourceUID: "d1", DatasourceKind: "loki",
		},
	}
	logs.Dimensions, logs.Options = controls()
	logs.SelectsRows = true
	return signals.Catalog{
		Descriptors: []signals.Descriptor{validDescriptor(), withRecipe, logs}, Epoch: "epoch-7",
		Evaluators: []signals.Evaluator{promql("d1")},
	}
}

func wireQueryRequest(change func(*signals.QueryRequest)) signals.QueryRequest {
	r := validRequest()
	r.Subjects = []signals.QuerySubject{
		subject(0), {PluginID: testPlugin, Subject: container("api-1", "main")},
		{PluginID: testPlugin, Subject: clusterWide()},
	}
	r.Signals = []string{"cpu_usage", "memory.working_set"}
	recipe := validRecipe()
	recipe.ID, recipe.Unit = r.Signals[0], unit.Cores
	r.Recipes = []signals.Recipe{recipe}
	r.Datasource = "d1"
	change(&r)
	return r
}

func wireResponse(t testing.TB) signals.QueryResponse {
	return signals.QueryResponse{
		Frames:     []signals.Frame{numericFrame(t, 4), gridSeries(t, 6), logsFrame(t, 5)},
		NextCursor: "next-page",
	}
}

func wireStreamFrame(t testing.TB) signals.Frame {
	b := signals.NewLogs(signals.LogsSpec{Rows: 3, Stream: &signals.Stream{Seq: 42, FirstSubject: 7, FirstSource: 11}})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	source, err := b.AddSource("api-1/main", pod, true, signals.Label{Key: "container", Value: "main"})
	require.NoError(t, err)
	for i := range 3 {
		b.Line(signals.Line{Source: source, Time: int64(testStart + i*1000), Body: []byte("line " + strconv.Itoa(i))})
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func wireSelection() signals.Selection {
	return signals.Selection{
		Rules: []signals.SourceRule{
			{DefaultsOnly: true},
			{Text: "api", Where: []signals.DimensionFilter{
				{Key: "namespace", Values: []string{"default", "kube-system"}},
				{Key: "container", Values: []string{"init"}, Not: true},
			}},
		},
		Include: []string{"api-1/main"},
		Exclude: []string{"api-1/sidecar", "api-2/main"},
		Limit:   40,
	}
}

func wireOpen() signals.OpenRequest {
	return openWith(func(r *signals.OpenRequest) {
		r.Selection = wireSelection()
		r.Since, r.Tail, r.Previous = testStart, 500, true
	})
}

func wireSourcesRequest() signals.SourcesRequest {
	return signals.SourcesRequest{
		Text:   "api",
		Where:  []signals.DimensionFilter{{Key: "namespace", Values: []string{"default"}}},
		States: []signals.SourceState{signals.StateStreaming, signals.StateWaiting},
		Cursor: "cursor", Limit: 50,
	}
}

func wireFacetPage() signals.FacetValuePage {
	return signals.FacetValuePage{
		Values: []signals.FacetValue{{Value: "default", Count: new(3)}, {Value: "kube-system"}}, Next: "after-kube-system",
	}
}

func wireSummary() signals.SessionEvent {
	return signals.SessionEvent{
		Kind: signals.SessionSummary,
		Summary: signals.Summary{
			Total: new(120), Selected: new(20), Waiting: new(0), Dropped: new(3), Streaming: 20, FailureClass: "unavailable",
			Limit: 20, Ceiling: 100, Revision: 9, CatalogStopped: true,
		},
	}
}

func wireSourceEvent() signals.SessionEvent {
	source := validSourceInfo()
	source.State, source.WaitingReason = signals.StateWaiting, signals.WaitingBreaker
	source.FailureCode, source.FailureMessage = "unavailable", "the source is not reachable"
	source.Selected, source.Pinned = true, true
	return signals.SessionEvent{Kind: signals.SessionSource, Source: source}
}

func wireEnd() signals.SessionEvent {
	return signals.SessionEvent{
		Kind: signals.SessionEnded, Cause: signals.EndConnectionLost, Message: "the connection was retired",
	}
}

func wireRetired() signals.SessionEvent {
	retired := signals.Retirement{Subjects: []uint32{7, 9}, Sources: []uint32{11, 12, 13}}
	return signals.SessionEvent{Kind: signals.SessionRetired, Retired: retired}
}

func input(session uint64, in *signalspb.OpenInput) *signalspb.OpenInput {
	in.Session = session
	return in
}

func output(session uint64, out *signalspb.OpenOutput) *signalspb.OpenOutput {
	out.Session = session
	return out
}

func wireGoldens() []wireGolden {
	newInput := func() proto.Message { return new(signalspb.OpenInput) }
	newOutput := func() proto.Message { return new(signalspb.OpenOutput) }
	eventOutput := func(e signals.SessionEvent) wireGolden {
		return wireGolden{
			root:  "OpenOutput",
			empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Event{Event: e.ToProto()}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				out := as[*signalspb.OpenOutput](t, m)
				event := through(t, out.GetEvent(), e, signals.SessionEventFromProto, signals.SessionEvent.ToProto)
				return output(out.GetSession(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Event{Event: event}})
			},
		}
	}
	named := func(name string, g wireGolden) wireGolden { g.name = name; return g }
	cases := []wireGolden{
		{
			name: "describe", root: "DescribeRequest", empty: func() proto.Message { return new(signalspb.DescribeRequest) },
			build: func(testing.TB) proto.Message { return signals.DescribeRequest{Connection: "prod"}.ToProto() },
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				return through(t, as[*signalspb.DescribeRequest](t, m), signals.DescribeRequest{Connection: "prod"},
					signals.DescribeRequestFromProto, signals.DescribeRequest.ToProto)
			},
		},
		{
			name: "catalog", root: "Catalog", empty: func() proto.Message { return new(signalspb.Catalog) },
			build: func(testing.TB) proto.Message { return wireCatalog().ToProto() },
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				return through(t, as[*signalspb.Catalog](t, m), wireCatalog(), signals.CatalogFromProto, signals.Catalog.ToProto)
			},
		},
		queryGolden("query-current", func(*signals.QueryRequest) {}),
		queryGolden("query-range", rangeWindowOf),
		queryGolden("query-rows", rowsWindowOf),
		queryGolden("query-rows-selected", selectedRowsWindowOf),
		{
			name: "response", root: "QueryResponse", empty: func() proto.Message { return new(signalspb.QueryResponse) },
			build: func(t testing.TB) proto.Message { return wireResponse(t).ToProto() },
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				return through(t, as[*signalspb.QueryResponse](t, m), wireResponse(t), signals.QueryResponseFromProto,
					signals.QueryResponse.ToProto)
			},
		},
		{
			name: "open", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_Open{Open: wireOpen().ToProto()}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				in := as[*signalspb.OpenInput](t, m)
				open := through(t, in.GetOpen(), wireOpen(), signals.OpenRequestFromProto, signals.OpenRequest.ToProto)
				return input(in.GetSession(), &signalspb.OpenInput{Input: &signalspb.OpenInput_Open{Open: open}})
			},
		},
		{
			name: "ack", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_Ack{Ack: &signalspb.Ack{Seq: 42}}})
			},
			rebuild: func(_ testing.TB, m proto.Message) proto.Message { return m },
		},
		{
			name: "close", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}})
			},
			rebuild: func(_ testing.TB, m proto.Message) proto.Message { return m },
		},
		{
			name: "update", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_Update{
					Update: &signalspb.UpdateInput{Call: 5, Selection: wireSelection().ToProto()},
				}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				in := as[*signalspb.OpenInput](t, m)
				selection := through(t, in.GetUpdate().GetSelection(), wireSelection(), signals.SelectionFromProto,
					signals.Selection.ToProto)
				return input(in.GetSession(), &signalspb.OpenInput{Input: &signalspb.OpenInput_Update{
					Update: &signalspb.UpdateInput{Call: in.GetUpdate().GetCall(), Selection: selection},
				}})
			},
		},
		{
			name: "list-sources", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_ListSources{
					ListSources: &signalspb.ListSourcesInput{Call: 6, Request: wireSourcesRequest().ToProto()},
				}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				in := as[*signalspb.OpenInput](t, m)
				request := through(t, in.GetListSources().GetRequest(), wireSourcesRequest(), signals.SourcesRequestFromProto,
					signals.SourcesRequest.ToProto)
				return input(in.GetSession(), &signalspb.OpenInput{Input: &signalspb.OpenInput_ListSources{
					ListSources: &signalspb.ListSourcesInput{Call: in.GetListSources().GetCall(), Request: request},
				}})
			},
		},
		{
			name: "list-facet-values", root: "OpenInput", empty: newInput,
			build: func(testing.TB) proto.Message {
				return input(3, &signalspb.OpenInput{Input: &signalspb.OpenInput_ListFacetValues{
					ListFacetValues: &signalspb.ListFacetValuesInput{Call: 7, Request: validFacetValuesRequest().ToProto()},
				}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				in := as[*signalspb.OpenInput](t, m)
				request := through(t, in.GetListFacetValues().GetRequest(), validFacetValuesRequest(),
					signals.FacetValuesRequestFromProto, signals.FacetValuesRequest.ToProto)
				return input(in.GetSession(), &signalspb.OpenInput{Input: &signalspb.OpenInput_ListFacetValues{
					ListFacetValues: &signalspb.ListFacetValuesInput{Call: in.GetListFacetValues().GetCall(), Request: request},
				}})
			},
		},
		{
			name: "stream-frame", root: "OpenOutput", empty: newOutput,
			build: func(t testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Frame{Frame: wireStreamFrame(t).ToProto()}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				out := as[*signalspb.OpenOutput](t, m)
				frame, err := signals.FromProto(out.GetFrame())
				require.NoError(t, err)
				require.Equal(t, wireStreamFrame(t), frame)
				return output(out.GetSession(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Frame{Frame: frame.ToProto()}})
			},
		},
		named("event-source", eventOutput(wireSourceEvent())),
		named("event-summary", eventOutput(wireSummary())),
		named("event-retired", eventOutput(wireRetired())),
		named("end", eventOutput(wireEnd())),
		{
			name: "opened", root: "OpenOutput", empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
			},
			rebuild: func(_ testing.TB, m proto.Message) proto.Message { return m },
		},
		{
			name: "refused", root: "OpenOutput", empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Refused{Refused: &signalspb.Failure{Code: 5}}})
			},
			rebuild: func(_ testing.TB, m proto.Message) proto.Message { return m },
		},
		{
			name: "sources", root: "OpenOutput", empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListSources{
					ListSources: &signalspb.ListSourcesOutput{
						Call: 6, Result: &signalspb.ListSourcesOutput_Page{Page: validSourcePage().ToProto()},
					}}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				out := as[*signalspb.OpenOutput](t, m)
				page := through(t, out.GetListSources().GetPage(), validSourcePage(), signals.SourcePageFromProto,
					signals.SourcePage.ToProto)
				return output(out.GetSession(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListSources{
					ListSources: &signalspb.ListSourcesOutput{
						Call: out.GetListSources().GetCall(), Result: &signalspb.ListSourcesOutput_Page{Page: page},
					},
				}})
			},
		},
		{
			name: "facet-values", root: "OpenOutput", empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListFacetValues{
					ListFacetValues: &signalspb.ListFacetValuesOutput{
						Call: 7, Result: &signalspb.ListFacetValuesOutput_Page{Page: wireFacetPage().ToProto()},
					},
				}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				out := as[*signalspb.OpenOutput](t, m)
				page := through(t, out.GetListFacetValues().GetPage(), wireFacetPage(), signals.FacetValuePageFromProto,
					signals.FacetValuePage.ToProto)
				return output(out.GetSession(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListFacetValues{
					ListFacetValues: &signalspb.ListFacetValuesOutput{
						Call: out.GetListFacetValues().GetCall(), Result: &signalspb.ListFacetValuesOutput_Page{Page: page},
					},
				}})
			},
		},
		{
			name: "applied", root: "OpenOutput", empty: newOutput,
			build: func(testing.TB) proto.Message {
				return output(3, &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Update{Update: &signalspb.UpdateOutput{
					Call: 5, Result: &signalspb.UpdateOutput_Applied{
						Applied: signals.SelectionResult{Revision: 4, Limit: 40}.ToProto(),
					},
				}}})
			},
			rebuild: func(t testing.TB, m proto.Message) proto.Message {
				out := as[*signalspb.OpenOutput](t, m)
				applied := through(t, out.GetUpdate().GetApplied(), signals.SelectionResult{Revision: 4, Limit: 40},
					signals.SelectionResultFromProto, signals.SelectionResult.ToProto)
				return output(out.GetSession(), &signalspb.OpenOutput{Output: &signalspb.OpenOutput_Update{
					Update: &signalspb.UpdateOutput{
						Call: out.GetUpdate().GetCall(), Result: &signalspb.UpdateOutput_Applied{Applied: applied},
					}}})
			},
		},
	}
	return append(cases, configureGoldens()...)
}

func rangeWindowOf(r *signals.QueryRequest) {
	r.Window = signals.ReadWindow{Range: &signals.Window{From: testStart, To: testStart + 40*testStep, Step: testStep}}
}

func rowsWindowOf(r *signals.QueryRequest) {
	r.Window = signals.ReadWindow{Rows: &signals.RowsRead{
		Since: testStart, Until: testStart + testStep, Limit: 200, Cursor: "page-2", Order: signals.OrderOldestFirst,
	}}
}

func selectedRowsWindowOf(r *signals.QueryRequest) {
	rowsWindowOf(r)
	selection := wireSelection()
	r.Window.Rows.Selection = &selection
}

func queryGolden(name string, window func(*signals.QueryRequest)) wireGolden {
	return wireGolden{
		name: name, root: "QueryRequest", empty: func() proto.Message { return new(signalspb.QueryRequest) },
		build: func(testing.TB) proto.Message { return wireQueryRequest(window).ToProto() },
		rebuild: func(t testing.TB, m proto.Message) proto.Message {
			return through(t, as[*signalspb.QueryRequest](t, m), wireQueryRequest(window), signals.QueryRequestFromProto,
				signals.QueryRequest.ToProto)
		},
	}
}

func TestWireGoldenFilesAreWhatTheConversionsWrite(t *testing.T) {
	update := os.Getenv(updateGolden) != ""
	if update {
		require.NoError(t, os.MkdirAll(wireGoldenDir, goldenDirMode))
	}
	for _, tc := range wireGoldens() {
		t.Run(tc.name, func(t *testing.T) {
			got := marshal(t, tc.build(t))
			path := filepath.Join(wireGoldenDir, tc.name+".pb")
			if update {
				require.NoError(t, os.WriteFile(path, got, goldenFileMode))
				return
			}
			want, err := os.ReadFile(path)
			require.NoError(t, err, "a golden file is missing: run %s=1 go test ./pkg/signals -run WireGolden", updateGolden)
			require.Equal(t, want, got, "%s changed: run %s=1 to write it", path, updateGolden)
		})
	}
}

func TestEveryWireGoldenFileBelongsToACase(t *testing.T) {
	want := make(map[string]bool)
	for _, tc := range wireGoldens() {
		want[tc.name+".pb"] = true
	}
	entries, err := os.ReadDir(wireGoldenDir)
	require.NoError(t, err)
	for _, entry := range entries {
		require.True(t, want[entry.Name()], "%s belongs to no case", entry.Name())
		delete(want, entry.Name())
	}
	require.Empty(t, want, "a case has no golden file")
}

// Every request and every response goes from Go to protobuf and back: the bytes are admitted on the raw wire, decoded,
// read into the values that went in, which are valid, and written again with the bytes that they had.
func TestEveryRequestAndResponseRoundTrips(t *testing.T) {
	for _, tc := range wireGoldens() {
		t.Run(tc.name, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join(wireGoldenDir, tc.name+".pb"))
			require.NoError(t, err)
			require.NoError(t, admit(tc.root, golden), "what a peer sends is admitted on the raw wire")
			decoded := tc.empty()
			require.NoError(t, proto.Unmarshal(golden, decoded))
			require.Equal(t, golden, marshal(t, tc.rebuild(t, decoded)), "the message is written again with the same bytes")
		})
	}
}

func TestAdmissionAllocatesNothingForAMessageItAdmits(t *testing.T) {
	for _, tc := range wireGoldens() {
		golden, err := os.ReadFile(filepath.Join(wireGoldenDir, tc.name+".pb"))
		require.NoError(t, err)
		name := wirePackage + tc.root
		allocs := testing.AllocsPerRun(10, func() { _ = signals.AdmitWire(name, golden) })
		require.Zero(t, allocs, tc.name)
	}
}

// A word that a newer version adds is a number that this version has no word for. The decoder keeps it as no word, and
// Validate refuses what holds it, so that nothing reads it as a word that it is not.
func TestAWordFromANewerVersionIsNotRead(t *testing.T) {
	const newer = 99
	catalog := wireCatalog().ToProto()
	catalog.Descriptors[0].Kind = newer
	query := wireQueryRequest(rowsWindowOf).ToProto()
	query.Window.GetRows().Order = newer
	sources := wireSourcesRequest().ToProto()
	sources.States[0] = newer
	waiting := wireSourceEvent().ToProto()
	waiting.Source.WaitingReason = newer
	state := wireSourceEvent().ToProto()
	state.Source.State = newer
	kind := wireSummary().ToProto()
	kind.Kind = newer
	cause := wireEnd().ToProto()
	cause.Cause = newer

	for name, tc := range map[string]struct {
		decode func() (valid, error)
		rule   signals.Rule
	}{
		"the kind of a signal": {func() (valid, error) { return signals.CatalogFromProto(catalog) }, signals.RuleKind},
		"the order of a read":  {func() (valid, error) { return signals.QueryRequestFromProto(query) }, signals.RuleWindow},
		"a state asked for": {
			func() (valid, error) { return signals.SourcesRequestFromProto(sources) }, signals.RuleEnum,
		},
		"a waiting reason":      {func() (valid, error) { return signals.SessionEventFromProto(waiting) }, signals.RuleEnum},
		"the state of a source": {func() (valid, error) { return signals.SessionEventFromProto(state) }, signals.RuleEnum},
		"the kind of a report":  {func() (valid, error) { return signals.SessionEventFromProto(kind) }, signals.RuleEnum},
		"the cause of an end":   {func() (valid, error) { return signals.SessionEventFromProto(cause) }, signals.RuleEnum},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := tc.decode()
			require.NoError(t, err, "a word that is not known is kept as no word and is not a refusal of the decoder")
			requireRule(t, got.Validate(), tc.rule)
		})
	}
}

func TestADecoderChecksTheCountsOfAMessageThatDidNotComeFromTheWire(t *testing.T) {
	over := func(n int) []*signalspb.SignalDescriptor { return make([]*signalspb.SignalDescriptor, n) }
	subjects := make([]*signalspb.QuerySubject, signals.MaxSubjects+1)
	frames := make([]*signalspb.Frame, signals.MaxResponseFrames+1)
	rules := make([]*signalspb.SourceRule, signals.MaxSelectionRules+1)
	include := make([]string, signals.MaxSelectionRefs+1)
	sources := make([]*signalspb.SourceInfo, signals.MaxPageSize+1)
	retired := make([]uint32, signals.MaxTableEntries+1)
	states := make([]signalspb.SourceState, len(signals.SourceStates())+1)
	for name, call := range map[string]func() error{
		"descriptors": func() error {
			_, err := signals.CatalogFromProto(&signalspb.Catalog{Descriptors: over(signals.MaxDescriptors + 1)})
			return err
		},
		"subjects": func() error {
			_, err := signals.QueryRequestFromProto(&signalspb.QueryRequest{Subjects: subjects})
			return err
		},
		"frames": func() error {
			_, err := signals.QueryResponseFromProto(&signalspb.QueryResponse{Frames: frames})
			return err
		},
		"rules": func() error {
			_, err := signals.SelectionFromProto(&signalspb.Selection{Rules: rules})
			return err
		},
		"refs": func() error {
			_, err := signals.SelectionFromProto(&signalspb.Selection{Include: include})
			return err
		},
		"sources": func() error {
			_, err := signals.SourcePageFromProto(&signalspb.SourcePage{Sources: sources})
			return err
		},
		"retired": func() error {
			_, err := signals.SessionEventFromProto(&signalspb.SessionEvent{Retired: &signalspb.Retirement{Subjects: retired}})
			return err
		},
		"states": func() error {
			_, err := signals.SourcesRequestFromProto(&signalspb.SourcesRequest{States: states})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			requireRule(t, call(), signals.RuleWire)
			require.LessOrEqual(t, testing.AllocsPerRun(5, func() { _ = call() }), 3.0)
		})
	}
}

func TestAMessageThatHoldsNothingIsNotAnyOfTheTypes(t *testing.T) {
	_, err := signals.CatalogFromProto(nil)
	requireRule(t, err, signals.RuleWire)
	_, err = signals.QueryRequestFromProto(nil)
	requireRule(t, err, signals.RuleWire)
	_, err = signals.OpenRequestFromProto(nil)
	requireRule(t, err, signals.RuleWire)
	_, err = signals.SessionEventFromProto(nil)
	requireRule(t, err, signals.RuleWire)
}

func TestAResponseOverTheCapIsRefusedWhileItIsDecoded(t *testing.T) {
	frame := numericFrame(t, signals.MaxSubjects)
	count := signals.MaxResponseBytes/frame.Size() + 1
	response := signals.QueryResponse{Frames: make([]signals.Frame, count)}
	for i := range response.Frames {
		response.Frames[i] = frame
	}
	_, err := signals.QueryResponseFromProto(response.ToProto())
	requireRule(t, err, signals.RuleSize)
}

// A decoded value that Validate accepts is the value that was sent, so what a provider's tests check is what the host
// receives.
func TestADescriptorSurvivesTheWireWithItsDurations(t *testing.T) {
	d := validDescriptor()
	d.MinInterval = signals.MaxInterval
	catalog := signals.Catalog{Descriptors: []signals.Descriptor{d}}
	back, err := signals.CatalogFromProto(catalog.ToProto())
	require.NoError(t, err)
	require.Equal(t, catalog, back)
	request := validRequest()
	request.Deadline = signals.MaxDeadline
	request.Window.Current.MaxSampleAge = time.Duration(1)
	got, err := signals.QueryRequestFromProto(request.ToProto())
	require.NoError(t, err)
	require.Equal(t, request, got)
}

func subjectWith(change func(*resourcev2.Subject)) signals.QuerySubject {
	s := subject(0)
	change(&s.Subject)
	return s
}

func TestASubjectIsHeldToTheCapsOfTheWire(t *testing.T) {
	scope := func(n int) []resourcev2.ScopeEntry {
		entries := make([]resourcev2.ScopeEntry, n)
		for i := range entries {
			entries[i] = resourcev2.ScopeEntry{Dimension: "d" + strconv.Itoa(i), Value: "v"}
		}
		return entries
	}
	idOf := func(size int) func(*resourcev2.Subject) {
		return func(s *resourcev2.Subject) { s.Reference.Address.ID = padding(size) }
	}
	atCap := []func(*resourcev2.Subject){
		func(s *resourcev2.Subject) { s.Reference.Address.Scope = scope(signals.MaxSubjectScope) },
		idOf(signals.MaxSubjectEntryBytes - 100),
	}
	overCap := []func(*resourcev2.Subject){
		func(s *resourcev2.Subject) { s.Reference.Address.Scope = scope(signals.MaxSubjectScope + 1) },
		idOf(signals.MaxSubjectEntryBytes + 1),
	}
	for i, change := range atCap {
		request := validRequest()
		request.Subjects = []signals.QuerySubject{subjectWith(change)}
		require.NoError(t, request.Validate(), "at the cap %d", i)
	}
	for _, change := range overCap {
		request := validRequest()
		request.Subjects = []signals.QuerySubject{subjectWith(change)}
		requireRule(t, request.Validate(), signals.RuleSubjectEntry)
	}
}

func padding(size int) string {
	b := make([]byte, size)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}
