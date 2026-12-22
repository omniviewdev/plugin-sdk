package signals

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// withoutWireField is a copy of the table of a message without one field of one message under it.
func withoutWireField(m *wireMessage, message, field string) *wireMessage {
	clone := *m
	clone.fields = make([]wireField, 0, len(m.fields))
	for _, f := range m.fields {
		if m.name == message && f.name == field {
			continue
		}
		if f.msg != nil {
			f.msg = withoutWireField(f.msg, message, field)
		}
		clone.fields = append(clone.fields, f)
	}
	return &clone
}

// schemaBeforeDropped is the schema of the signals messages as v0.60.0 has it: the Summary ends at catalog_stopped.
func schemaBeforeDropped(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	file := protodesc.ToFileDescriptorProto(signalspb.File_proto_v1_signals_signals_proto)
	for _, m := range file.GetMessageType() {
		if m.GetName() != "Summary" {
			continue
		}
		last := len(m.GetField()) - 1
		require.Equal(t, "dropped", m.GetField()[last].GetName())
		m.Field = m.GetField()[:last]
		// An optional field has a oneof of its own, which goes with it.
		m.OneofDecl = m.GetOneofDecl()[:len(m.GetOneofDecl())-1]
	}
	older, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return older
}

// What a plugin sends is read leniently, so a plugin sends the count of the dropped sources to any host: one built
// before the field admits the message, decodes it, and reads every count that it knows.
func TestAHostBuiltBeforeTheDroppedCountAcceptsASummaryThatHoldsOne(t *testing.T) {
	event := SessionEvent{Kind: SessionSummary, Summary: Summary{
		Total: new(9), Dropped: new(3), Streaming: 2, Limit: 20, Ceiling: 100, Revision: 4,
	}}
	raw, err := proto.Marshal(&signalspb.OpenOutput{
		Session: 1, Output: &signalspb.OpenOutput_Event{Event: event.ToProto()},
	})
	require.NoError(t, err)

	root := wireRoots[signalsPackage+"OpenOutput"]
	root.msg = withoutWireField(root.msg, signalsPackage+"Summary", "dropped")
	require.Nil(t, admitRaw(raw, root), "the older table skips the field")
	root.strict = true
	require.NotNil(t, admitRaw(raw, root), "and the older table does not know it, or this proves nothing")

	output := schemaBeforeDropped(t).Messages().ByName("OpenOutput")
	message := dynamicpb.NewMessage(output)
	require.NoError(t, proto.Unmarshal(raw, message))
	report := message.Get(output.Fields().ByName("event")).Message()
	summary := report.Get(report.Descriptor().Fields().ByName("summary")).Message()
	fields := summary.Descriptor().Fields()
	require.Equal(t, int64(9), summary.Get(fields.ByName("total")).Int())
	require.Equal(t, int64(2), summary.Get(fields.ByName("streaming")).Int())
	require.Equal(t, uint64(4), summary.Get(fields.ByName("revision")).Uint())
	require.NotEmpty(t, summary.GetUnknown(), "the count is kept as a field that it does not know")
}

// A plugin built before the field sends no count, which a host reads as not known and never as zero.
func TestASummaryWithNoDroppedCountIsOneThatIsNotKnown(t *testing.T) {
	read, err := SessionEventFromProto(&signalspb.SessionEvent{
		Kind: signalspb.SessionEventKind_SESSION_EVENT_KIND_SUMMARY, Summary: &signalspb.Summary{Limit: 20},
	})
	require.NoError(t, err)
	require.Nil(t, read.Summary.Dropped)
	zero := SessionEvent{Kind: SessionSummary, Summary: Summary{Dropped: new(0)}}
	require.NotNil(t, zero.ToProto().GetSummary().Dropped, "zero is a count, which is sent")
}
