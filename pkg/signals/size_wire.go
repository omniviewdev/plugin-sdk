package signals

import "math/bits"

// What a response costs on the wire and in memory, counted as ToProto writes it and as admission counts it, so that the
// sender refuses what the receiver would. Both counts add up lengths and allocate nothing.

// responseCosts returns the three measures that a response is held to: its Size, which MaxResponseBytes bounds; the
// bytes that its messages cost a decoder and a conversion, which maxWireStructBytes bounds; and its bytes on the wire,
// which MaxWireMessageBytes bounds.
func responseCosts(r *QueryResponse) (int, int, int) {
	frame := wireShapes.common.frame
	size, structs, encoded := 0, wireShapes.response.cost, textLen(r.NextCursor)
	for i := range r.Frames {
		f := &r.Frames[i]
		size += f.Size()
		structs += frame.slot() + frameStructCost(f)
		encoded += messageLen(frameEncodedBytes(f))
	}
	return size, structs, encoded
}

// frameStructCost returns what the messages of a frame cost a decoder and a conversion, which is what admission charges
// for the frame's bytes: the frame, its source and window when it has them, each entry of its tables with what is in
// it,
// and each field with its labels and its grid, each message at its cost and each element of a list at its slot too.
func frameStructCost(f *Frame) int {
	c := &wireShapes.common
	m := &f.Meta
	cost := c.frame.cost
	if m.Source != (Source{}) {
		cost += c.source.cost
	}
	if m.Window != nil {
		cost += c.window.cost
	}
	for i := range m.Subjects {
		subject := &m.Subjects[i].Subject
		cost += c.subjectEntry.element() + c.subject.cost + c.route.cost
		if ref := subject.Reference; ref != nil {
			cost += c.reference.cost + c.address.cost + len(ref.Address.Scope)*c.scopeEntry.element()
		}
		if subject.Part != nil {
			cost += c.part.cost
		}
	}
	for i := range m.Sources {
		cost += c.sourceEntry.element() + len(m.Sources[i].Labels)*c.label.element()
	}
	for i := range f.Fields {
		cost += c.columns.element() + len(f.Fields[i].Labels)*c.label.element()
		if f.Fields[i].Grid != (Grid{}) {
			cost += c.grid.cost
		}
	}
	return cost
}

// The widths of what protobuf writes: a varint takes a byte for each seven bits, and a tag of a field below sixteen is
// one byte, which every field of the wire is.
const (
	varintGroupBits = 7
	tagBytes        = 1
	signShift       = 63
)

func varintLen(x uint64) int { return (bits.Len64(x|1) + varintGroupBits - 1) / varintGroupBits }

// unsigned returns a length or a count as the number that is written, which is never negative.
func unsigned(n int) uint64 { return uint64(max(n, 0)) }

// zigzag returns the number that a sint64 is written as.
func zigzag(x int64) uint64 { return uint64(x<<1) ^ uint64(x>>signShift) } //nolint:gosec // It is the encoding.

// messageLen is the bytes of a message field whose body is size bytes, which is written even when it is empty.
func messageLen(size int) int { return tagBytes + varintLen(unsigned(size)) + size }

// textLen is the bytes of a string field, which is not written when it is empty.
func textLen(s string) int {
	if s == "" {
		return 0
	}
	return messageLen(len(s))
}

// uintLen is the bytes of a number field, which is not written when it is zero.
func uintLen(x uint64) int {
	if x == 0 {
		return 0
	}
	return tagBytes + varintLen(x)
}

func sintLen(x int64) int { return uintLen(zigzag(x)) }

// packedLen is the bytes of a packed list whose body is size bytes.
func packedLen(size int) int {
	if size == 0 {
		return 0
	}
	return messageLen(size)
}

func codeLen(code int) int { return uintLen(unsigned(code)) }

