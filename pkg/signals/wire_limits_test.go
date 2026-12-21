package signals_test

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// What admission counts is what the decoder allocates, and the limits of the sender's Validate, of the raw wire and of
// the hub are one set. These tests hold the two ends of that: what Validate accepts is admitted, and what is admitted
// decodes within the caps.

// The decoder of the runtime gives each element the width of its Go type, whatever bytes it took on the wire: a packed
// list of one-byte ints is eight bytes an element.
func TestTheDecodedWidthOfTheNumbersIsCharged(t *testing.T) {
	ints := lengthDelimited(10, copies(signals.MaxRows, []byte{1}))
	frame := lengthDelimited(1, copies(9, lengthDelimited(15, ints)))
	// 2,070,000 elements are under the count that once was the cap, and are 16.5 MB once decoded.
	requireRule(t, admit("QueryResponse", copies(23, frame)), signals.RuleWire)
	// 990,000 are 7.9 MB, which a response of its size holds.
	require.NoError(t, admit("QueryResponse", copies(11, frame)))
}

func TestASourceLabelIsHeldToTheCapsOfASourceLabel(t *testing.T) {
	label := func(key, value int) []byte { return lengthDelimited(4, join(text(1, key), text(2, value))) }
	for name, path := range map[string][]protowire.Number{
		"an entry of the source table": {6}, "a source of a page": {7, 2, 1},
	} {
		root := "Frame"
		if len(path) > 1 {
			root = "OpenOutput"
		}
		for _, tc := range []struct {
			what       string
			key, value int
			admitted   bool
		}{
			{"at the caps", signals.MaxSourceLabelKeyBytes, signals.MaxSourceLabelValueBytes, true},
			{"a key over", signals.MaxSourceLabelKeyBytes + 1, 1, false},
			{"a value over", 1, signals.MaxSourceLabelValueBytes + 1, false},
		} {
			err := admit(root, within(label(tc.key, tc.value), path...))
			if tc.admitted {
				require.NoError(t, err, name+" "+tc.what)
			} else {
				requireRule(t, err, signals.RuleWire)
			}
		}
	}
	// A label of a field keeps its own, larger caps.
	field := func(key, value int) []byte {
		return within(lengthDelimited(5, join(text(1, key), text(2, value))), 15)
	}
	require.NoError(t, admit("Frame", field(signals.MaxLabelKeyBytes, signals.MaxLabelValueBytes)))
	requireRule(t, admit("Frame", field(signals.MaxLabelKeyBytes+1, 1)), signals.RuleWire)
}

// A subject holds MaxSubjectEntryBytes of text altogether, as Validate counts it, and not as much in each of its texts.
func TestTheTextsOfOneSubjectShareTheirCap(t *testing.T) {
	subject := func(each int) []byte {
		return join(lengthDelimited(1, text(1, each)), lengthDelimited(2, lengthDelimited(1, text(5, each))))
	}
	half := signals.MaxSubjectEntryBytes / 2
	for name, tc := range map[string]struct {
		root string
		path []protowire.Number
	}{
		"an entry of a table":     {"Frame", []protowire.Number{5, 3}},
		"a subject of a query":    {"QueryRequest", []protowire.Number{2, 2}},
		"the origin of a session": {"OpenInput", []protowire.Number{2, 2, 2}},
	} {
		require.NoError(t, admit(tc.root, within(subject(half), tc.path...)), name)
		requireRule(t, admit(tc.root, within(subject(half+4), tc.path...)), signals.RuleWire)
	}
}

func TestTheJSONDecoderHoldsTheScopeAndTheSubjectCaps(t *testing.T) {
	document := string(mustJSON(t, numericFrame(t, 3)))
	const scope = `"scope":[{"dimension":"namespace","value":"default"}]`
	require.Contains(t, document, scope)
	entries := func(n int) string {
		return `"scope":[` + strings.Repeat(`{"dimension":"d","value":"v"},`, n-1) + `{"dimension":"d","value":"v"}]`
	}
	_, err := signals.FromJSON([]byte(strings.Replace(document, scope, entries(signals.MaxSubjectScope), 1)))
	require.NoError(t, err)
	_, err = signals.FromJSON([]byte(strings.Replace(document, scope, entries(signals.MaxSubjectScope+1), 1)))
	requireRule(t, err, signals.RuleSubjectEntry)

	// Two texts that are each under the cap and together are over it.
	long := strings.Repeat("a", signals.MaxSubjectEntryBytes/2+1)
	over := strings.Replace(document, scope+`,"id":"`, scope+`,"id":"`+long, 1)
	over = strings.Replace(over, `"route":{"connection":"`, `"route":{"connection":"`+long, 1)
	require.NotEqual(t, document, over)
	_, err = signals.FromJSON([]byte(over))
	requireRule(t, err, signals.RuleSubjectEntry)
}

func mustJSON(t testing.TB, f signals.Frame) []byte {
	t.Helper()
	data, err := f.AppendJSON(nil)
	require.NoError(t, err)
	return data
}

