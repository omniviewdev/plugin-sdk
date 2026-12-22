package signals

import (
	"encoding/binary"
	"math"
)

// Raw admission. A message that crosses the signals wire is checked against the caps of this package on its bytes,
// before a generated decoder allocates for any list, text or message in it. The decoder of a protobuf runtime
// allocates for each element that it reads, so a message of a few megabytes that is made of empty elements costs it
// hundreds of megabytes, and only a reader of the raw bytes can refuse that before it happens. AdmitWire is that
// reader. It walks the bytes once, allocates nothing, and keeps to the tables of wire_tables.go, which say for each
// message the fields that it has, the type of each, and the cap of each list, text and nested message.
//
// What it holds to, on top of the caps of the tables:
//
//   - A message is at most MaxWireMessageBytes, checked first. Its texts and the elements of its lists take a decoder
//     at most maxWireDecodedBytes: each element has the width of its Go type and not the bytes that it took on the
//     wire. Its messages take a decoder and a conversion at most maxWireStructBytes, each message and each slot of a
//     list at the cost of its table, whatever it holds, so that a flood of messages that are empty is not free.
//   - A varint fits the type that its field is read into: 2^32+1 is refused for an enum and a uint32, and is not
//     read as 1.
//   - A field of a known number has the wire type that the table says, and a list of numbers is read as packed or not.
//   - A singular field is sent at most once, and a oneof holds at most one member. A decoder would merge a message that
//     comes twice, and the lists inside it would be counted twice over by nothing, so a second occurrence is refused.
//   - Texts that the caps of a selection, a catalog and the recipes of a query count together are added up as they are
//     read (the budgets of the tables), because the caps of the parts alone would let them hold tens of megabytes.
//   - What the host sends is strict: a field that is not in the table is refused, so that a host sets a new field only
//     for a plugin that has announced it. What a plugin sends is lenient: a field that is not in the table is skipped,
//     because a plugin may add one at any time.
//
// Admission checks the shape and the sizes and never the meaning: Validate and the decoders of the conversions check
// that. A refusal is an *Error of the rule RuleWire, and it names the message and never holds a byte of what was read.

// The types of a value on the wire, which the low bits of a tag hold, and the widths of the fixed ones.
const (
	typeVarint  = 0
	typeFixed64 = 1
	typeBytes   = 2
	typeFixed32 = 5

	fixed64Width = 8
	fixed32Width = 4

	tagTypeBits = 3
	tagTypeMask = 1<<tagTypeBits - 1
)

// maxFieldNumber is the largest field number of a protobuf message.
const maxFieldNumber = 1<<29 - 1

// maxMessageFields is the most fields that a message of the tables has: admission counts the elements of each in a
// fixed array.
const maxMessageFields = 16

// wireKind is what a field of the tables holds.
type wireKind uint8

const (
	// wireVarint is a number, an enum or a bool.
	wireVarint wireKind = iota
	// wireFixed64 is a double.
	wireFixed64
	// wireText is a string or bytes.
	wireText
	// wireNested is a message.
	wireNested
)

// wireFit is the Go type that a varint is read into, which narrows it: a value that does not fit is refused, and not
// read as the number that is left.
type wireFit uint8

const (
	// fitAny is a 64-bit number, a bool, which every varint fits.
	fitAny wireFit = iota
	// fitUint32 is a uint32.
	fitUint32
	// fitInt32 is an int32 and an enum, which a negative value fills to 64 bits on the wire.
	fitInt32
)

// wireField is one field of a message of the wire.
type wireField struct {
	num  int
	name string
	kind wireKind
	// fit is what a varint must fit.
	fit wireFit
	// optional is a field that has presence, which the struct of its message holds as a pointer.
	presence bool
	// boolean is a bool.
	boolean bool
	// repeated is a list, of which max is the most elements. A list of numbers may be packed or not.
	repeated bool
	max      int
	// limit is the most bytes of a text, or of a message that is nested, in one element. Zero says that the message is
	// bounded only by the one that holds it.
	limit int
	msg   *wireMessage
	// group is not zero for a member of the oneof of the message, which is the only one that a message has.
	group int
	// pool is not zero for a list whose elements are counted together with those of the other lists of the pool, which
	// have the same max.
	pool int
	// budget is not zero for a message whose texts are added up, in bytes, wherever it is nested.
	budget int
	// each says that the budget of a list is that of each of its elements.
	each bool
}

