package signals

import (
	"math"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// ToProto returns the frame as its protobuf message, the wire form of a frame between a plugin and the host. It does
// not copy what the frame holds in the form that the message holds it: the number, int, blob, offsets, bit and
// validity columns of the message are the frame's own slices, so the frame must not change while the message is in
// use, and a series on a grid allocates only its messages. Three things are made, because the wire holds them in
// another form: a time column that is not on a grid becomes steps, a column of enum codes becomes a column of
// uint32, and the tables and labels become messages.
//
// A message is made of any frame, whether Validate accepts it or not, and the decoder of the other side refuses what
// it may not read. Marshal the message with proto.MarshalOptions{Deterministic: true} for bytes that do not change
// from one run to the next.
func (f Frame) ToProto() *signalspb.Frame {
	m := &f.Meta
	return &signalspb.Frame{
		Kind:            wireEnum[signalspb.Kind](m.Kind.Code()),
		VersionMajor:    clampU32(int64(m.Version.Major)),
		VersionMinor:    clampU32(int64(m.Version.Minor)),
		Source:          sourceToProto(&m.Source),
		Subjects:        subjectsToProto(m.Subjects),
		Sources:         sourcesToProto(m.Sources),
		Window:          windowToProto(m.Window),
		ObservedAt:      m.ObservedAt,
		Status:          wireEnum[signalspb.Status](m.Status.Code()),
		Message:         m.Message,
		IdentityScope:   wireEnum[signalspb.IdentityScope](m.IdentityScope.Code()),
		TruncatedCauses: causesToProto(m.Truncated.Causes),
		Seq:             m.Seq,
		Rows:            clampU32(int64(f.Rows)),
		Fields:          fieldsToProto(f.Fields),
	}
}

// sourceToProto returns the message of a source, and nil for a source that says nothing.
func sourceToProto(s *Source) *signalspb.Source {
	if *s == (Source{}) {
		return nil
	}
	return &signalspb.Source{
		PluginId: s.PluginID, ConnectionId: s.ConnectionID, ProviderId: s.ProviderID, DatasourceUid: s.DatasourceUID,
		DatasourceKind: s.DatasourceKind, Native: s.Native,
	}
}

func windowToProto(w *Window) *signalspb.Window {
	if w == nil {
		return nil
	}
	return &signalspb.Window{From: w.From, To: w.To, Step: w.Step}
}

func causesToProto(causes []Cause) []signalspb.Cause {
	if len(causes) == 0 {
		return nil
	}
	out := make([]signalspb.Cause, len(causes))
	for i, cause := range causes {
		out[i] = wireEnum[signalspb.Cause](cause.Code())
	}
	return out
}

func subjectsToProto(entries []SubjectEntry) []*signalspb.SubjectEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*signalspb.SubjectEntry, len(entries))
	for i := range entries {
		e := &entries[i]
		out[i] = &signalspb.SubjectEntry{
			N: e.N, PluginId: e.PluginID, Subject: subjectToProto(&e.Subject), AddressKey: e.AddressKey,
		}
	}
	return out
}

func subjectToProto(s *resourcev2.Subject) *signalspb.Subject {
	out := &signalspb.Subject{Route: &resourcepb.AccessRoute{Connection: s.Route.Connection}}
	if s.Reference != nil {
		out.Reference = referenceToProto(s.Reference)
	}
	if s.Part != nil {
		out.Part = &signalspb.Part{Kind: s.Part.Kind, Name: s.Part.Name}
	}
	return out
}

// referenceToProto makes the message of a reference without checking it: the frame's Validate does that, and checking
// here would check every subject twice. The incarnation is shared with the frame.
func referenceToProto(r *resourcev2.ResourceReference) *resourcepb.ResourceReference {
	a := &r.Address
	address := &resourcepb.ResourceAddress{
		Provider: a.Provider, Authority: a.Authority, Type: a.Type, Id: a.ID, Scope: scopeToProto(a.Scope),
	}
	return &resourcepb.ResourceReference{Address: address, Incarnation: r.Incarnation}
}

