package signals

import (
	"math"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// FromProto returns the frame that a protobuf message holds. The message comes from another process, so nothing in
// it is trusted. The decoder checks the rows, the tables, the fields and the labels that the message declares
// against the caps of limits.go before it allocates for any of them, so a message that says that it has 2^31 rows
// costs nothing, and it checks that every column has as many values as the frame has rows, that the validity bits
// are as many as the rows need, and that the offsets of a string column start at zero, never go back and end at the
// end of its blob. A message that fails a check is refused with an *Error, and a message that is not a frame at all
// is refused with RuleWire.
//
// FromProto does not run Validate, and the host does, because a stream frame is checked with the tables of its
// session, which the decoder does not have, and because the rest of what Validate checks is rules of the contract
// that a decoder has no use of: that a subject is valid and has the address key it carries, that a time is in range,
// that a number is finite, that an enum code is a word of its vocabulary, that a null holds nothing and that the
// rules of the kind hold. A word that is not one of a vocabulary, such as a kind or a status that a newer version
// adds, is kept as no word, and an enum code is kept as it came, so that Validate refuses the frame and nothing
// reads it as a known value. The identity scope is the one exception: it is optional, so no word would say that the
// frame has one that this version does not know, and FromProto refuses it.
//
// The frame adopts the message's columns without copying them: the numbers, the ints, the blob and the offsets of a
// string column, the bit sets, the validity bits and the refs are the message's own slices, and so are the strings
// of the tables. The message must therefore not change while the frame is in use, and FromProto does not change it.
// Two columns cannot be adopted, and each is made once, whatever the number of rows: a time column that is not on a
// grid, because the message holds steps and the frame holds times, and the codes of an enum column, because the
// message holds them as uint32 and the frame as uint16. The bytes of the blob were copied from the input once by the
// protobuf runtime when it decoded the message, which is a copy that this package cannot avoid, because a transport
// reuses its buffers.
func FromProto(msg *signalspb.Frame) (Frame, error) {
	f, err := frameFromProto(msg)
	if err != nil {
		return Frame{}, err
	}
	return f, nil
}

func frameFromProto(msg *signalspb.Frame) (Frame, *Error) {
	if msg == nil {
		return Frame{}, refuseWire("", NoRow, "the message holds no frame")
	}
	kind := KindFromCode(int(msg.GetKind()))
	s, known := schemaOf(kind)
	limit := MaxRows
	if known {
		limit = s.maxRows
	}
	rows := u32ToInt(msg.GetRows())
	if rows > limit {
		return Frame{}, refuseFrame(RuleRows, "the frame has more rows than its kind allows")
	}
	if err := checkProtoCounts(msg); err != nil {
		return Frame{}, err
	}
	meta, err := metaFromProto(msg, kind)
	if err != nil {
		return Frame{}, err
	}
	fields, err := fieldsFromProto(msg.GetFields(), rows, &s)
	if err != nil {
		return Frame{}, err
	}
	f := Frame{Meta: meta, Rows: rows, Fields: fields}
	if frameSize(&f) > MaxResponseBytes {
		return Frame{}, refuseFrame(RuleSize, "the frame holds more bytes than the cap allows")
	}
	return f, nil
}

// checkProtoCounts checks the counts of the message's lists against their caps, before any list is converted.
func checkProtoCounts(msg *signalspb.Frame) *Error {
	switch {
	case len(msg.GetSubjects()) > MaxTableEntries || len(msg.GetSources()) > MaxTableEntries:
		return refuseFrame(RuleTableSize, "a table of the frame has more entries than the cap allows")
	case len(msg.GetFields()) > maxFields:
		return refuseFrame(RuleFields, "the frame has more fields than any kind has")
	case len(msg.GetTruncatedCauses()) > len(Causes()):
		return refuseFrame(RuleTruncated, "the frame has more causes of truncation than there are causes")
	}
	for _, entry := range msg.GetSubjects() {
		if len(entry.GetSubject().GetReference().GetAddress().GetScope()) > MaxSubjectScope {
			return refuse(RuleSubjectEntry, TableSubjects, NoRow,
				"the address of a subject has more scope entries than the cap allows")
		}
	}
	return nil
}

func metaFromProto(msg *signalspb.Frame, kind Kind) (Meta, *Error) {
	sources, err := sourcesFromProto(msg.GetSources())
	if err != nil {
		return Meta{}, err
	}
	scope := IdentityScopeFromCode(int(msg.GetIdentityScope()))
	if scope == "" && msg.GetIdentityScope() != signalspb.IdentityScope_IDENTITY_SCOPE_UNSPECIFIED {
		// The scope is optional, so that no word would say that the frame has one that this version does not know, and
		// the frame would be read as if it had none. It is refused here, where the number is still known.
		return Meta{}, refuseFrame(RuleIdentityScope, "the identity scope of the frame is not an identity scope")
	}
	causes := causesFromProto(msg.GetTruncatedCauses())
	return Meta{
		Kind:          kind,
		Version:       Version{Major: u32ToInt(msg.GetVersionMajor()), Minor: u32ToInt(msg.GetVersionMinor())},
		Source:        sourceFromProto(msg.GetSource()),
		Subjects:      subjectsFromProto(msg.GetSubjects()),
		Sources:       sources,
		Window:        windowFromProto(msg.GetWindow()),
		ObservedAt:    msg.ObservedAt,
		Status:        StatusFromCode(int(msg.GetStatus())),
		Message:       msg.GetMessage(),
		IdentityScope: scope,
		Truncated:     Truncation{Truncated: len(causes) > 0, Causes: causes},
		Seq:           msg.Seq,
	}, nil
}

func sourceFromProto(s *signalspb.Source) Source {
	return Source{
		PluginID: s.GetPluginId(), ConnectionID: s.GetConnectionId(), ProviderID: s.GetProviderId(),
		DatasourceUID: s.GetDatasourceUid(), DatasourceKind: s.GetDatasourceKind(), Native: s.GetNative(),
	}
}

func windowFromProto(w *signalspb.Window) *Window {
	if w == nil {
		return nil
	}
	return &Window{From: w.GetFrom(), To: w.GetTo(), Step: w.GetStep()}
}

// causesFromProto returns the causes of the message, and the empty text for a number that is not a cause: Validate
// refuses it, so that no one reads it as a known cause.
func causesFromProto(causes []signalspb.Cause) []Cause {
	if len(causes) == 0 {
		return nil
	}
	out := make([]Cause, len(causes))
	for i, cause := range causes {
		out[i] = CauseFromCode(int(cause))
	}
	return out
}

func subjectsFromProto(entries []*signalspb.SubjectEntry) []SubjectEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]SubjectEntry, len(entries))
	for i, e := range entries {
		out[i] = SubjectEntry{
			N: e.GetN(), PluginID: e.GetPluginId(), Subject: subjectFromProto(e.GetSubject()), AddressKey: e.GetAddressKey(),
		}
	}
	return out
}