// wireMessage is the table of one message.
type wireMessage struct {
	// name is the full name of the message in the schema.
	name   string
	fields []wireField
	// cost is the bytes that a decoder allocates for the message itself, which is a lower bound of its generated type.
	cost int
}

// wireRoot is a message that is read on its own, and how: strictly or leniently, and with a budget for the bytes of
// every text in it, as a catalog has.
type wireRoot struct {
	msg    *wireMessage
	strict bool
	budget int
}

func (m *wireMessage) field(num int) (int, *wireField) {
	for i := range m.fields {
		if m.fields[i].num == num {
			return i, &m.fields[i]
		}
	}
	return 0, nil
}

// AdmitWire checks the bytes of a message of the signals wire against the caps of this package, before any decoder
// reads them. The message is named by the full name of its schema, which is one of the messages that are read on their
// own: DescribeRequest, QueryRequest and OpenInput, which a host sends and are read strictly, and Catalog,
// QueryResponse, OpenOutput and Frame, which a plugin sends and are read leniently. A message that is not one of them
// is refused.
// A message that is admitted is decoded by the runtime and then read by the From functions of this package, which check
// the counts again, and then validated. AdmitWire allocates nothing for a message that it admits, and one *Error for a
// message that it refuses, with the rule RuleWire.
func AdmitWire(name string, data []byte) error {
	root, known := wireRoots[name]
	if !known {
		return refuseWire("", NoRow, "the message is not one that the signals wire reads on its own")
	}
	if err := admitRaw(data, root); err != nil {
		return err
	}
	return nil
}

func admitRaw(data []byte, root wireRoot) *Error {
	if len(data) > MaxWireMessageBytes {
		return refuseWire(root.msg.name, NoRow, "the message is longer than the wire allows")
	}
	s := wireScan{strict: root.strict, maxStructs: maxWireStructBytes}
	if root.budget > 0 {
		s.budgets[0] = wireBudget{max: root.budget}
		s.active = 1
	}
	return s.message(data, root.msg)
}

// wireBudget is the bytes of text that the messages under one field have used of its budget. The message that holds the
// field keeps the count between the occurrences of the field, so that the elements of a list that has a budget share
// it, and the count is handed to the budget while the element is read and back after.
type wireBudget struct {
	used, max int
}

// wireScan is what one admission keeps: the budgets that run across the whole message.
type wireScan struct {
	strict  bool
	decoded int
	structs int
	// maxStructs is the budget of structs, which a test that reads one message alone may widen.
	maxStructs int
	// budgets are the open budgets: the root's, and the one of the field that is being read.
	budgets [2]wireBudget
	active  int
}

// seenFields is what a message remembers of the fields that it has read: which singular ones, and how many elements
// each list and each pool holds, and how many bytes of text each field with a budget has used.
type seenFields struct {
	singular uint64
	oneof    bool
	pool     int
	counts   [maxMessageFields]int
	spent    [maxMessageFields]int
}

func (s *wireScan) message(data []byte, m *wireMessage) *Error {
	if err := s.allocate(m, m.cost); err != nil {
		return err
	}
	var seen seenFields
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 || tag>>tagTypeBits == 0 || tag>>tagTypeBits > maxFieldNumber {
			return refuseWire(m.name, NoRow, "a field of the message is malformed")
		}
		wire := tag & tagTypeMask
		value, rest, ok := consumeValue(wire, data[n:])
		if !ok {
			return refuseWire(m.name, NoRow, "a field of the message is malformed or is longer than the message")
		}
		data = rest
		i, f := m.field(int(tag >> tagTypeBits))
		if f == nil {
			if s.strict {
				return refuseWire(m.name, NoRow, "the message has a field that this version does not know")
			}
			continue
		}
		if err := s.field(m, i, wire, value, &seen); err != nil {
			return err
		}
	}
	return nil
}

