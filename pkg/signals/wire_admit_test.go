package signals_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const wirePackage = "omniview.sdk.signals.v1."

// The messages are built here from the wire's own bytes, because a message that breaks a cap cannot be built from the
// generated types without allocating what the cap exists to prevent a decoder from allocating.

func lengthDelimited(num protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), value)
}

func varintField(num protowire.Number, value uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, num, protowire.VarintType), value)
}

func text(num protowire.Number, size int) []byte {
	return lengthDelimited(num, bytes.Repeat([]byte("a"), size))
}

// copies returns the element n times, which is how a repeated field is sent.
func copies(n int, element []byte) []byte { return bytes.Repeat(element, n) }

func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// within wraps data in the messages that lead to it from a root: path names the field of each, outermost first.
func within(data []byte, path ...protowire.Number) []byte {
	for i := len(path) - 1; i >= 0; i-- {
		data = lengthDelimited(path[i], data)
	}
	return data
}

// admit runs the raw admission of a message of the signals wire.
func admit(root string, data []byte) error { return signals.AdmitWire(wirePackage+root, data) }

type wireCase struct {
	name string
	root string
	path []protowire.Number
	data []byte
}

func (c wireCase) admit() error { return admit(c.root, within(c.data, c.path...)) }

// overTheCap are messages that break one count of their message, each as small as it can be.
func overTheCap() []wireCase {
	empty := func(num protowire.Number, n int) []byte { return copies(n, lengthDelimited(num, nil)) }
	return []wireCase{
		{"descriptors", "Catalog", nil, empty(1, signals.MaxDescriptors+1)},
		{"targets", "Catalog", []protowire.Number{1, 5}, empty(2, signals.MaxTargets+1)},
		{"params", "Catalog", []protowire.Number{1, 11}, empty(4, signals.MaxRecipeParams+1)},
		{"subjects", "QueryRequest", nil, empty(2, signals.MaxSubjects+1)},
		{"signals", "QueryRequest", nil, copies(signals.MaxSignals+1, lengthDelimited(3, []byte("a")))},
		{"recipes", "QueryRequest", nil, empty(5, signals.MaxRecipes+1)},
		{"frames", "QueryResponse", nil, empty(1, signals.MaxResponseFrames+1)},
		{"frame fields", "Frame", nil, empty(15, 9+1)},
		{"frame subjects", "Frame", nil, empty(5, signals.MaxTableEntries+1)},
		{"frame sources", "Frame", nil, empty(6, signals.MaxTableEntries+1)},
		{"causes", "Frame", nil, copies(len(signals.Causes())+1, varintField(12, 1))},
		{"scope", "QueryRequest", []protowire.Number{2, 2, 2, 1}, empty(4, signals.MaxSubjectScope+1)},
		{"labels of a field", "Frame", []protowire.Number{15}, empty(5, signals.MaxLabels+1)},
		{"labels of a source", "Frame", []protowire.Number{6}, empty(4, signals.MaxLabels+1)},
		{"numbers", "Frame", []protowire.Number{15}, lengthDelimited(9, make([]byte, 8*(signals.MaxRows+1)))},
		{"ints", "Frame", []protowire.Number{15}, copies(signals.MaxRows+1, varintField(10, 1))},
		{"offsets", "Frame", []protowire.Number{15}, lengthDelimited(12, copies(signals.MaxRows+2, []byte{1}))},
		{"codes", "Frame", []protowire.Number{15}, lengthDelimited(14, copies(signals.MaxRows+1, []byte{1}))},
		{"rules", "OpenInput", []protowire.Number{2, 4}, empty(1, signals.MaxSelectionRules+1)},
		{"filters of a rule", "OpenInput", []protowire.Number{2, 4, 1}, empty(3, signals.MaxRuleFilters+1)},
		{"values of a filter", "OpenInput", []protowire.Number{2, 4, 1, 3},
			copies(signals.MaxFilterValues+1, lengthDelimited(2, []byte("v")))},
		{"states", "OpenInput", []protowire.Number{5, 2}, copies(len(signals.SourceStates())+1, varintField(3, 1))},
		{"sources of a page", "OpenOutput", []protowire.Number{7, 2}, empty(1, signals.MaxPageSize+1)},
		{"facets", "OpenOutput", []protowire.Number{7, 2}, empty(6, signals.MaxFacets+1)},
		{"values of a facet", "OpenOutput", []protowire.Number{7, 2, 6}, empty(2, signals.MaxFacetValues+1)},
		{"values of a page", "OpenOutput", []protowire.Number{8, 2}, empty(1, signals.MaxPageSize+1)},
		{"retired subjects", "OpenOutput", []protowire.Number{5, 7},
			lengthDelimited(1, copies(signals.MaxTableEntries+1, []byte{1}))},
		{"retired sources", "OpenOutput", []protowire.Number{5, 7},
			copies(signals.MaxTableEntries+1, varintField(2, 1))},
		{"one signal in a session", "OpenInput", []protowire.Number{2}, copies(2, lengthDelimited(3, []byte("a")))},
		{"evaluators", "Catalog", nil, empty(4, signals.MaxDatasources+1)},
		{"dimensions", "Catalog", []protowire.Number{1}, empty(12, signals.MaxFacets+1)},
		{"options", "Catalog", []protowire.Number{1}, empty(13, len(signals.LogOptionKinds())+1)},
	}
}