// subjectFromProto returns the subject of a message without checking it: Validate does that, and checking here would
// check every subject twice. The incarnation is shared with the message.
func subjectFromProto(m *signalspb.Subject) resourcev2.Subject {
	s := resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: m.GetRoute().GetConnection()}}
	if ref := m.GetReference(); ref != nil {
		reference := referenceFromProto(ref)
		s.Reference = &reference
	}
	if part := m.GetPart(); part != nil {
		s.Part = &resourcev2.Part{Kind: part.GetKind(), Name: part.GetName()}
	}
	return s
}

func referenceFromProto(m *resourcepb.ResourceReference) resourcev2.ResourceReference {
	a := m.GetAddress()
	return resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{
			Provider: a.GetProvider(), Authority: a.GetAuthority(), Type: a.GetType(), ID: a.GetId(),
			Scope: scopeFromProto(a.GetScope()),
		},
		Incarnation: m.Incarnation,
	}
}

func scopeFromProto(scope []*resourcepb.ScopeEntry) []resourcev2.ScopeEntry {
	if len(scope) == 0 {
		return nil
	}
	out := make([]resourcev2.ScopeEntry, len(scope))
	for i, entry := range scope {
		out[i] = resourcev2.ScopeEntry{Dimension: entry.GetDimension(), Value: entry.GetValue()}
	}
	return out
}