// consumeValue returns the value that follows a tag of the wire type, without its length, and what comes after it. It
// reports false for a value that is cut short, a varint that does not end in ten bytes, and a wire type that no field
// of the tables has: the groups.
func consumeValue(wire uint64, data []byte) ([]byte, []byte, bool) {
	switch wire {
	case typeVarint:
		_, n := binary.Uvarint(data)
		if n <= 0 {
			return nil, nil, false
		}
		return data[:n], data[n:], true
	case typeFixed64:
		return consumeFixed(data, fixed64Width)
	case typeFixed32:
		return consumeFixed(data, fixed32Width)
	case typeBytes:
		length, n := binary.Uvarint(data)
		//nolint:gosec // A length is checked against what is left, which is never negative, before it is used.
		if n <= 0 || length > uint64(len(data)-n) {
			return nil, nil, false
		}
		end := n + int(length) //nolint:gosec // It is at most the bytes that are left.
		return data[n:end], data[end:], true
	default:
		return nil, nil, false
	}
}

func consumeFixed(data []byte, width int) ([]byte, []byte, bool) {
	if len(data) < width {
		return nil, nil, false
	}
	return data[:width], data[width:], true
}

// wireType returns the wire type that a field of the kind has, which a list of numbers may also have as a packed list
// of bytes.
func (k wireKind) wireType() uint64 {
	if k == wireVarint {
		return typeVarint
	}
	if k == wireFixed64 {
		return typeFixed64
	}
	return typeBytes
}

func (k wireKind) isNumber() bool { return k == wireVarint || k == wireFixed64 }

// field reads one occurrence of field i of the message: it holds the field to its type and to its one occurrence if
// it is singular, counts what it adds to its list, and reads the text or the message that it holds.
func (s *wireScan) field(m *wireMessage, i int, wire uint64, value []byte, seen *seenFields) *Error {
	f := &m.fields[i]
	packed := f.repeated && wire == typeBytes && f.kind.isNumber()
	if wire != f.kind.wireType() && !packed {
		return refuseWire(m.name, NoRow, "a field of the message has the type of another field")
	}
	if !f.repeated {
		bit := uint64(1) << f.num
		if seen.singular&bit != 0 {
			return refuseWire(m.name, NoRow, "a field of the message that is sent once is sent twice")
		}
		seen.singular |= bit
		if f.group != 0 {
			if seen.oneof {
				return refuseWire(m.name, NoRow, "a oneof of the message holds more than one member")
			}
			seen.oneof = true
		}
	}
	added, problem := elementsIn(f, packed, value)
	if problem != "" {
		return refuseWire(m.name, NoRow, problem)
	}
	if f.limit > 0 && !f.kind.isNumber() && len(value) > f.limit {
		return refuseWire(m.name, NoRow, "a text or a message of the message is longer than its cap")
	}
	if f.repeated {
		if err := s.countList(m, f, added, seen, i); err != nil {
			return err
		}
	}
	switch f.kind {
	case wireText:
		return s.charge(m, len(value))
	case wireNested:
		spent := &seen.spent[i]
		if f.each {
			spent = new(int)
		}
		return s.nested(value, f, spent)
	case wireVarint, wireFixed64:
		return nil
	default:
		return nil
	}
}

// negativeInt32Floor is the smallest value of the 64 bits that a negative int32 fills on the wire.
const negativeInt32Floor = math.MaxUint64 - math.MaxInt32

