package signals_test

import (
	"math"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// freshMessage returns the message of a frame as a receiver has it: decoded from bytes, so that its columns are its
// own and a test that changes them does not change the frame that it came from.
func freshMessage(t testing.TB, f signals.Frame) *signalspb.Frame {
	t.Helper()
	var msg signalspb.Frame
	require.NoError(t, proto.Unmarshal(marshal(t, f.ToProto()), &msg))
	return &msg
}

// protoCase is a message that breaks one rule of what a decoder reads, and what its refusal must say.
type protoCase struct {
	name   string
	rule   signals.Rule
	field  string
	row    int
	base   frameFn
	change func(m *signalspb.Frame)
}

func protoCases() []protoCase {
	rule := func(
		name string, r signals.Rule, field string, row int, base frameFn, change func(m *signalspb.Frame),
	) protoCase {
		return protoCase{name: name, rule: r, field: field, row: row, base: base, change: change}
	}
	return []protoCase{
		rule("rows beyond the cap of every kind", signals.RuleRows, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Rows = signals.MaxRows + 1 }),
		rule("rows beyond the cap of the numeric kind", signals.RuleRows, "", signals.NoRow, numericBase,
			func(m *signalspb.Frame) { m.Rows = signals.MaxSubjects + 1 }),
		rule("rows by the billion", signals.RuleRows, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Rows = math.MaxUint32 }),
		rule("2^31 rows", signals.RuleRows, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Rows = 1 << 31 }),
		rule("an identity scope that no word has", signals.RuleIdentityScope, "", signals.NoRow, gridBase,
			func(m *signalspb.Frame) { m.IdentityScope = 99 }),
		rule("too many subjects", signals.RuleTableSize, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Subjects = make([]*signalspb.SubjectEntry, signals.MaxTableEntries+1) }),
		rule("too many log sources", signals.RuleTableSize, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Sources = make([]*signalspb.SourceEntry, signals.MaxTableEntries+1) }),
		rule("too many fields", signals.RuleFields, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields = append(m.Fields, make([]*signalspb.Field, 10)...) }),
		rule("too many causes", signals.RuleTruncated, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.TruncatedCauses = make([]signalspb.Cause, len(signals.Causes())+1) }),
		rule("too many labels on a log source", signals.RuleSourceEntry, signals.TableSources, 0, logsBase,
			func(m *signalspb.Frame) { m.Sources[0].Labels = make([]*signalspb.Label, signals.MaxLabels+1) }),
		rule("too many labels on a field", signals.RuleLabels, "body", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Labels = make([]*signalspb.Label, signals.MaxLabels+1) }),
		rule("more times than rows", signals.RuleColumn, "time", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsTime].Times = append(m.Fields[logsTime].Times, 1) }),
		rule("fewer times than rows", signals.RuleColumn, "time", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsTime].Times = m.GetFields()[logsTime].GetTimes()[1:] }),
		rule("numbers on a time field", signals.RuleColumn, "time", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsTime].Numbers = []float64{1} }),
		rule("fewer refs than rows", signals.RuleColumn, "source", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSource].Refs = m.GetFields()[logsSource].GetRefs()[1:] }),
		rule("more codes than rows", signals.RuleColumn, "severity", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSeverity].Codes = append(m.Fields[logsSeverity].Codes, 1) }),
		rule("fewer codes than rows", signals.RuleColumn, "severity", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSeverity].Codes = m.GetFields()[logsSeverity].GetCodes()[1:] }),
		rule("a code that a column cannot hold", signals.RuleEnum, "severity", 0, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSeverity].Codes[0] = 70_000 }),
		rule("too few validity bits", signals.RuleValidity, "severity", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSeverity].Valid = m.GetFields()[logsSeverity].GetValid()[1:] }),
		rule("a validity bit after the last row", signals.RuleValidity, "severity", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsSeverity].Valid[3] |= 0x80 }),
		rule("a bit after the last row of a bool field", signals.RuleColumn, "replay", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsReplay].Bits[3] |= 0x80 }),
		rule("no offsets", signals.RuleColumn, "body", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Offsets = nil }),
		rule("offsets that do not start at zero", signals.RuleOffsets, "body", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Offsets[0] = 1 }),
		rule("offsets that go back", signals.RuleOffsets, "body", 4, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Offsets[5] = 0 }),
		rule("offsets that end short of the blob", signals.RuleOffsets, "body", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Offsets[30]-- }),
		rule("offsets that end past the blob", signals.RuleOffsets, "body", signals.NoRow, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsBody].Offsets[30]++ }),
		rule("a blob beyond the cap of a frame", signals.RuleSize, "", signals.NoRow, logsBase,
			func(m *signalspb.Frame) {
				blob := make([]byte, signals.MaxResponseBytes+1)
				m.Fields[logsBody].Blob = blob
				m.Fields[logsBody].Offsets[30] = uint32(len(blob))
			}),
		rule("a null that holds a step", signals.RuleNull, "observedAt", 4, numericBase,
			func(m *signalspb.Frame) { m.Fields[numericTime].Times[4] = 5 }),
		rule("a grid on a field that is not a time", signals.RuleColumn, "value", signals.NoRow, gridBase,
			func(m *signalspb.Frame) { m.Fields[seriesValue].Grid = &signalspb.Grid{From: 1, Step: 1} }),
	}
}

