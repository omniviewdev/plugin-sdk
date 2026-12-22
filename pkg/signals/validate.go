package signals

import "unicode/utf8"

// Validate checks the frame against the contract, and returns the first rule that it breaks as an *Error, or nil for a
// frame that keeps every rule. A frame from another process is checked before anything else reads it, and a plugin
// that makes its frames with the builder is checked with it too, so that a provider's tests see what admission sees.
//
// The rules are checked in this order: the frame's meta, its caps, its fields and its values, its tables, and the rules
// of its kind. A frame of a status that is not ok has no fields and is checked up to its tables. Nothing about a
// frame's text is read except what travels as a protobuf string (the meta, the names, the labels and the tables) and
// the bodies of a logs frame. The other values of a string column are bytes, and none of them is scanned for UTF-8. A
// log body is read once, as its length is checked, and a frame is refused (RuleLogBody) for a body that is not UTF-8 or
// that holds what the log body rule refuses: whoever made the frame, a body that the SDK's builders and cleaners made
// is accepted, because they are the same function (LogBodyChange).
//
// A query frame, which has no Seq, is self-contained: its tables hold every entry that its rows name, and tables is not
// read. A stream frame has a Seq and holds only the entries that are new to its session, so tables answers for the
// others, and a stream frame that is checked without them is refused. A frame that is checked allocates nothing when
// it is a series and its subject is connection-wide, whatever its length. An entry of the subject table that names a
// resource costs one computation of its address key, which allocates, and so does each entry of a numeric or events
// frame. The check of a frame's events and of a numeric frame's subjects adds one set that it sizes at the start.
func (f Frame) Validate(tables Tables) error {
	v := validator{f: f, stream: f.Meta.Seq != nil}
	var session known
	if v.stream {
		session.tables = tables
	}
	if err := v.checkMeta(session); err != nil {
		return err
	}
	if err := v.checkCaps(); err != nil {
		return err
	}
	if err := v.checkFields(session); err != nil {
		return err
	}
	if err := v.checkTables(session); err != nil {
		return err
	}
	if err := v.checkKind(); err != nil {
		return err
	}
	return nil
}

// validator holds what the checks of one frame share.
type validator struct {
	// f is the frame, which is held by value: the check reads the frame's slices, which the caller holds, and an address
	// of a copy that is kept in a struct that every check receives would make the compiler move the copy to the heap.
	f      Frame
	schema schema
	// stream is true for a frame that has a Seq.
	stream bool
	// subjects and sources are the numbers that the frame's own tables hold.
	subjects entryRange
	sources  entryRange
}

// entryRange is the numbers that the entries of a table hold: count numbers from first on.
type entryRange struct {
	first uint32
	count uint32
}

// has reports whether n is in the range. The subtraction wraps for an n below first, to a number past any count.
func (r entryRange) has(n uint32) bool { return n-r.first < r.count }

// known is what the session of a stream frame holds, and it holds nothing for a query frame. It is kept apart from the
// validator because the compiler must treat what an interface method may do with its receiver as an escape, and the
// validator holds the frame: kept together, the frame would be moved to the heap for each check.
type known struct{ tables Tables }

func (k known) subject(n uint32) bool { return k.tables != nil && k.tables.HasSubject(n) }
func (k known) source(n uint32) bool  { return k.tables != nil && k.tables.HasSource(n) }

// hasSubject reports whether a row may name the subject n: the frame holds it or, for a stream frame, its session does.
func (v *validator) hasSubject(session known, n uint32) bool {
	return v.subjects.has(n) || session.subject(n)
}

// hasSource reports whether a row may name the log source n.
func (v *validator) hasSource(session known, n uint32) bool {
	return v.sources.has(n) || session.source(n)
}

// role returns the role of field i in the kind's schema, and the empty text where the kind has no such field.
func (v *validator) role(i int) string {
	if i < v.schema.n {
		return v.schema.fields[i].role
	}
	return ""
}

// checkMeta checks what a frame says about itself.
func (v *validator) checkMeta(session known) *Error {
	m := &v.f.Meta
	if m.Version != CurrentVersion() {
		return refuseFrame(RuleVersion, "the type version of the frame is not one that this reader reads")
	}
	s, ok := schemaOf(m.Kind)
	if !ok {
		return refuseFrame(RuleKind, "the kind of the frame is not a kind of frame")
	}
	v.schema = s
	if m.Status.Code() == 0 {
		return refuseFrame(RuleStatus, "the status of the frame is not a status")
	}
	if v.stream && session.tables == nil {
		return refuseFrame(RuleStream, "a stream frame is checked without the tables of its session")
	}
	if err := v.checkMessage(); err != nil {
		return err
	}
	if err := v.checkScope(); err != nil {
		return err
	}
	if err := v.checkSource(); err != nil {
		return err
	}
	if err := v.checkWindow(); err != nil {
		return err
	}
	return v.checkTruncation()
}