func scopeToProto(scope []resourcev2.ScopeEntry) []*resourcepb.ScopeEntry {
	if len(scope) == 0 {
		return nil
	}
	out := make([]*resourcepb.ScopeEntry, len(scope))
	for i := range scope {
		out[i] = &resourcepb.ScopeEntry{Dimension: scope[i].Dimension, Value: scope[i].Value}
	}
	return out
}

func sourcesToProto(entries []SourceEntry) []*signalspb.SourceEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*signalspb.SourceEntry, len(entries))
	for i := range entries {
		e := &entries[i]
		out[i] = &signalspb.SourceEntry{
			N: e.N, Id: e.ID, Subject: e.Subject, Labels: labelsToProto(e.Labels), TimesAreSource: e.TimesAreSource,
		}
	}
	return out
}

func labelsToProto(labels []Label) []*signalspb.Label {
	if len(labels) == 0 {
		return nil
	}
	out := make([]*signalspb.Label, len(labels))
	for i := range labels {
		out[i] = &signalspb.Label{Key: labels[i].Key, Value: labels[i].Value}
	}
	return out
}

func fieldsToProto(fields []Field) []*signalspb.Field {
	if len(fields) == 0 {
		return nil
	}
	out := make([]*signalspb.Field, len(fields))
	for i := range fields {
		out[i] = fieldToProto(&fields[i])
	}
	return out
}

func fieldToProto(f *Field) *signalspb.Field {
	out := &signalspb.Field{
		Name:    f.Name,
		Display: f.Display,
		Type:    wireEnum[signalspb.FieldType](f.Type.Code()),
		Unit:    string(f.Unit),
		Labels:  labelsToProto(f.Labels),
		Valid:   f.Valid,
		Times:   stepsOf(f.Times, f.Valid),
		Numbers: f.Numbers,
		Ints:    f.Ints,
		Blob:    f.Blob,
		Offsets: f.Offsets,
		Bits:    f.Bits,
		Codes:   codesToWire(f.Codes),
		Refs:    f.Refs,
	}
	if f.Grid != (Grid{}) {
		out.Grid = &signalspb.Grid{From: f.Grid.From, Step: f.Grid.Step}
	}
	return out
}

// stepsOf returns a time column as the wire holds it: the first row that has a value holds its time, each later one
// holds its time minus the time of the row that had a value before it, and a row that has none holds zero. Steps
// are small for the times of a series and of a log, so each takes a few bytes where a time takes eight. The
// subtraction wraps for times that are out of range, and the sum on the other side wraps back to them.
func stepsOf(times []int64, valid []byte) []int64 {
	if len(times) == 0 {
		return nil
	}
	steps := make([]int64, len(times))
	var at int64
	for i, t := range times {
		if hasValue(valid, i) {
			steps[i] = t - at
			at = t
		}
	}
	return steps
}

// codesToWire returns the codes of an enum column in the type that the wire holds them in.
func codesToWire(codes []uint16) []uint32 {
	if len(codes) == 0 {
		return nil
	}
	out := make([]uint32, len(codes))
	for i, code := range codes {
		out[i] = uint32(code)
	}
	return out
}

// hasValue reports whether row i has a value, given the validity bits of its column. A row beyond the bits has none, so
// that a frame whose bits are too few does not stop the codecs, and Validate refuses it.
func hasValue(valid []byte, i int) bool {
	return valid == nil || (i>>bitShift < len(valid) && bitSet(valid, i))
}

// wireEnum returns the enum of the wire that has the code of a word, which is the number of its position in its
// vocabulary and is 0 for a word that is not in it.
func wireEnum[E ~int32](code int) E {
	return E(code)
}

// clampU32 returns x as the type that the wire holds a count in, and the end of the range for an x that is beyond it.
func clampU32(x int64) uint32 {
	return uint32(max(0, min(x, math.MaxUint32)))
}