func TestFromProtoRefusesWhatAMessageMustNotHold(t *testing.T) {
	for _, tc := range protoCases() {
		t.Run(tc.name, func(t *testing.T) {
			msg := freshMessage(t, tc.base(t))
			tc.change(msg)
			_, err := signals.FromProto(msg)
			refusal := requireRefusal(t, err, tc.rule)
			require.Equal(t, tc.field, refusal.Field)
			require.Equal(t, tc.row, refusal.Row)
			require.NotEmpty(t, refusal.Detail)
		})
	}
}

func TestFromProtoRefusesAMessageThatIsNotAFrame(t *testing.T) {
	_, err := signals.FromProto(nil)
	requireRule(t, err, signals.RuleWire)
}

// A message that says that it has billions of rows costs nothing: the decoder refuses it before it allocates for a
// row, so it allocates no more than the refusal, whatever the message claims.
func TestAMessageThatClaimsBillionsOfRowsCostsNothing(t *testing.T) {
	msg := &signalspb.Frame{
		Kind: signalspb.Kind_KIND_LOGS, VersionMajor: 1, Rows: math.MaxUint32,
		Fields: []*signalspb.Field{{Name: "time", Type: signalspb.FieldType_FIELD_TYPE_TIME}},
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := signals.FromProto(msg)
	runtime.ReadMemStats(&after)
	requireRule(t, err, signals.RuleRows)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(4<<10), "the refusal allocates about what one error is")
}

