package signals

import (
	"bytes"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func descriptorOf(t *testing.T, name string) protoreflect.MessageDescriptor {
	t.Helper()
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
	require.NoError(t, err, name)
	message, ok := d.(protoreflect.MessageDescriptor)
	require.True(t, ok, name)
	return message
}

// kindOf is the wire kind that the table gives to a field of the schema.
func kindOf(f protoreflect.FieldDescriptor) wireKind {
	kind := f.Kind()
	if kind == protoreflect.DoubleKind {
		return wireFixed64
	}
	if kind == protoreflect.StringKind || kind == protoreflect.BytesKind {
		return wireText
	}
	if kind == protoreflect.MessageKind {
		return wireNested
	}
	return wireVarint
}

// fitOf is what a varint field of the schema must fit: the width of the type that the runtime reads it into.
func fitOf(f protoreflect.FieldDescriptor) wireFit {
	kind := f.Kind()
	if kind == protoreflect.Uint32Kind || kind == protoreflect.Fixed32Kind {
		return fitUint32
	}
	if kind == protoreflect.EnumKind || kind == protoreflect.Int32Kind {
		return fitInt32
	}
	return fitAny
}

// requireFieldOfSchema holds one field of a table to the field of its message that has its number.
func requireFieldOfSchema(t *testing.T, m *wireMessage, f *wireField, d protoreflect.MessageDescriptor) {
	t.Helper()
	fd := d.Fields().ByNumber(protoreflect.FieldNumber(f.num))
	require.NotNil(t, fd, "%s has no field %d", m.name, f.num)
	where := m.name + "." + f.name
	require.Less(t, f.num, 64, "admission keeps the fields that it has seen in one word")
	require.EqualValues(t, fd.Name(), f.name, where)
	require.Equal(t, kindOf(fd), f.kind, where)
	require.Equal(t, fd.IsList(), f.repeated, where)
	require.False(t, fd.IsMap(), "%s: a map is a list that admission cannot count", where)
	require.Equal(t, fitOf(fd), f.fit, "%s: a varint must fit the type that it is read into", where)
	if f.kind == wireNested {
		require.NotNil(t, f.msg, where)
		require.EqualValues(t, fd.Message().FullName(), f.msg.name, where)
	}
	inOneof := fd.ContainingOneof() != nil && !fd.ContainingOneof().IsSynthetic()
	require.Equal(t, inOneof, f.group != 0, "%s: the members of the oneof are in its group", where)
	if f.repeated {
		require.Positive(t, f.max, "%s is a list without a cap", where)
	}
	if f.kind == wireText {
		require.Positive(t, f.limit, "%s is a text without a cap", where)
	}
}

// The tables that admission reads are written by hand, and a field that a table lacks would be skipped or refused by a
// reader that the message does have, so each table is held to its message's descriptor.
func TestTheWireTablesAreTheMessagesOfTheSchema(t *testing.T) {
	byName := make(map[string]*wireMessage)
	for _, m := range wireMessages() {
		byName[m.name] = m
		d := descriptorOf(t, m.name)
		require.Len(t, m.fields, d.Fields().Len(), "%s has a field that its table lacks, or the other way round", m.name)
		require.LessOrEqual(t, len(m.fields), maxMessageFields, "admission counts the lists of a message in a fixed array")
		oneofs := 0
		for _, f := range m.fields {
			requireFieldOfSchema(t, m, &f, d)
			if f.group != 0 {
				oneofs++
			}
		}
		require.Equal(t, d.Oneofs().Len()-syntheticOneofs(d), min(oneofs, 1), "%s has one oneof, or none", m.name)
	}
	// Every message of the two files is one that admission can reach, so that none is added and forgotten.
	for _, file := range []protoreflect.FileDescriptor{
		signalspb.File_proto_v1_signals_frame_proto, signalspb.File_proto_v1_signals_signals_proto,
	} {
		for i := range file.Messages().Len() {
			name := string(file.Messages().Get(i).FullName())
			require.Contains(t, byName, name, "%s is a message of the wire that no table holds", name)
		}
	}
}

func syntheticOneofs(d protoreflect.MessageDescriptor) int {
	count := 0
	for i := range d.Oneofs().Len() {
		if d.Oneofs().Get(i).IsSynthetic() {
			count++
		}
	}
	return count
}

// The requests are what the host sends to a plugin, and what a plugin is told is only what the hub asked. This is the
// whole list of what they can carry, so that a field that widens it is a change to this test as well.
func TestNoRequestCarriesMoreThanTheHubAsked(t *testing.T) {
	want := []string{
		"AccessRoute.connection", "Ack.seq", "Close.", "CurrentRead.at", "CurrentRead.max_sample_age_ns",
		// Configure. None of it is a secret: a datasource's credential is a slot of its connection.
		"ConfigureRequest.connection", "ConfigureRequest.deadline_ns", "ConfigureRequest.delete",
		"ConfigureRequest.discover", "ConfigureRequest.list", "ConfigureRequest.preview", "ConfigureRequest.save",
		"ConfigureRequest.settings", "ConfigureRequest.test", "Datasource.credential_slot", "Datasource.id",
		"Datasource.name", "Datasource.type", "Datasource.values",
		"FindSourcesRequest.connection", "FindSourcesRequest.deadline_ns",
		"DeleteDatasource.id", "DiscoverRequest.datasource", "DiscoverRequest.from", "DiscoverRequest.label",
		"DiscoverRequest.limit", "DiscoverRequest.matchers", "DiscoverRequest.metric", "DiscoverRequest.to",
		"Label.key", "Label.value", "ListDatasources.", "PreviewRequest.datasource", "PreviewRequest.recipe",
		"PreviewRequest.subject", "PreviewRequest.window", "ReadSettings.", "SettingValue.name", "SettingValue.value",
		"DescribeRequest.connection", "DimensionFilter.key", "DimensionFilter.not", "DimensionFilter.values",
		"FacetValuesRequest.cursor", "FacetValuesRequest.key", "FacetValuesRequest.limit", "FacetValuesRequest.text",
		"ListFacetValuesInput.call", "ListFacetValuesInput.request", "ListSourcesInput.call", "ListSourcesInput.request",
		"OpenInput.ack", "OpenInput.close", "OpenInput.list_facet_values", "OpenInput.list_sources", "OpenInput.open",
		"OpenInput.session", "OpenInput.update", "OpenRequest.connection", "OpenRequest.follow", "OpenRequest.origin",
		"OpenRequest.previous", "OpenRequest.selection", "OpenRequest.signals", "OpenRequest.since", "OpenRequest.tail",
		"Part.kind", "Part.name", "QueryRequest.connection", "QueryRequest.datasource", "QueryRequest.deadline_ns",
		"QueryRequest.recipes",
		"QueryRequest.signals", "QueryRequest.subjects", "QueryRequest.window", "QuerySubject.plugin_id",
		"QuerySubject.subject", "ReadWindow.current", "ReadWindow.range", "ReadWindow.rows", "Recipe.evaluator",
		"Recipe.expression", "Recipe.id", "Recipe.params", "Recipe.unit", "RecipeParam.name", "RecipeParam.value",
		"ResourceAddress.authority", "ResourceAddress.id", "ResourceAddress.provider", "ResourceAddress.scope",
		"ResourceAddress.type", "ResourceReference.address", "ResourceReference.incarnation", "RowsRead.cursor",
		"RowsRead.limit", "RowsRead.order", "RowsRead.selection", "RowsRead.since", "RowsRead.until",
		"ScopeEntry.dimension", "ScopeEntry.value",
		"Selection.exclude", "Selection.include", "Selection.limit", "Selection.rules", "SourceRule.defaults_only",
		"SourceRule.text", "SourceRule.where", "SourcesRequest.cursor", "SourcesRequest.limit", "SourcesRequest.states",
		"SourcesRequest.text", "SourcesRequest.where", "Subject.part", "Subject.reference", "Subject.route",
		"UpdateInput.call", "UpdateInput.selection", "Window.from", "Window.step", "Window.to",
	}
	var got []string
	seen := map[*wireMessage]bool{}
	var walk func(m *wireMessage)
	walk = func(m *wireMessage) {
		if seen[m] {
			return
		}
		seen[m] = true
		if len(m.fields) == 0 {
			got = append(got, shortName(m.name)+".")
		}
		for _, f := range m.fields {
			got = append(got, shortName(m.name)+"."+f.name)
			if f.msg != nil {
				walk(f.msg)
			}
		}
	}
	for _, root := range wireRoots {
		if root.strict {
			walk(root.msg)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	require.Equal(t, want, slices.Compact(got))
}

func shortName(full string) string { return full[strings.LastIndex(full, ".")+1:] }

func lengthOf(num protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), value)
}

// padded returns a message of exactly size bytes that holds no known field, which a lenient reader skips.
func padded(size int) []byte {
	const unknown = 1000
	overhead := len(protowire.AppendTag(nil, unknown, protowire.BytesType)) +
		len(protowire.AppendVarint(nil, uint64(size)))
	for fill := size - overhead; fill >= 0; fill = size - overhead {
		out := lengthOf(unknown, bytes.Repeat([]byte{'x'}, fill))
		if len(out) == size {
			return out
		}
		overhead++
	}
	return nil
}

// lenientAdmit reads one message of the tables on its own, leniently, with no bound on what its messages cost, which
// the list that is at its cap may exceed: the budget has its own tests.
func lenientAdmit(m *wireMessage, data []byte) *Error {
	s := wireScan{maxStructs: math.MaxInt}
	return s.message(data, m)
}

func requireWire(t *testing.T, err *Error) {
	t.Helper()
	require.NotNil(t, err)
	require.Equal(t, RuleWire, err.Rule)
}

// elementOf returns one element of the field, of the size given for a text or a message, as the wire sends it.
func elementOf(f *wireField, size int) []byte {
	num := protowire.Number(f.num)
	switch f.kind {
	case wireNested:
		return lengthOf(num, padded(size))
	case wireText:
		return lengthOf(num, bytes.Repeat([]byte{'x'}, size))
	case wireFixed64:
		return protowire.AppendFixed64(protowire.AppendTag(nil, num, protowire.Fixed64Type), 0)
	case wireVarint:
		return protowire.AppendVarint(protowire.AppendTag(nil, num, protowire.VarintType), 1)
	default:
		return nil
	}
}

// requireListCap holds a list to its cap: the cap is admitted and one more is refused, as separate elements, and for
// a list of numbers as a packed list too.
func requireListCap(t *testing.T, m *wireMessage, f *wireField) {
	t.Helper()
	one := elementOf(f, 1)
	if f.kind == wireNested {
		one = lengthOf(protowire.Number(f.num), nil)
	}
	require.Nil(t, lenientAdmit(m, bytes.Repeat(one, f.max)), "a list of the cap is admitted")
	requireWire(t, lenientAdmit(m, bytes.Repeat(one, f.max+1)))
	num := protowire.Number(f.num)
	if f.kind == wireVarint {
		require.Nil(t, lenientAdmit(m, lengthOf(num, bytes.Repeat([]byte{1}, f.max))), "a packed list of the cap is admitted")
		requireWire(t, lenientAdmit(m, lengthOf(num, bytes.Repeat([]byte{1}, f.max+1))))
	}
	if f.kind == wireFixed64 {
		require.Nil(t, lenientAdmit(m, lengthOf(num, make([]byte, fixed64Width*f.max))))
		requireWire(t, lenientAdmit(m, lengthOf(num, make([]byte, fixed64Width*(f.max+1)))))
	}
}

// Every list, every text and every message that has a size in the wire's tables is held and broken by a message of its
// own, so that a cap that is written wrong, or not read, fails here for the field that has it.
func TestEveryCapOfTheWireTablesIsHeldAndBroken(t *testing.T) {
	for _, m := range wireMessages() {
		for _, f := range m.fields {
			t.Run(shortName(m.name)+"."+f.name, func(t *testing.T) {
				if f.limit > 0 && !f.kind.isNumber() {
					require.Nil(t, lenientAdmit(m, elementOf(&f, f.limit)), "an element of the cap is admitted")
					requireWire(t, lenientAdmit(m, elementOf(&f, f.limit+1)))
				}
				if f.repeated {
					requireListCap(t, m, &f)
				}
			})
		}
	}
}