func TestDecodersCheckCountsBeforeAllocating(t *testing.T) {
	for _, tc := range overTheCap() {
		t.Run(tc.name, func(t *testing.T) {
			data := within(tc.data, tc.path...)
			requireRule(t, admit(tc.root, data), signals.RuleWire)
			// What admission allocates is the refusal, and never anything that the message asked for.
			allocs := testing.AllocsPerRun(5, func() { _ = admit(tc.root, data) })
			require.LessOrEqual(t, allocs, 3.0, "a refused message allocates its refusal and nothing more")
		})
	}
}

// TestAMessageAtItsCapIsAdmitted holds the same messages one element short of refusal, so that the table above tests
// the cap and not a message that is wrong in some other way.
func TestAMessageAtItsCapIsAdmitted(t *testing.T) {
	empty := func(num protowire.Number, n int) []byte { return copies(n, lengthDelimited(num, nil)) }
	for _, tc := range []wireCase{
		{"descriptors", "Catalog", nil, empty(1, signals.MaxDescriptors)},
		{"targets", "Catalog", []protowire.Number{1, 5}, empty(2, signals.MaxTargets)},
		{"subjects", "QueryRequest", nil, empty(2, signals.MaxSubjects)},
		{"signals", "QueryRequest", nil, copies(signals.MaxSignals, lengthDelimited(3, []byte("a")))},
		{"recipes", "QueryRequest", nil, empty(5, signals.MaxRecipes)},
		{"scope", "QueryRequest", []protowire.Number{2, 2, 2, 1}, empty(4, signals.MaxSubjectScope)},
		{"numbers", "Frame", []protowire.Number{15}, lengthDelimited(9, make([]byte, 8*signals.MaxRows))},
		{"ints", "Frame", []protowire.Number{15}, copies(signals.MaxRows, varintField(10, 1))},
		{"offsets", "Frame", []protowire.Number{15}, lengthDelimited(12, copies(signals.MaxRows+1, []byte{1}))},
		{"states", "OpenInput", []protowire.Number{5, 2}, copies(len(signals.SourceStates()), varintField(3, 1))},
		{"one signal in a session", "OpenInput", []protowire.Number{2}, lengthDelimited(3, []byte("a"))},
		{"retired", "OpenOutput", []protowire.Number{5, 7}, lengthDelimited(1, copies(signals.MaxTableEntries, []byte{1}))},
		{"evaluators", "Catalog", nil, empty(4, signals.MaxDatasources)},
		{"dimensions", "Catalog", []protowire.Number{1}, empty(12, signals.MaxFacets)},
		{"options", "Catalog", []protowire.Number{1}, empty(13, len(signals.LogOptionKinds()))},
	} {
		t.Run(tc.name, func(t *testing.T) { require.NoError(t, tc.admit()) })
	}
}