// frameEncodedBytes returns the bytes of the message that Frame.ToProto makes, as protobuf writes it.
func frameEncodedBytes(f *Frame) int {
	m := &f.Meta
	n := codeLen(m.Kind.Code()) + uintLen(uint64(clampU32(int64(m.Version.Major)))) +
		uintLen(uint64(clampU32(int64(m.Version.Minor)))) + textLen(m.Message) + codeLen(m.Status.Code()) +
		codeLen(m.IdentityScope.Code()) + uintLen(uint64(clampU32(int64(f.Rows))))
	if m.Source != (Source{}) {
		n += messageLen(sourceBytes(&m.Source))
	}
	if m.Window != nil {
		n += messageLen(sintLen(m.Window.From) + sintLen(m.Window.To) + sintLen(m.Window.Step))
	}
	if m.ObservedAt != nil {
		n += tagBytes + varintLen(zigzag(*m.ObservedAt))
	}
	if m.Seq != nil {
		n += tagBytes + varintLen(*m.Seq)
	}
	causes := 0
	for _, cause := range m.Truncated.Causes {
		causes += varintLen(unsigned(cause.Code()))
	}
	n += packedLen(causes)
	for i := range m.Subjects {
		n += messageLen(subjectEntryBytes(&m.Subjects[i]))
	}
	for i := range m.Sources {
		n += messageLen(sourceEntryBytes(&m.Sources[i]))
	}
	for i := range f.Fields {
		n += messageLen(fieldBytes(f.Fields[i]))
	}
	return n
}

func sourceBytes(s *Source) int {
	n := textLen(s.PluginID) + textLen(s.ConnectionID) + textLen(s.ProviderID) + textLen(s.DatasourceUID) +
		textLen(s.DatasourceKind)
	if s.Native {
		n += tagBytes + 1
	}
	return n
}

func subjectEntryBytes(e *SubjectEntry) int {
	s := &e.Subject
	subject := messageLen(textLen(s.Route.Connection))
	if ref := s.Reference; ref != nil {
		a := &ref.Address
		address := textLen(a.Provider) + textLen(a.Authority) + textLen(a.Type) + textLen(a.ID)
		for i := range a.Scope {
			address += messageLen(textLen(a.Scope[i].Dimension) + textLen(a.Scope[i].Value))
		}
		reference := messageLen(address)
		if ref.Incarnation != nil {
			reference += messageLen(len(*ref.Incarnation))
		}
		subject += messageLen(reference)
	}
	if s.Part != nil {
		subject += messageLen(textLen(s.Part.Kind) + textLen(s.Part.Name))
	}
	return uintLen(uint64(e.N)) + textLen(e.PluginID) + messageLen(subject) + textLen(e.AddressKey)
}

func labelsBytes(labels []Label) int {
	n := 0
	for i := range labels {
		n += messageLen(textLen(labels[i].Key) + textLen(labels[i].Value))
	}
	return n
}

func sourceEntryBytes(e *SourceEntry) int {
	n := uintLen(uint64(e.N)) + textLen(e.ID) + uintLen(uint64(e.Subject)) + labelsBytes(e.Labels)
	if e.TimesAreSource {
		n += tagBytes + 1
	}
	return n
}

func fieldBytes(f Field) int {
	n := textLen(f.Name) + textLen(f.Display) + codeLen(f.Type.Code()) + textLen(string(f.Unit)) +
		labelsBytes(f.Labels) + packedLen(len(f.Valid)) + packedLen(fixed64Width*len(f.Numbers)) +
		packedLen(len(f.Blob)) + packedLen(len(f.Bits))
	if f.Grid != (Grid{}) {
		n += messageLen(sintLen(f.Grid.From) + sintLen(f.Grid.Step))
	}
	return n + timesBytes(&f) + intsBytes(f.Ints) + offsetsBytes(f.Offsets) + codesBytes(f.Codes) + refsBytes(f.Refs)
}

// timesBytes is the bytes of a time column as stepsOf makes it: the first row that has a value holds its time and each
// later one the step from the one before, and a row that has none holds zero, which is a byte.
func timesBytes(f *Field) int {
	body := 0
	var at int64
	for i, t := range f.Times {
		if hasValue(f.Valid, i) {
			body += varintLen(zigzag(t - at))
			at = t
		} else {
			body++
		}
	}
	return packedLen(body)
}

func intsBytes(ints []int64) int {
	body := 0
	for _, x := range ints {
		body += varintLen(zigzag(x))
	}
	return packedLen(body)
}

func offsetsBytes(offsets []uint32) int {
	body := 0
	for _, x := range offsets {
		body += varintLen(uint64(x))
	}
	return packedLen(body)
}

func refsBytes(refs []uint32) int { return offsetsBytes(refs) }

func codesBytes(codes []uint16) int {
	body := 0
	for _, x := range codes {
		body += varintLen(uint64(x))
	}
	return packedLen(body)
}
