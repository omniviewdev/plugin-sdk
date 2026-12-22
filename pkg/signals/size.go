package signals

import resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

// The widths of the elements of the columns, as the wire holds them and as Size counts them.
const (
	timeWidth   = 8
	numberWidth = 8
	intWidth    = 8
	offsetWidth = 4
	codeWidth   = 2
	refWidth    = 4
	gridWidth   = 2 * intWidth
	flagWidth   = 1
	// sourceEntryWidth is the number, the subject and the flag of an entry of the log source table.
	sourceEntryWidth = 2*refWidth + flagWidth
)

// Size returns the bytes that the frame holds: what its columns hold, what its tables hold, and the text of its fields
// and its meta. It counts the data and no Go header, so it is what a cache charges for a frame and what the cap
// MaxResponseBytes bounds. It adds up lengths and allocates nothing.
func (f Frame) Size() int { return frameSize(&f) }

// frameSize is Size, for a caller that holds a pointer and has no use of a copy of the frame.
func frameSize(f *Frame) int {
	size := metaSize(&f.Meta)
	for i := range f.Fields {
		size += fieldSize(&f.Fields[i])
	}
	return size
}

// metaSize returns the bytes of the text of the source and the message, and of the tables, of a frame's meta.
func metaSize(m *Meta) int {
	source := &m.Source
	size := len(source.PluginID) + len(source.ConnectionID) + len(source.ProviderID) + len(source.DatasourceUID) +
		len(source.DatasourceKind) + len(m.Message)
	for i := range m.Subjects {
		size += subjectEntrySize(&m.Subjects[i])
	}
	for i := range m.Sources {
		size += sourceEntrySize(&m.Sources[i])
	}
	return size
}

// Size returns the bytes that the entry holds in a session's tables, which is what MaxSessionTableBytes bounds.
func (e SubjectEntry) Size() int { return subjectEntrySize(&e) }

// Size returns the bytes that the entry holds in a session's tables, which is what MaxSessionTableBytes bounds.
func (e SourceEntry) Size() int { return sourceEntrySize(&e) }

// subjectEntrySize returns the bytes of an entry of the subject table: its number and all of its text.
func subjectEntrySize(e *SubjectEntry) int {
	size := refWidth + len(e.PluginID) + len(e.AddressKey) + len(e.Subject.Route.Connection)
	if ref := e.Subject.Reference; ref != nil {
		address := &ref.Address
		size += len(address.Provider) + len(address.Authority) + len(address.Type) + len(address.ID)
		for i := range address.Scope {
			size += len(address.Scope[i].Dimension) + len(address.Scope[i].Value)
		}
		if ref.Incarnation != nil {
			size += len(*ref.Incarnation)
		}
	}
	return size + partSize(e.Subject.Part)
}

func partSize(part *resourcev2.Part) int {
	if part == nil {
		return 0
	}
	return len(part.Kind) + len(part.Name)
}

// sourceEntrySize returns the bytes of an entry of the log source table: its number, subject and flag, and its text.
func sourceEntrySize(e *SourceEntry) int {
	return sourceEntryWidth + len(e.ID) + labelsSize(e.Labels)
}

func labelsSize(labels []Label) int {
	size := 0
	for i := range labels {
		size += len(labels[i].Key) + len(labels[i].Value)
	}
	return size
}

// fieldSize returns the bytes of a field: its text and its columns.
func fieldSize(f *Field) int {
	size := len(f.Name) + len(f.Display) + len(f.Unit) + labelsSize(f.Labels) + len(f.Valid) +
		timeWidth*len(f.Times) + numberWidth*len(f.Numbers) + intWidth*len(f.Ints) + len(f.Blob) +
		offsetWidth*len(f.Offsets) + len(f.Bits) + codeWidth*len(f.Codes) + refWidth*len(f.Refs)
	if f.Grid.Step > 0 {
		size += gridWidth
	}
	return size
}
