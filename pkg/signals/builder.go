package signals

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// A builder is the provider's way to make a frame, and the only way that the SDK's own providers make one. There is a
// builder for each kind: NewGridSeries and NewSeries, NewNumeric, NewLogs and NewEvents. A builder trims and repairs
// what the plan lets admission trim and repair, and says so in the frame's Truncated, and it refuses what it cannot
// represent. It leaves to Validate every rule that it has no reason to know about: that a subject number exists,
// that no two numeric rows name one subject and that no two events share an id.
//
//   - Invalid UTF-8 in a label, a name, a message, the text of a source and the text of a log source becomes U+FFFD,
//     each byte that is not part of a character becoming one, and adds the cause CauseUTF8. A log body and the other
//     values of a string column keep their bytes: the window's encoder replaces what is not UTF-8.
//   - A string value over its cap, and a message or a display name over its cap, is cut at a character and ends
//     with the marker "…", the whole at most the cap, and adds CauseBytes.
//   - A row beyond the cap on rows, and a row that would take the frame beyond MaxResponseBytes, is not added, and
//     adds CauseRows or CauseBytes.
//   - NaN and infinity are refused with an Error, and so is a time or an int beyond MaxSafeInt. The caller says Gap on
//     purpose when a value is missing, and a repair of a number would be a lie.
//
// The first refusal is remembered and the builder goes on, so appending needs no check of its own: Frame returns the
// refusal. A builder keeps the slices, the labels and the subjects that it is given, so the caller must not change
// what they hold after the call. Frame hands the columns over without a copy, and the builder cannot be used after it.

// ErrBuilderUsed is what a builder says to a call that comes after its Frame.
var ErrBuilderUsed = errors.New("signals: the builder was used after its Frame")

// Stream makes a frame a stream frame: the frame of a session that holds only the table entries that are new to it.
type Stream struct {
	// Seq is the sequence number of the frame in its session.
	Seq uint64
	// FirstSubject is the number that the first subject added to the frame gets, which is the session's counter. The
	// later ones follow it one by one.
	FirstSubject uint32
	// FirstSource is the number that the first log source added to the frame gets, in the same way.
	FirstSource uint32
}

// ellipsis is the marker that ends a text that was cut.
const ellipsis = "…"

// decimal is the base that the lengths of the texts of a subject's identity are written in.
const decimal = 10

// base is what the builders of every kind share.
type base struct {
	meta   Meta
	schema schema
	// rows is the number of rows added, and limit the most that may be. Frame sets the limit to zero, so that a call
	// after it adds nothing.
	rows  int
	limit int
	// size is the bytes of the frame so far, counted so that it is never less than what Size says, and rowWidth is the
	// bytes that a row takes without its text.
	size     int
	rowWidth int
	// cuts holds a bit for each cause that was met, by the cause's code.
	cuts uint8
	// err is the first refusal.
	err  *Error
	done bool

	subjects     []SubjectEntry
	sources      []SourceEntry
	nextSubject  uint32
	nextSource   uint32
	subjectIndex map[string]uint32
}

// init sets a builder up for a kind, with the stream that it belongs to if it has one.
func (b *base) init(kind Kind, source Source, stream *Stream) {
	s, _ := schemaOf(kind)
	b.schema, b.limit = s, s.maxRows
	b.meta = Meta{Kind: kind, Version: CurrentVersion(), Status: StatusOK}
	for i := range s.n {
		b.rowWidth += specWidth(&s.fields[i])
		if !s.fields[i].signal {
			b.size += len(s.fields[i].role)
		}
	}
	if stream != nil {
		seq := stream.Seq
		b.meta.Seq = &seq
		b.nextSubject, b.nextSource = stream.FirstSubject, stream.FirstSource
	}
	b.meta.Source = b.source(source)
	b.size += metaSize(&b.meta)
}

// specWidth is the bytes that a row of a field takes without its text. A bit that a byte holds counts as the byte.
func specWidth(spec *fieldSpec) int {
	width := 0
	switch spec.typ {
	case TypeTime:
		width = timeWidth
	case TypeNumber:
		width = numberWidth
	case TypeInt:
		width = intWidth
	case TypeString:
		width = offsetWidth
	case TypeBool:
		width = flagWidth
	case TypeEnum:
		width = codeWidth
	case TypeSubject, TypeSource:
		width = refWidth
	}
	if spec.null {
		width += flagWidth
	}
	return width
}

// fail remembers the first refusal.
func (b *base) fail(rule Rule, field string, row int, detail string) {
	if b.err == nil {
		b.err = refuse(rule, field, row, detail)
	}
}

// cut remembers that a cause was met.
func (b *base) cut(cause Cause) { b.cuts |= 1 << (cause.Code() - 1) }

// admit reserves a row that carries extra bytes of text, or says that there is no room for it and why: the cap on
// rows or the cap on bytes.
func (b *base) admit(extra int) bool {
	if b.rows >= b.limit {
		b.cut(CauseRows)
		return false
	}
	if b.size+b.rowWidth+extra > MaxResponseBytes {
		b.cut(CauseBytes)
		return false
	}
	b.size += b.rowWidth + extra
	b.rows++
	return true
}