func (v *validator) checkMessage() *Error {
	m := &v.f.Meta
	if m.Message == "" {
		return nil
	}
	if m.Status == StatusOK {
		return refuseFrame(RuleMessage, "a frame whose status is ok has a message")
	}
	return refuseProviderText(RuleMessage, "", "the message", m.Message, MaxMessageBytes)
}

func (v *validator) checkScope() *Error {
	scope := v.f.Meta.IdentityScope
	switch {
	case scope == "":
		return nil
	case !v.schema.scoped:
		return refuseFrame(RuleIdentityScope, "a frame that is not a series frame or a numeric frame has an identity scope")
	case scope.Code() == 0:
		return refuseFrame(RuleIdentityScope, "the identity scope of the frame is not an identity scope")
	}
	return nil
}

func (v *validator) checkSource() *Error { return checkSourceTexts(&v.f.Meta.Source) }

// checkSourceTexts checks the texts of a source, whether a frame's or a descriptor's: they are bounded and UTF-8, and a
// native source has no datasource.
func checkSourceTexts(s *Source) *Error {
	for _, text := range [...]string{s.PluginID, s.ConnectionID, s.ProviderID, s.DatasourceUID, s.DatasourceKind} {
		if err := refuseProviderText(RuleSource, "", "a text of the source", text, MaxIDBytes); err != nil {
			return err
		}
	}
	if s.Native && (s.DatasourceUID != "" || s.DatasourceKind != "") {
		return refuseFrame(RuleSource, "a native source has a datasource")
	}
	return nil
}

// checkWindow checks the window and the observed time, which only a series frame has.
func (v *validator) checkWindow() *Error {
	m := &v.f.Meta
	if !v.schema.series {
		if m.Window != nil {
			return refuseFrame(RuleWindow, "a frame that is not a series frame has a window")
		}
		if m.ObservedAt != nil {
			return refuseFrame(RuleObservedAt, "a frame that is not a series frame has an observed time")
		}
		return nil
	}
	if w := m.Window; w != nil {
		if err := checkWindowBounds(w); err != nil {
			return err
		}
	}
	if m.ObservedAt != nil && !safeInt(*m.ObservedAt) {
		return refuseFrame(RuleObservedAt, "the observed time is beyond the range that a window holds")
	}
	return nil
}

// checkWindowBounds checks a range: its bounds are within the range that a window holds, and go forward with a step
// that is not negative.
func checkWindowBounds(w *Window) *Error {
	if !safeInt(w.From) || !safeInt(w.To) || !safeInt(w.Step) {
		return refuseFrame(RuleWindow, "the window is beyond the range that a window holds")
	}
	if w.Step < 0 || w.From > w.To {
		return refuseFrame(RuleWindow, "the window is not a range that goes forward with a step that is not negative")
	}
	return nil
}

func (v *validator) checkTruncation() *Error {
	t := &v.f.Meta.Truncated
	if t.Truncated != (len(t.Causes) > 0) {
		return refuseFrame(RuleTruncated, "a frame is truncated and has no causes, or has causes and is not truncated")
	}
	last := 0
	for _, cause := range t.Causes {
		code := cause.Code()
		if code == 0 {
			return refuseFrame(RuleTruncated, "a cause of the truncation is not a cause")
		}
		if code <= last {
			return refuseFrame(RuleTruncated, "the causes of the truncation are not in code order, each once")
		}
		last = code
	}
	return nil
}

// checkCaps checks the numbers that bound a frame before any of its columns is read.
func (v *validator) checkCaps() *Error {
	f := &v.f
	if f.Rows < 0 || f.Rows > MaxRows || f.Rows > v.schema.maxRows {
		return refuseFrame(RuleRows, "the frame has more rows than its kind allows")
	}
	if len(f.Meta.Subjects) > MaxTableEntries || len(f.Meta.Sources) > MaxTableEntries {
		return refuseFrame(RuleTableSize, "a table of the frame has more entries than the cap allows")
	}
	if frameSize(f) > MaxResponseBytes {
		return refuseFrame(RuleSize, "the frame holds more bytes than the cap allows")
	}
	return nil
}

// safeInt reports whether x is within the range of integers that a JavaScript number holds exactly.
func safeInt(x int64) bool { return x <= MaxSafeInt && x >= -MaxSafeInt }

// refuseText returns an Error when the text is longer than limit or is not UTF-8. What names the text in the sentence.
// The length is checked first, so that a text that is far too long is not scanned. It is the check of a text of the
// host's, or of data; a text that a provider returns is held to refuseProviderText.
func refuseText(rule Rule, field, what, text string, limit int) *Error {
	if len(text) > limit {
		return refuse(rule, field, NoRow, what+" is longer than its cap")
	}
	if !utf8.ValidString(text) {
		return refuse(rule, field, NoRow, what+" is not valid UTF-8")
	}
	return nil
}