func sourcesFromProto(entries []*signalspb.SourceEntry) ([]SourceEntry, *Error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]SourceEntry, len(entries))
	for i, e := range entries {
		if len(e.GetLabels()) > MaxLabels {
			return nil, refuse(RuleSourceEntry, TableSources, i, "the entry has more labels than the cap allows")
		}
		out[i] = SourceEntry{
			N: e.GetN(), ID: e.GetId(), Subject: e.GetSubject(), Labels: labelsFromProto(e.GetLabels()),
			TimesAreSource: e.GetTimesAreSource(),
		}
	}
	return out, nil
}

func labelsFromProto(labels []*signalspb.Label) []Label {
	if len(labels) == 0 {
		return nil
	}
	out := make([]Label, len(labels))
	for i, label := range labels {
		out[i] = Label{Key: label.GetKey(), Value: label.GetValue()}
	}
	return out
}

func fieldsFromProto(msgs []*signalspb.Field, rows int, s *schema) ([]Field, *Error) {
	if len(msgs) == 0 {
		return nil, nil
	}
	out := make([]Field, len(msgs))
	for i, m := range msgs {
		if err := fieldFromProto(&out[i], m, rows, s.roleAt(i)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fieldFromProto reads a field of a frame of rows rows. Every list that it allocates for is checked against rows first,
// and the shape of the field is checked with the rules that Validate checks it with: the columns, the validity bits and
// the offsets.
func fieldFromProto(f *Field, m *signalspb.Field, rows int, role string) *Error {
	if len(m.GetLabels()) > MaxLabels {
		return refuse(RuleLabels, role, NoRow, "there are more labels than the cap allows")
	}
	if len(m.GetTimes()) > rows || len(m.GetCodes()) > rows {
		return refuse(RuleColumn, role, NoRow, "the field does not have as many values as the frame has rows")
	}
	*f = Field{
		Name:    m.GetName(),
		Display: m.GetDisplay(),
		Type:    FieldTypeFromCode(int(m.GetType())),
		Unit:    unit.ID(m.GetUnit()),
		Labels:  labelsFromProto(m.GetLabels()),
		Valid:   nilIfEmpty(m.GetValid()),
		Numbers: nilIfEmpty(m.GetNumbers()),
		Ints:    nilIfEmpty(m.GetInts()),
		Blob:    nilIfEmpty(m.GetBlob()),
		Offsets: nilIfEmpty(m.GetOffsets()),
		Bits:    nilIfEmpty(m.GetBits()),
		Refs:    nilIfEmpty(m.GetRefs()),
	}
	if g := m.GetGrid(); g != nil {
		f.Grid = Grid{From: g.GetFrom(), Step: g.GetStep()}
	}
	if f.Valid != nil {
		if err := checkValidity(f, rows, role); err != nil {
			return err
		}
	}
	var err *Error
	if f.Times, err = timesFromSteps(m.GetTimes(), f.Valid, role); err != nil {
		return err
	}
	if f.Codes, err = codesFromWire(m.GetCodes(), role); err != nil {
		return err
	}
	if err = checkColumns(f, rows, role); err != nil {
		return err
	}
	if f.Type == TypeString {
		return checkOffsets(f, role)
	}
	return nil
}

// timesFromSteps returns the times that the steps of a time column come to, as stepsOf makes them: the running sum of
// the steps of the rows that have a value. A row that has none must hold the step zero, as a null holds the zero value
// in its place. The validity bits are checked before this, so each row that the steps have a bit for is in them.
func timesFromSteps(steps []int64, valid []byte, role string) ([]int64, *Error) {
	if len(steps) == 0 {
		return nil, nil
	}
	times := make([]int64, len(steps))
	var at int64
	for i, step := range steps {
		if !hasValue(valid, i) {
			if step != 0 {
				return nil, refuse(RuleNull, role, i, "a null holds a step and not the zero step")
			}
			continue
		}
		at += step
		times[i] = at
	}
	return times, nil
}

// codesFromWire returns the codes of an enum column as the frame holds them. A code that a column cannot hold is
// refused, and every other code is kept as it came, for Validate to refuse if no word has it.
func codesFromWire(codes []uint32, role string) ([]uint16, *Error) {
	if len(codes) == 0 {
		return nil, nil
	}
	out := make([]uint16, len(codes))
	for i, code := range codes {
		if code > math.MaxUint16 {
			return nil, refuse(RuleEnum, role, i, "a code is beyond what a column of enum codes holds")
		}
		out[i] = uint16(code)
	}
	return out, nil
}