func TestATextOverItsCapIsRefusedAndOneAtItIsNot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		root  string
		path  []protowire.Number
		num   protowire.Number
		limit int
	}{
		{"connection of a describe", "DescribeRequest", nil, 1, signals.MaxIDBytes},
		{"epoch", "Catalog", nil, 2, signals.MaxNameBytes},
		{"name of an evaluator", "Catalog", []protowire.Number{4}, 1, signals.MaxIDBytes},
		{"datasource of an evaluator", "Catalog", []protowire.Number{4, 2}, 4, signals.MaxDatasourceIDBytes},
		{"datasource of a descriptor", "Catalog", []protowire.Number{1, 6}, 4, signals.MaxIDBytes},
		{"unit of a recipe", "Catalog", []protowire.Number{1, 11}, 5, signals.MaxNameBytes},
		{"key of a dimension", "Catalog", []protowire.Number{1, 12}, 1, signals.MaxSourceLabelKeyBytes},
		{"label of a dimension", "Catalog", []protowire.Number{1, 12}, 2, signals.MaxDisplayBytes},
		{"label of an option", "Catalog", []protowire.Number{1, 13}, 2, signals.MaxDisplayBytes},
		{"datasource of a query", "QueryRequest", nil, 7, signals.MaxDatasourceIDBytes},
		{"expression of a recipe", "Catalog", []protowire.Number{1, 11}, 3, signals.MaxRecipeExpressionBytes},
		{"cursor of a read of rows", "QueryRequest", []protowire.Number{4, 3}, 4, signals.MaxCursorBytes},
		{"cursor of the response", "QueryResponse", nil, 2, signals.MaxCursorBytes},
		{"id of a source", "OpenOutput", []protowire.Number{5, 2}, 1, signals.MaxSourceIDBytes},
		{"label of a source", "OpenOutput", []protowire.Number{5, 2}, 3, signals.MaxSourceLabelBytes},
		{"cursor of a page", "OpenInput", []protowire.Number{6, 2}, 3, signals.MaxPageCursorBytes},
		{"message of a report", "OpenOutput", []protowire.Number{5}, 6, signals.MaxMessageBytes},
		{"message of a frame", "Frame", nil, 10, signals.MaxMessageBytes},
		{"name of a field", "Frame", []protowire.Number{15}, 1, signals.MaxNameBytes},
		{"plugin of a subject", "Frame", []protowire.Number{5}, 2, signals.MaxIDBytes},
		{"id of an address", "Frame", []protowire.Number{5, 3, 2, 1}, 5, signals.MaxSubjectEntryBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := wireCase{tc.name, tc.root, tc.path, text(tc.num, tc.limit)}
			over := wireCase{tc.name, tc.root, tc.path, text(tc.num, tc.limit+1)}
			require.NoError(t, at.admit())
			requireRule(t, over.admit(), signals.RuleWire)
		})
	}
}

// The selection has a cap on the bytes of its texts that the caps of its parts alone would let a message exceed by tens
// of megabytes, so admission adds the texts up as it reads them, wherever the selection is.
func TestTheSelectionBytesAreCappedOnTheRawWire(t *testing.T) {
	id := bytes.Repeat([]byte("s"), signals.MaxSourceIDBytes)
	refs := func(n int) []byte { return copies(n, lengthDelimited(2, id)) }
	fits := signals.MaxSelectionBytes / signals.MaxSourceIDBytes
	for name, path := range map[string][]protowire.Number{"an opening": {2, 4}, "an update": {4, 2}} {
		require.NoError(t, admit("OpenInput", within(refs(fits), path...)), name)
		requireRule(t, admit("OpenInput", within(refs(fits+1), path...)), signals.RuleWire)
	}
}

// The filters of a rule are where a selection can hold the most bytes under the caps of its parts: 16 rules of 16
// filters of 256 values of 512 bytes.
func TestTheValuesOfFiltersCountInTheSelectionBytes(t *testing.T) {
	value := lengthDelimited(2, bytes.Repeat([]byte("v"), signals.MaxSourceLabelValueBytes))
	filter := func(values int) []byte { return lengthDelimited(3, join(text(1, 1), copies(values, value))) }
	rule := func(filters, values int) []byte { return within(copies(filters, filter(values)), 1) }
	// Eight filters of 255 values hold 1,044,480 bytes of values and 8 of keys, and one value more in each is 8 over.
	require.NoError(t, admit("OpenInput", within(rule(8, signals.MaxFilterValues-1), 2, 4)))
	requireRule(t, admit("OpenInput", within(rule(8, signals.MaxFilterValues), 2, 4)), signals.RuleWire)
}