// A word that a newer version adds is kept as no word and a code as it came, so that Validate refuses the frame and
// nothing reads the number as a known value.
func TestFromProtoKeepsANumberThatNoWordHas(t *testing.T) {
	const unknown = 99
	for _, tc := range []struct {
		name   string
		rule   signals.Rule
		base   frameFn
		change func(m *signalspb.Frame)
		check  func(t *testing.T, f signals.Frame)
	}{
		{"a kind", signals.RuleKind, logsBase, func(m *signalspb.Frame) { m.Kind = unknown },
			func(t *testing.T, f signals.Frame) { require.Equal(t, signals.Kind(""), f.Meta.Kind) }},
		{"a status", signals.RuleStatus, logsBase, func(m *signalspb.Frame) { m.Status = unknown },
			func(t *testing.T, f signals.Frame) { require.Equal(t, signals.Status(""), f.Meta.Status) }},
		{"a cause", signals.RuleTruncated, logsBase,
			func(m *signalspb.Frame) { m.TruncatedCauses = []signalspb.Cause{unknown} },
			func(t *testing.T, f signals.Frame) {
				require.Equal(t, signals.Truncation{Truncated: true, Causes: []signals.Cause{""}}, f.Meta.Truncated)
			}},
		{"a code of an enum column", signals.RuleEnum, logsBase,
			func(m *signalspb.Frame) { m.Fields[logsOrigin].Codes[0] = unknown },
			func(t *testing.T, f signals.Frame) { require.EqualValues(t, unknown, f.Fields[logsOrigin].Codes[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := freshMessage(t, tc.base(t))
			tc.change(msg)
			f, err := signals.FromProto(msg)
			require.NoError(t, err, "a decoder keeps what it cannot read, and does not refuse it")
			tc.check(t, f)
			requireRule(t, f.Validate(nil), tc.rule)
		})
	}
}

// The frame that FromProto returns holds the message's own columns, and ToProto makes a message that holds the
// frame's, so a frame goes to the wire and comes back with no copy of the columns that the wire holds as they are.
// The times and the enum codes are the two that are converted, and are made again.
func TestTheCodecsDoNotCopyWhatTheWireHoldsAsItIs(t *testing.T) {
	t.Run("a grid series", func(t *testing.T) {
		frame := gridBase(t)
		msg := frame.ToProto()
		value := &frame.Fields[seriesValue]
		sent := msg.GetFields()[seriesValue]
		require.Same(t, &value.Numbers[0], &sent.GetNumbers()[0], "encoding copies the numbers of the frame: none")
		require.Same(t, &value.Valid[0], &sent.GetValid()[0], "and its validity bits")
		wire := freshMessage(t, frame)
		back, err := signals.FromProto(wire)
		require.NoError(t, err)
		received := wire.GetFields()[seriesValue]
		require.Same(t, &received.GetNumbers()[0], &back.Fields[seriesValue].Numbers[0])
		require.Same(t, &received.GetValid()[0], &back.Fields[seriesValue].Valid[0])
	})
	t.Run("a logs frame", func(t *testing.T) {
		frame := logsBase(t)
		msg := frame.ToProto()
		body, sent := &frame.Fields[logsBody], msg.GetFields()[logsBody]
		require.Same(t, &body.Blob[0], &sent.GetBlob()[0])
		require.Same(t, &body.Offsets[0], &sent.GetOffsets()[0])
		wire := freshMessage(t, frame)
		back, err := signals.FromProto(wire)
		require.NoError(t, err)
		fields := wire.GetFields()
		require.Same(t, &fields[logsBody].GetBlob()[0], &back.Fields[logsBody].Blob[0])
		require.Same(t, &fields[logsBody].GetOffsets()[0], &back.Fields[logsBody].Offsets[0])
		require.Same(t, &fields[logsReplay].GetBits()[0], &back.Fields[logsReplay].Bits[0])
		require.Same(t, &fields[logsSource].GetRefs()[0], &back.Fields[logsSource].Refs[0])
		require.Same(t, &fields[logsSeverity].GetValid()[0], &back.Fields[logsSeverity].Valid[0])
	})
}

// A decoder does not change the message that it reads: a frame that FromProto returns holds the message's columns,
// and a second decode of the same message must give the same frame.
func TestFromProtoDoesNotChangeTheMessage(t *testing.T) {
	for name, frame := range kinds(t) {
		t.Run(string(name), func(t *testing.T) {
			msg := freshMessage(t, frame)
			before := proto.Clone(msg)
			first, err := signals.FromProto(msg)
			require.NoError(t, err)
			require.True(t, proto.Equal(before, msg), "the message is as it was")
			second, err := signals.FromProto(msg)
			require.NoError(t, err)
			require.Equal(t, first, second)
			require.Equal(t, frame, first)
		})
	}
}

// A frame that Validate refuses is still a frame that encodes, and the other side refuses it: a codec is no check, and
// no frame that has columns of another length than its rows stops it.
func TestACodecDoesNotPanicOnAFrameThatIsNotValid(t *testing.T) {
	for name, frame := range kinds(t) {
		t.Run(string(name), func(t *testing.T) {
			broken := padRows(frame, frame.Rows+3)
			broken.Rows = frame.Rows
			require.NotPanics(t, func() {
				_, err := signals.FromProto(freshMessage(t, broken))
				var refusal *signals.Error
				require.ErrorAs(t, err, &refusal, "the other side refuses the frame with a typed error")
			})
			require.NotPanics(t, func() {
				_, err := broken.AppendJSON(nil)
				var refusal *signals.Error
				require.ErrorAs(t, err, &refusal, "and so does the window's encoder")
			})
		})
	}
}