// presize returns the number of rows to make room for, given the number that the caller expects: at most the cap.
func (b *base) presize(rows int) int { return min(max(rows, 0), b.limit) }

// scope refuses an identity scope that is not one.
func (b *base) scope(s IdentityScope) IdentityScope {
	if s != "" && s.Code() == 0 {
		b.fail(RuleIdentityScope, "", NoRow, "the identity scope of the frame is not an identity scope")
	}
	return s
}

// source cleans the text of a source, and refuses text that is too long.
func (b *base) source(s Source) Source {
	for _, text := range []*string{&s.PluginID, &s.ConnectionID, &s.ProviderID, &s.DatasourceUID, &s.DatasourceKind} {
		*text = b.clean(*text)
		if len(*text) > MaxIDBytes {
			b.fail(RuleSource, "", NoRow, "a text of the source is longer than its cap")
		}
	}
	if s.Native && (s.DatasourceUID != "" || s.DatasourceKind != "") {
		b.fail(RuleSource, "", NoRow, "a native source has a datasource")
	}
	return s
}

// clean returns text that is UTF-8, with the bytes that are not replaced, and remembers the cause when there were any.
func (b *base) clean(s string) string {
	out, changed := cleaned(s)
	if changed {
		b.cut(CauseUTF8)
	}
	return out
}

// cleaned returns s as UTF-8, with the bytes that are not replaced, and whether it had to change.
func cleaned(s string) (string, bool) {
	if utf8.ValidString(s) {
		return s, false
	}
	return replaceInvalid(s), true
}

// replaceInvalid returns s with every byte that does not belong to a valid sequence replaced by U+FFFD, as a range over
// the string sees them.
func replaceInvalid(s string) string {
	var out strings.Builder
	out.Grow(len(s) + utf8.UTFMax)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			out.WriteRune(utf8.RuneError)
		} else {
			out.WriteString(s[i : i+size])
		}
		i += size
	}
	return out.String()
}

// cleanText cleans a text of a message or a display name and cuts it, with the marker, when it is over its cap.
func (b *base) cleanText(s string, limit int) string {
	s = b.clean(s)
	if len(s) <= limit {
		return s
	}
	b.cut(CauseBytes)
	return s[:cutAt(s, limit-len(ellipsis))] + ellipsis
}