func TestIncludeAndExcludeShareTheirCap(t *testing.T) {
	ref := func(num protowire.Number, n int) []byte { return copies(n, lengthDelimited(num, []byte("s"))) }
	half := signals.MaxSelectionRefs / 2
	selection := func(include, exclude int) []byte { return within(join(ref(2, include), ref(3, exclude)), 2, 4) }
	require.NoError(t, admit("OpenInput", selection(half, half)))
	requireRule(t, admit("OpenInput", selection(half, half+1)), signals.RuleWire)
	requireRule(t, admit("OpenInput", selection(signals.MaxSelectionRefs+1, 0)), signals.RuleWire)
}

func TestTheCatalogAndTheRecipesAreCappedInBytesOnTheRawWire(t *testing.T) {
	// A descriptor that holds an id, a unit and a display name at their caps, so that few of them fill the catalog.
	descriptor := lengthDelimited(1, join(
		text(1, signals.MaxNameBytes), text(3, signals.MaxNameBytes), text(4, signals.MaxDisplayBytes)))
	perDescriptor := 2*signals.MaxNameBytes + signals.MaxDisplayBytes
	fits := signals.MaxCatalogBytes / perDescriptor
	require.Less(t, fits+1, signals.MaxDescriptors, "the count cap must not be what refuses the catalog")
	require.NoError(t, admit("Catalog", copies(fits, descriptor)))
	requireRule(t, admit("Catalog", copies(fits+1, descriptor)), signals.RuleWire)

	recipe := lengthDelimited(5, text(3, signals.MaxRecipeExpressionBytes))
	recipesFit := signals.MaxRecipesBytes / signals.MaxRecipeExpressionBytes
	require.Less(t, recipesFit+1, signals.MaxRecipes)
	require.NoError(t, admit("QueryRequest", copies(recipesFit, recipe)))
	requireRule(t, admit("QueryRequest", copies(recipesFit+1, recipe)), signals.RuleWire)
}

func TestAMessageOverTheWireCapIsRefusedWithoutBeingRead(t *testing.T) {
	data := make([]byte, signals.MaxWireMessageBytes+1)
	requireRule(t, admit("QueryResponse", data), signals.RuleWire)
	require.LessOrEqual(t, testing.AllocsPerRun(3, func() { _ = admit("QueryResponse", data) }), 3.0)
}

func TestAMessageThatIsNotOfTheWireIsRefused(t *testing.T) {
	requireRule(t, signals.AdmitWire("omniview.sdk.signals.v1.Nothing", nil), signals.RuleWire)
	requireRule(t, signals.AdmitWire("omniview.resource.v2.ResourceAddress", nil), signals.RuleWire)
	// A message that is inside a root is read as a part of it and never alone.
	requireRule(t, admit("Selection", nil), signals.RuleWire)
}

func TestAMalformedMessageIsRefused(t *testing.T) {
	var fixed32Unknown = protowire.AppendFixed32(protowire.AppendTag(nil, 900, protowire.Fixed32Type), 1)
	for _, tc := range []struct {
		name string
		path []protowire.Number
		data []byte
	}{
		{"a tag that never ends", nil, []byte{0x80}},
		{"field number zero", nil, []byte{0x00, 0x01}},
		{"a tag whose number is too large", nil, protowire.AppendVarint(nil, 1<<40|uint64(protowire.VarintType))},
		{"a length past the message", nil, []byte{0x52, 0x7f, 'a'}},
		{"a length that claims 2^31", nil, append([]byte{0x52}, protowire.AppendVarint(nil, 1<<31)...)},
		{"a text that is cut in half", nil, []byte{0x52, 0x05, 'a', 'b'}},
		{"a length that is missing", nil, []byte{0x52}},
		{"a varint that is too long", nil, []byte{0x08, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01}},
		{"a start-group tag", nil, []byte{0x0b}},
		{"a text where a number goes", nil, []byte{0x0a, 0x01, 'a'}},
		{"a number where a text goes", nil, []byte{0x50, 0x01}},
		{"a fixed64 where a text goes", nil, append([]byte{0x51}, make([]byte, 8)...)},
		{"a packed list of numbers that is cut", []protowire.Number{15}, lengthDelimited(9, make([]byte, 7))},
		{"a packed list of varints that is cut", []protowire.Number{15}, lengthDelimited(14, []byte{0x80})},
		{"an unknown fixed32 that is cut short", nil, fixed32Unknown[:len(fixed32Unknown)-1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireRule(t, admit("Frame", within(tc.data, tc.path...)), signals.RuleWire)
		})
	}
}