// fits reports whether a varint fits the type that it is read into.
func (t wireFit) fits(v uint64) bool {
	switch t {
	case fitUint32:
		return v <= math.MaxUint32
	case fitInt32:
		return v <= math.MaxInt32 || v >= negativeInt32Floor
	case fitAny:
		return true
	default:
		return true
	}
}

// elementsIn returns how many elements one occurrence of a field adds to its list, and what is wrong with it: a
// packed list that is cut, or a varint that does not fit the type that it is read into, which a decoder would narrow
// to another number. The problem is empty when there is none.
func elementsIn(f *wireField, packed bool, value []byte) (int, string) {
	if f.kind == wireFixed64 {
		if !packed {
			return 1, ""
		}
		if len(value)%fixed64Width != 0 {
			return 0, "a packed list of the message is malformed"
		}
		return len(value) / fixed64Width, ""
	}
	if f.kind != wireVarint || (!packed && f.fit == fitAny) {
		return 1, ""
	}
	count := 0
	for len(value) > 0 {
		v, n := binary.Uvarint(value)
		if n <= 0 {
			return 0, "a packed list of the message is malformed"
		}
		if !f.fit.fits(v) {
			return 0, "a number of the message does not fit the type of its field"
		}
		value = value[n:]
		count++
	}
	return count, ""
}

// width is the bytes that a decoder allocates for one element of a list of numbers: the width of its Go type.
func (f *wireField) width() int {
	if f.kind == wireFixed64 || f.fit == fitAny {
		return fixed64Width
	}
	return fixed32Width
}

func (s *wireScan) countList(m *wireMessage, f *wireField, added int, seen *seenFields, i int) *Error {
	seen.counts[i] += added
	if seen.counts[i] > f.max {
		return refuseWire(m.name, NoRow, "a list of the message holds more elements than its cap allows")
	}
	if f.pool != 0 {
		seen.pool += added
		if seen.pool > f.max {
			return refuseWire(m.name, NoRow, "the lists of the message that share a cap hold more elements than it allows")
		}
	}
	if f.kind.isNumber() {
		return s.decode(m, added*f.width())
	}
	return nil
}

// decode adds the bytes that a decoder allocates for what it has read, and refuses the message that takes it past what
// the wire allows. It is what keeps a packed list of one-byte numbers from costing eight bytes an element unseen.
func (s *wireScan) decode(m *wireMessage, size int) *Error {
	s.decoded += size
	if s.decoded > maxWireDecodedBytes {
		return refuseWire(m.name, NoRow, "the message would take a decoder more bytes than the wire allows")
	}
	return nil
}

// charge adds the bytes of a text to the bytes that a decoder allocates and to every budget that is open.
func (s *wireScan) charge(m *wireMessage, size int) *Error {
	if err := s.decode(m, size); err != nil {
		return err
	}
	for i := range s.active {
		b := &s.budgets[i]
		b.used += size
		if b.used > b.max {
			return refuseWire(m.name, NoRow, "the texts of the message hold more bytes than their cap allows")
		}
	}
	return nil
}

// allocate adds what a decoder and a conversion allocate for a message, or for the slot that a list gives it, and
// refuses the message that takes the total past maxWireStructBytes. It is charged before the message is read, so that
// a flood of the smallest messages costs what it would cost and no more: the count of the bytes is the bound, and not
// the count of the messages.
func (s *wireScan) allocate(m *wireMessage, size int) *Error {
	s.structs += size
	if s.structs > s.maxStructs {
		return refuseWire(m.name, NoRow,
			"the messages would take a decoder and a conversion more memory than the wire allows")
	}
	return nil
}

func (s *wireScan) nested(value []byte, f *wireField, spent *int) *Error {
	if f.repeated {
		if err := s.allocate(f.msg, f.msg.slot()); err != nil {
			return err
		}
	}
	if f.budget == 0 {
		return s.message(value, f.msg)
	}
	s.budgets[s.active] = wireBudget{used: *spent, max: f.budget}
	s.active++
	err := s.message(value, f.msg)
	s.active--
	*spent = s.budgets[s.active].used
	return err
}