// labelHeavy is a series of one point whose value field has the most labels: about thirty messages on the wire for a
// frame that holds a few hundred bytes.
func labelHeavy(t testing.TB) signals.Frame {
	t.Helper()
	labels := make([]signals.Label, signals.MaxLabels)
	for i := range labels {
		labels[i] = signals.Label{Key: "k" + string(rune('a'+i)), Value: "v"}
	}
	b := signals.NewGridSeries(signals.SeriesSpec{Rows: 1, Signal: "cpu", Unit: unit.Cores, Labels: labels},
		signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	b.Point(1)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// One set of limits: a response that the sender's Validate accepts is a response that the raw wire admits, and one that
// it refuses is refused by both, at every size across the edge of the messages that a response may hold.
func TestWhatValidateAcceptsIsAdmittedAndWhatItRefusesIsNot(t *testing.T) {
	frame := labelHeavy(t)
	var accepted, refused int
	for _, count := range []int{1, 1_000, 10_000, 30_000, 45_000, 70_000} {
		response := signals.QueryResponse{Frames: slices.Repeat([]signals.Frame{frame}, count)}
		valid := response.Validate() == nil
		admitted := admit("QueryResponse", marshal(t, response.ToProto())) == nil
		require.Equal(t, valid, admitted, "%d frames: Validate and the raw wire disagree", count)
		if valid {
			accepted++
		} else {
			refused++
		}
	}
	require.Positive(t, accepted, "the ladder must hold a response that both accept")
	require.Positive(t, refused, "the ladder must hold a response that both refuse")
}

// The frames of a response are as many as the hub takes: one for each series that a subject and a signal may have. The
// count is a cap that a flood of the smallest frames does not reach, because the memory that the frames cost a decoder
// and a conversion is the bound that binds first, and the sender and the receiver hold the same one.
func TestTheFramesOfAResponseAreHeldToTheCapOfTheHub(t *testing.T) {
	require.Equal(t, signals.MaxSubjects*signals.MaxSignals*signals.MaxSeriesPerSubject, signals.MaxResponseFrames)
	// Validate reads the count before it reads a frame, so a slice that is never touched is enough.
	over := signals.QueryResponse{Frames: make([]signals.Frame, signals.MaxResponseFrames+1)}
	requireRule(t, over.Validate(), signals.RuleSize)
	frame := lengthDelimited(1, nil)
	requireRule(t, admit("QueryResponse", copies(signals.MaxResponseFrames+1, frame)), signals.RuleWire)
}

// A frame that holds nothing but a status is a few bytes on the wire and several hundred in memory, once as the message
// of a decoder and once as a frame. The ladder holds the flood of them to the same memory budget in Validate and in
// admission: both accept 100,000, and both refuse 200,000, which are 9 MB on the wire.
func TestAFloodOfTheSmallestFramesIsHeldToTheMemoryBudgetByBothEnds(t *testing.T) {
	if testing.Short() {
		t.Skip("a response of two hundred thousand frames")
	}
	status := signals.NoData(signals.KindNumeric, signals.StatusMissing, "")
	for _, tc := range []struct {
		count int
		fits  bool
	}{{1_000, true}, {100_000, true}, {200_000, false}} {
		response := signals.QueryResponse{Frames: slices.Repeat([]signals.Frame{status}, tc.count)}
		valid := response.Validate() == nil
		admitted := admit("QueryResponse", marshal(t, response.ToProto())) == nil
		require.Equal(t, tc.fits, valid, "%d frames: Validate", tc.count)
		require.Equal(t, tc.fits, admitted, "%d frames: admission", tc.count)
	}
}

// A varint is read into the type that its field has, which narrows it: 2^32+1 would be the code 1.
func TestAVarintThatDoesNotFitItsFieldIsRefused(t *testing.T) {
	signed := func(v int64) []byte { return protowire.AppendVarint(nil, uint64(v)) }
	for _, tc := range []wireCase{
		{"an enum of 2^32+1", "Frame", nil, varintField(1, 1<<32+1)},
		{"a version of 2^32", "Frame", nil, varintField(2, 1<<32)},
		{"rows of 2^32+1", "Frame", nil, varintField(14, 1<<32+1)},
		{"a table number of 2^32", "Frame", []protowire.Number{5}, varintField(1, 1<<32)},
		{"a packed code of 2^32", "Frame", []protowire.Number{15}, lengthDelimited(14, protowire.AppendVarint(nil, 1<<32))},
		{"an unpacked ref of 2^32", "Frame", []protowire.Number{15}, varintField(15, 1<<32)},
		{"a retired number of 2^32+1", "OpenOutput", []protowire.Number{5, 7},
			lengthDelimited(1, protowire.AppendVarint(nil, 1<<32+1))},
		{"a state asked for of 2^32+1", "OpenInput", []protowire.Number{5, 2}, varintField(3, 1<<32+1)},
		{"a code of 2^31", "OpenOutput", []protowire.Number{3}, varintField(1, 1<<31)},
	} {
		requireRule(t, tc.admit(), signals.RuleWire)
	}
	for _, tc := range []wireCase{
		{"an enum that no word has", "Frame", nil, varintField(1, 99)},
		{"a negative enum", "Frame", nil, varintField(1, uint64(math.MaxUint64-4))},
		{"the largest version", "Frame", nil, varintField(2, math.MaxUint32)},
		{"a negative code", "OpenOutput", []protowire.Number{3}, join(tagged(1, signed(-5)))},
		{"the largest code", "OpenOutput", []protowire.Number{3}, varintField(1, math.MaxInt32)},
		{"the smallest code", "OpenOutput", []protowire.Number{3}, varintField(1, uint64(1<<64-1<<31))},
	} {
		require.NoError(t, tc.admit(), tc.name)
	}
}

func tagged(num protowire.Number, value []byte) []byte {
	return append(protowire.AppendTag(nil, num, protowire.VarintType), value...)
}

// An end cause that this version has no word for stays a cause that is not a word, so that a report that holds one
// where its kind names none is refused, as an unknown waiting reason is.
func TestAnUnknownEndCauseIsNotRead(t *testing.T) {
	for _, kind := range []signalspb.SessionEventKind{
		signalspb.SessionEventKind_SESSION_EVENT_KIND_READY, signalspb.SessionEventKind_SESSION_EVENT_KIND_ENDED,
		signalspb.SessionEventKind_SESSION_EVENT_KIND_SUMMARY,
	} {
		event, err := signals.SessionEventFromProto(&signalspb.SessionEvent{Kind: kind, Cause: 99})
		require.NoError(t, err)
		requireRule(t, event.Validate(), signals.RuleEnum)
	}
	ready, err := signals.SessionEventFromProto(&signalspb.SessionEvent{
		Kind: signalspb.SessionEventKind_SESSION_EVENT_KIND_READY,
	})
	require.NoError(t, err)
	require.NoError(t, ready.Validate())
}

// A list that holds a nil message is a message that is not one that a decoder of the runtime makes, and a conversion
// refuses it and never reads through it.
func TestANilElementOfAListIsRefused(t *testing.T) {
	for name, call := range map[string]func() error{
		"a descriptor": func() error {
			_, err := signals.CatalogFromProto(&signalspb.Catalog{Descriptors: []*signalspb.SignalDescriptor{nil}})
			return err
		},
		"a target": func() error {
			d := &signalspb.SignalDescriptor{Applies: &signalspb.Applies{Targets: []*signalspb.Target{nil}}}
			_, err := signals.CatalogFromProto(&signalspb.Catalog{Descriptors: []*signalspb.SignalDescriptor{d}})
			return err
		},
		"a param": func() error {
			d := &signalspb.SignalDescriptor{Recipe: &signalspb.Recipe{Params: []*signalspb.RecipeParam{nil}}}
			_, err := signals.CatalogFromProto(&signalspb.Catalog{Descriptors: []*signalspb.SignalDescriptor{d}})
			return err
		},
		"a subject": func() error {
			_, err := signals.QueryRequestFromProto(&signalspb.QueryRequest{Subjects: []*signalspb.QuerySubject{nil}})
			return err
		},
		"a recipe": func() error {
			_, err := signals.QueryRequestFromProto(&signalspb.QueryRequest{Recipes: []*signalspb.Recipe{nil}})
			return err
		},
		"a frame": func() error {
			_, err := signals.QueryResponseFromProto(&signalspb.QueryResponse{Frames: []*signalspb.Frame{nil}})
			return err
		},
		"a rule": func() error {
			_, err := signals.SelectionFromProto(&signalspb.Selection{Rules: []*signalspb.SourceRule{nil}})
			return err
		},
		"a filter of a rule": func() error {
			rule := &signalspb.SourceRule{Where: []*signalspb.DimensionFilter{nil}}
			_, err := signals.SelectionFromProto(&signalspb.Selection{Rules: []*signalspb.SourceRule{rule}})
			return err
		},
		"a filter of a request": func() error {
			_, err := signals.SourcesRequestFromProto(&signalspb.SourcesRequest{Where: []*signalspb.DimensionFilter{nil}})
			return err
		},
		"a source": func() error {
			_, err := signals.SourcePageFromProto(&signalspb.SourcePage{Sources: []*signalspb.SourceInfo{nil}})
			return err
		},
		"a facet": func() error {
			_, err := signals.SourcePageFromProto(&signalspb.SourcePage{Facets: []*signalspb.Facet{nil}})
			return err
		},
		"a value of a facet": func() error {
			facet := &signalspb.Facet{Values: []*signalspb.FacetValue{nil}}
			_, err := signals.SourcePageFromProto(&signalspb.SourcePage{Facets: []*signalspb.Facet{facet}})
			return err
		},
		"a value of a page": func() error {
			_, err := signals.FacetValuePageFromProto(&signalspb.FacetValuePage{Values: []*signalspb.FacetValue{nil}})
			return err
		},
		"a label of a source": func() error {
			source := &signalspb.SourceInfo{Labels: []*signalspb.Label{nil}}
			_, err := signals.SourcePageFromProto(&signalspb.SourcePage{Sources: []*signalspb.SourceInfo{source}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { requireRule(t, call(), signals.RuleWire) })
	}
}