// cutAt returns where to cut s so that at most limit bytes are kept and no character is cut in two: limit, or before
// the character that limit falls in.
func cutAt[S ~string | ~[]byte](s S, limit int) int {
	if len(s) <= limit {
		return len(s)
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return limit
}

// fieldHead is what a value field says about itself, as a builder keeps it.
type fieldHead struct {
	name    string
	display string
	unit    unit.ID
	labels  []Label
}

// describe checks and cleans the name, the display name, the unit and the labels of a value field. The name is the id
// of the signal. A unit that is not named is unit.None.
func (b *base) describe(name, display string, id unit.ID, labels []Label) fieldHead {
	h := fieldHead{name: b.clean(name), display: b.cleanText(display, MaxDisplayBytes), unit: id, labels: labels}
	switch {
	case h.name == "":
		b.fail(RuleFieldName, roleValue, NoRow, "the signal has no name")
	case len(h.name) > MaxNameBytes:
		b.fail(RuleFieldName, roleValue, NoRow, "the name of the signal is longer than its cap")
	}
	if h.unit == "" {
		h.unit = unit.None
	}
	if !unit.Valid(h.unit) {
		b.fail(RuleUnit, roleValue, NoRow, "the unit of the field is not in the registry of units")
	}
	h.labels = b.cleanLabels(labels)
	if problem := labelsProblem(h.labels, MaxLabelKeyBytes, MaxLabelValueBytes); problem != "" {
		b.fail(RuleLabels, roleValue, NoRow, problem)
	}
	b.size += len(h.name) + len(h.display) + len(h.unit) + labelsSize(h.labels)
	return h
}

// cleanLabels returns the labels with their text cleaned, and remembers the cause when some was not UTF-8.
func (b *base) cleanLabels(labels []Label) []Label {
	out, changed := cleanedLabels(labels)
	if changed {
		b.cut(CauseUTF8)
	}
	return out
}

// cleanedLabels returns the labels with their text as UTF-8, and whether any had to change. It copies the labels only
// when one did.
func cleanedLabels(labels []Label) ([]Label, bool) {
	var out []Label
	for i := range labels {
		key, keyChanged := cleaned(labels[i].Key)
		value, valueChanged := cleaned(labels[i].Value)
		if !keyChanged && !valueChanged {
			continue
		}
		if out == nil {
			out = append(make([]Label, 0, len(labels)), labels...)
		}
		out[i] = Label{Key: key, Value: value}
	}
	if out == nil {
		return labels, false
	}
	return out, true
}

// finish makes the frame of what was added. It adds the tables, the truncation and the first refusal, and closes the
// builder.
func (b *base) finish(fields []Field) (Frame, error) {
	if b.done {
		return Frame{}, ErrBuilderUsed
	}
	b.done, b.limit = true, 0
	if b.err != nil {
		return Frame{}, b.err
	}
	b.meta.Subjects, b.meta.Sources = b.subjects, b.sources
	b.meta.Truncated = Cut(b.causes()...)
	for i := range fields {
		fields[i].normalize()
	}
	return Frame{Meta: b.meta, Rows: b.rows, Fields: fields}, nil
}

// normalize makes every column of the field that holds nothing nil, so that two frames that hold the same data are
// equal whatever way each was made. The offsets of a string column always hold the one that starts its first value.
func (f *Field) normalize() {
	f.Labels = nilIfEmpty(f.Labels)
	f.Valid = nilIfEmpty(f.Valid)
	f.Times = nilIfEmpty(f.Times)
	f.Numbers = nilIfEmpty(f.Numbers)
	f.Ints = nilIfEmpty(f.Ints)
	f.Blob = nilIfEmpty(f.Blob)
	f.Bits = nilIfEmpty(f.Bits)
	f.Codes = nilIfEmpty(f.Codes)
	f.Refs = nilIfEmpty(f.Refs)
}

func nilIfEmpty[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return s
}

// causes returns the causes that were met, in code order.
func (b *base) causes() []Cause {
	if b.cuts == 0 {
		return nil
	}
	var met []Cause
	for _, cause := range Causes() {
		if b.cuts&(1<<(cause.Code()-1)) != 0 {
			met = append(met, cause)
		}
	}
	return met
}

// AddSubject adds a subject to the frame's table and returns its number, which a row of a subject field holds. A
// subject that was added before has the number that it had. The entry gets the address key of the subject's address,
// and none for a connection-wide subject. The subject is refused, and nothing is added, when Validate would refuse it:
// a plugin id that is empty, a subject that resourcev2.ValidateSubject refuses, and that includes text that is not
// UTF-8, because a subject's text is its identity and is never repaired. The refusal is an *Error that the caller
// handles, and it is not a refusal of the frame.
func (b *base) AddSubject(pluginID string, subject resourcev2.Subject) (uint32, error) {
	if b.done {
		return 0, ErrBuilderUsed
	}
	entry := SubjectEntry{PluginID: pluginID, Subject: subject}
	if err := checkSubjectText(&entry); err != nil {
		return 0, err
	}
	key, err := entryKey(&entry)
	if err != nil {
		return 0, err
	}
	entry.AddressKey = key
	identity := subjectIdentity(&entry)
	if n, again := b.subjectIndex[identity]; again {
		return n, nil
	}
	if len(b.subjects) >= MaxTableEntries {
		return 0, refuseFrame(RuleTableSize, "the subject table has as many entries as the cap allows")
	}
	if b.size+subjectEntrySize(&entry) > MaxResponseBytes {
		b.cut(CauseBytes)
		return 0, refuseFrame(RuleSize, "the subject would take the frame past the cap on its bytes")
	}
	entry.N = b.nextSubject
	b.nextSubject++
	if b.subjectIndex == nil {
		b.subjectIndex = make(map[string]uint32)
	}
	b.subjectIndex[identity] = entry.N
	b.size += subjectEntrySize(&entry)
	b.subjects = append(b.subjects, entry)
	return entry.N, nil
}

// subjectIdentity returns text that two entries share exactly when they name one subject of one plugin by one route
// and part. Every text of it is led by its length, so that no two subjects write alike.
func subjectIdentity(e *SubjectEntry) string {
	var scratch [128]byte
	id := appendPart(scratch[:0], e.PluginID)
	id = appendPart(id, e.Subject.Route.Connection)
	id = appendPart(id, e.AddressKey)
	if ref := e.Subject.Reference; ref != nil && ref.Incarnation != nil {
		id = append(id, 1)
		id = appendPart(id, *ref.Incarnation)
	} else {
		id = append(id, 0)
	}
	if part := e.Subject.Part; part != nil {
		id = append(id, 1)
		id = appendPart(id, part.Kind)
		id = appendPart(id, part.Name)
	} else {
		id = append(id, 0)
	}
	return string(id)
}

// appendPart appends a text led by its length and a colon.
func appendPart(dst []byte, text string) []byte {
	dst = strconv.AppendInt(dst, int64(len(text)), decimal)
	dst = append(dst, ':')
	return append(dst, text...)
}

// NoData returns the frame of a read that holds no data: the kind and the status and no fields and no rows. The status
// says why there is none, and it is not StatusOK, which a frame with data has. The message is plain words that say
// more, and is repaired and cut as a builder does, with the cause in the frame's Truncated. A provider error is a
// status, and never a frame of zeros.
func NoData(kind Kind, status Status, message string) Frame {
	var b base
	b.meta = Meta{Kind: kind, Version: CurrentVersion(), Status: status}
	b.meta.Message = b.cleanText(message, MaxMessageBytes)
	b.meta.Truncated = Cut(b.causes()...)
	return Frame{Meta: b.meta}
}