func TestASingularFieldSentTwiceIsRefused(t *testing.T) {
	// A decoder merges a message that comes twice, and the lists of its parts would be counted twice over, so it is
	// refused.
	requireRule(t, admit("DescribeRequest", join(text(1, 1), text(1, 1))), signals.RuleWire)
	requireRule(t, admit("Frame", join(lengthDelimited(4, nil), lengthDelimited(4, nil))), signals.RuleWire)
	requireRule(t, admit("QueryRequest", join(varintField(6, 1), varintField(6, 2))), signals.RuleWire)
}

func TestAOneofWithTwoMembersIsRefused(t *testing.T) {
	current, rows := lengthDelimited(1, nil), lengthDelimited(3, nil)
	require.NoError(t, admit("QueryRequest", within(current, 4)))
	requireRule(t, admit("QueryRequest", within(join(current, rows), 4)), signals.RuleWire)
	requireRule(t, admit("OpenInput", join(lengthDelimited(2, nil), lengthDelimited(7, nil))), signals.RuleWire)
	requireRule(t, admit("OpenOutput", join(lengthDelimited(4, nil), lengthDelimited(5, nil))), signals.RuleWire)
}

func TestAnUnknownFieldIsRefusedInWhatTheHostSendsAndSkippedInWhatAPluginSends(t *testing.T) {
	unknown := text(900, 3)
	for _, tc := range []wireCase{
		{"describe", "DescribeRequest", nil, unknown},
		{"query", "QueryRequest", nil, unknown},
		{"open", "OpenInput", nil, unknown},
		{"selection", "OpenInput", []protowire.Number{2, 4}, unknown},
		{"subject", "QueryRequest", []protowire.Number{2, 2}, unknown},
		{"the window of a query", "QueryRequest", []protowire.Number{4}, unknown},
	} {
		requireRule(t, tc.admit(), signals.RuleWire)
	}
	for _, tc := range []wireCase{
		{"catalog", "Catalog", nil, unknown},
		{"response", "QueryResponse", nil, unknown},
		{"frame of a response", "QueryResponse", []protowire.Number{1}, unknown},
		{"output", "OpenOutput", nil, unknown},
		{"report", "OpenOutput", []protowire.Number{5}, unknown},
		{"frame", "Frame", nil, unknown},
		{"fixed32", "Frame", nil, protowire.AppendFixed32(protowire.AppendTag(nil, 900, protowire.Fixed32Type), 1)},
		{"fixed64", "Frame", nil, protowire.AppendFixed64(protowire.AppendTag(nil, 900, protowire.Fixed64Type), 1)},
		{"varint", "Frame", nil, varintField(900, 1)},
	} {
		require.NoError(t, tc.admit(), tc.name)
	}
	// A skipped field is read like any other, so it is held to the wire's cap and has no other effect.
	requireRule(t, admit("Catalog", text(900, signals.MaxWireMessageBytes)), signals.RuleWire)
}

func TestAKnownFieldOfAnotherTypeIsNotSkipped(t *testing.T) {
	// Field numbers are never reused, so a known number of another wire type is a malformed message and not a newer one.
	requireRule(t, admit("Catalog", varintField(1, 1)), signals.RuleWire)
}

func TestMessagesAreCappedInTheNodesTheyHold(t *testing.T) {
	// Each frame is under every count cap, and together they are more messages than a response may hold.
	frame := lengthDelimited(1, copies(signals.MaxTableEntries, lengthDelimited(5, nil)))
	response := copies(300, frame)
	require.Less(t, len(response), signals.MaxWireMessageBytes)
	requireRule(t, admit("QueryResponse", response), signals.RuleWire)
}

func TestTheNumbersOfAResponseAreCappedInElements(t *testing.T) {
	// A column is under its own cap, and the columns of a response together hold more numbers than its bytes may.
	column := lengthDelimited(15, lengthDelimited(14, copies(signals.MaxRows, []byte{1})))
	frame := lengthDelimited(1, copies(9, column))
	response := copies(signals.MaxResponseBytes/signals.MaxRows/9/2+10, frame)
	requireRule(t, admit("QueryResponse", response), signals.RuleWire)
}
