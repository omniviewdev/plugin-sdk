package action

import (
	"encoding/json"
	"errors"
	"unicode"
	"unicode/utf8"
)

// The bounds of a Preview. A plugin that has more to say says so in a warning and
// sends the first entries that fit; it never sends a longer value.
const (
	// MaxPreviewChanges is the most changes one preview lists.
	MaxPreviewChanges = 64
	// MaxPreviewWarnings is the most warnings one preview carries.
	MaxPreviewWarnings = 8
	// MaxPreviewBlockers is the most blockers one preview carries.
	MaxPreviewBlockers = 8
	// MaxPreviewPathBytes is the longest path of a change.
	MaxPreviewPathBytes = 256
	// MaxPreviewValueBytes is the longest JSON text of the value before or after a change.
	MaxPreviewValueBytes = 512
	// MaxPreviewTextBytes is the longest warning or blocker.
	MaxPreviewTextBytes = 256
	// MaxPreviewBytes is the most a preview takes in its compact JSON encoding.
	MaxPreviewBytes = 32 << 10
	// MaxRevisionBytes is the longest revision of a preview or of a request.
	MaxRevisionBytes = 256
)

// ChangeOp is what a Change does to the value at its path.
type ChangeOp string

const (
	// ChangeAdd gives a path a value it did not have. It has no value before.
	ChangeAdd ChangeOp = "add"
	// ChangeReplace gives a path another value.
	ChangeReplace ChangeOp = "replace"
	// ChangeRemove takes the value of a path away. It has no value after.
	ChangeRemove ChangeOp = "remove"
)

// Change is one difference a run would make in the object it acts on.
//
// Path is a JSON Pointer (RFC 6901) into that object: empty for the object itself,
// otherwise a path that starts with a slash. Before and After are the JSON text of
// the value the path holds before and after the change, one JSON value each. A
// plugin leaves a value out when it has none (an add has no Before, a remove has no
// After), when it does not fit the bound, and for data it must not show: the change
// then says where, and not what.
type Change struct {
	Path   string   `json:"path"`
	Op     ChangeOp `json:"op"`
	Before string   `json:"before,omitempty"`
	After  string   `json:"after,omitempty"`
}

// Preview is what a plugin answers to a dry run of an action: what the run would
// change, what the caller should know about it, and what would stop it. It is the
// answer to a request the plugin did not perform, so it describes the run and is
// not evidence of one.
//
// Changes lists the differences, in the order the plugin finds them. Warnings are
// one-line sentences about a run that can go ahead. Blockers are one-line sentences
// about a run that cannot succeed as asked; a caller does not offer to run an action
// whose preview has one. An empty preview says the run would change nothing, so a
// plugin whose backend can only say that the request would succeed states the change
// its action makes: a delete is a remove at the empty path.
//
// Revision, when a plugin states it, names the version of the object that the preview was made for. It is opaque to a
// host. A host that runs the action with it as ExpectedRevision asks for a run of that version only: the plugin writes
// nothing and answers CONFLICT when the object is no longer at it, and the check is atomic with the write.
//
// Every entry is a slice element of bounded size, so that a caller can cut a preview
// by whole entries. Paths, warnings and blockers are UTF-8 text without control
// characters. Validate holds a preview to the bounds above.
type Preview struct {
	Changes  []Change `json:"changes"`
	Warnings []string `json:"warnings"`
	Blockers []string `json:"blockers"`
	Revision string   `json:"revision,omitempty"`
}

// ValidRevision reports why text cannot be the revision of a preview or of a request: it is empty, longer than
// MaxRevisionBytes, or not UTF-8 text without control characters.
func ValidRevision(text string) error {
	if len(text) > MaxRevisionBytes {
		return limitError("revision byte budget")
	}
	if text == "" || !plainPreviewText(text) {
		return errors.New("revision must be nonempty UTF-8 text without control characters")
	}
	return nil
}

// previewFrame is the encoding of a preview with no entries. previewValueDepth is how
// deep the JSON text of a value may nest.
const (
	previewFrame      = len(`{"changes":[],"warnings":[],"blockers":[]}`)
	previewValueDepth = 16
)

// These bound the structure of an encoded preview before any member is read: a root
// object holds three lists, which hold changes, each an object of four members, and
// the texts of the warnings and blockers.
const (
	previewJSONDepth   = 4
	previewListNodes   = 3 // The lists of changes, warnings and blockers.
	previewChangeNodes = 5 // A change and its four members.
	previewJSONNodes   = 1 + previewListNodes + MaxPreviewChanges*previewChangeNodes +
		MaxPreviewWarnings + MaxPreviewBlockers + 1 // The revision.
)

// Validate admits a preview: its bounds, and the rules of each change, warning and
// blocker. ErrLimit distinguishes a bound from a malformed member.
func (p Preview) Validate() error {
	_, err := p.size()
	return err
}

// size validates p and reports the length of its compact encoding, counting as it
// reads, so that nothing is allocated for a preview that is refused.
func (p *Preview) size() (int, error) {
	if len(p.Changes) > MaxPreviewChanges {
		return 0, limitError("preview change count")
	}
	if len(p.Warnings) > MaxPreviewWarnings || len(p.Blockers) > MaxPreviewBlockers {
		return 0, limitError("preview warning or blocker count")
	}
	size := previewFrame
	if p.Revision != "" {
		if err := ValidRevision(p.Revision); err != nil {
			return 0, err
		}
		size += len(`,"revision":`) + quotedJSONSize(p.Revision)
	}
	for i := range p.Changes {
		n, err := p.Changes[i].size()
		if err != nil {
			return 0, err
		}
		size += n
		if i != 0 {
			size++ // Comma between changes.
		}
		if size > MaxPreviewBytes {
			return 0, limitError("preview byte budget")
		}
	}
	for _, texts := range [...][]string{p.Warnings, p.Blockers} {
		for i, text := range texts {
			if err := validPreviewText(text); err != nil {
				return 0, err
			}
			size += quotedJSONSize(text)
			if i != 0 {
				size++ // Comma between entries.
			}
		}
	}
	if size > MaxPreviewBytes {
		return 0, limitError("preview byte budget")
	}
	return size, nil
}

// size validates c and reports the length of its compact encoding.
func (c *Change) size() (int, error) {
	if err := c.validate(); err != nil {
		return 0, err
	}
	size := len(`{"path":`) + quotedJSONSize(c.Path) + len(`,"op":`) + quotedJSONSize(string(c.Op)) + len(`}`)
	if c.Before != "" {
		size += len(`,"before":`) + quotedJSONSize(c.Before)
	}
	if c.After != "" {
		size += len(`,"after":`) + quotedJSONSize(c.After)
	}
	return size, nil
}

func (c *Change) validate() error {
	if err := validPreviewPath(c.Path); err != nil {
		return err
	}
	switch c.Op {
	case ChangeAdd:
		if c.Before != "" {
			return errors.New("preview add has no value before")
		}
	case ChangeReplace:
	case ChangeRemove:
		if c.After != "" {
			return errors.New("preview remove has no value after")
		}
	default:
		return errors.New("unknown preview change operation")
	}
	for _, value := range [...]string{c.Before, c.After} {
		if value == "" {
			continue
		}
		if err := validPreviewValue(value); err != nil {
			return err
		}
	}
	return nil
}

// validPreviewPath admits a JSON Pointer: empty, or slash-led with ~ only as ~0 or ~1.
func validPreviewPath(path string) error {
	if len(path) > MaxPreviewPathBytes {
		return limitError("preview path byte budget")
	}
	if !plainPreviewText(path) {
		return errors.New("preview path must be UTF-8 text without control characters")
	}
	if path == "" {
		return nil
	}
	if path[0] != '/' {
		return errors.New("preview path must be a JSON Pointer")
	}
	for i := range len(path) {
		if path[i] == '~' && (i+1 == len(path) || path[i+1] != '0' && path[i+1] != '1') {
			return errors.New("preview path must be a JSON Pointer")
		}
	}
	return nil
}

// validPreviewText admits a warning or a blocker: one nonempty line of plain text.
func validPreviewText(text string) error {
	if len(text) > MaxPreviewTextBytes {
		return limitError("preview text byte budget")
	}
	if text == "" || !plainPreviewText(text) {
		return errors.New("preview warning and blocker must be nonempty UTF-8 text without control characters")
	}
	return nil
}

func plainPreviewText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validPreviewValue admits the JSON text of one value, within the structural budget
// of a value that takes at most MaxPreviewValueBytes.
func validPreviewValue(text string) error {
	if len(text) > MaxPreviewValueBytes {
		return limitError("preview value byte budget")
	}
	limits := jsonLimits{bytes: MaxPreviewValueBytes, depth: previewValueDepth, nodes: MaxPreviewValueBytes}
	if _, _, err := readJSON([]byte(text), limits, false); err != nil {
		if errors.Is(err, ErrLimit) {
			return limitError("preview value structural budget")
		}
		return errors.New("preview value must be one JSON value")
	}
	return nil
}

// MarshalJSON validates p and encodes it compactly, with empty lists as arrays.
func (p Preview) MarshalJSON() ([]byte, error) {
	size, err := p.size()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, size)
	out = append(out, `{"changes":[`...)
	for i := range p.Changes {
		if i != 0 {
			out = append(out, ',')
		}
		c := &p.Changes[i]
		out = appendQuotedJSON(append(out, `{"path":`...), c.Path)
		out = appendQuotedJSON(append(out, `,"op":`...), string(c.Op))
		if c.Before != "" {
			out = appendQuotedJSON(append(out, `,"before":`...), c.Before)
		}
		if c.After != "" {
			out = appendQuotedJSON(append(out, `,"after":`...), c.After)
		}
		out = append(out, '}')
	}
	out = appendPreviewTexts(append(out, `],"warnings":[`...), p.Warnings)
	out = appendPreviewTexts(append(out, `],"blockers":[`...), p.Blockers)
	out = append(out, ']')
	if p.Revision != "" {
		out = appendQuotedJSON(append(out, `,"revision":`...), p.Revision)
	}
	return append(out, '}'), nil
}

func appendPreviewTexts(out []byte, texts []string) []byte {
	for i, text := range texts {
		if i != 0 {
			out = append(out, ',')
		}
		out = appendQuotedJSON(out, text)
	}
	return out
}

// UnmarshalJSON admits a preview with exact, case-sensitive member names. It
// rejects duplicate, null and unknown members, a missing list, an empty value, and
// anything Validate refuses, and leaves p unchanged on failure.
func (p *Preview) UnmarshalJSON(data []byte) error {
	limits := jsonLimits{bytes: MaxPreviewBytes, depth: previewJSONDepth, nodes: previewJSONNodes}
	fields, err := strictJSONObject(data, limits)
	if err != nil {
		return err
	}
	if err = checkActionMembers(fields, "changes", "warnings", "blockers", "revision"); err != nil {
		return err
	}
	for _, name := range [...]string{"changes", "warnings", "blockers"} {
		if _, present := fields[name]; !present {
			return errors.New("missing required preview field: " + name)
		}
	}
	var entries []json.RawMessage
	if err = json.Unmarshal(fields["changes"], &entries); err != nil {
		return errors.New("invalid preview changes")
	}
	if len(entries) > MaxPreviewChanges {
		return limitError("preview change count")
	}
	out := Preview{Changes: make([]Change, 0, len(entries))}
	for _, entry := range entries {
		change, changeErr := decodeChange(entry)
		if changeErr != nil {
			return changeErr
		}
		out.Changes = append(out.Changes, change)
	}
	if out.Warnings, err = decodePreviewTexts(fields["warnings"]); err != nil {
		return err
	}
	if out.Blockers, err = decodePreviewTexts(fields["blockers"]); err != nil {
		return err
	}
	if member, present := fields["revision"]; present {
		// The longest text of a revision, each byte of it written as a six-byte escape, and its quotes.
		if len(member) > 6*MaxRevisionBytes+2 {
			return limitError("revision byte budget")
		}
		if json.Unmarshal(member, &out.Revision) != nil || out.Revision == "" {
			return errors.New("invalid preview revision")
		}
	}
	if err = out.Validate(); err != nil {
		return err
	}
	*p = out
	return nil
}

func decodeChange(raw json.RawMessage) (Change, error) {
	fields, err := actionMetadataObject(raw, "path", "op", "before", "after")
	if err != nil {
		return Change{}, err
	}
	for _, name := range [...]string{"path", "op"} {
		if _, present := fields[name]; !present {
			return Change{}, errors.New("missing required preview change field: " + name)
		}
	}
	var c Change
	var op string
	if json.Unmarshal(fields["path"], &c.Path) != nil || json.Unmarshal(fields["op"], &op) != nil {
		return Change{}, errors.New("invalid preview change")
	}
	c.Op = ChangeOp(op)
	for _, value := range [...]struct {
		name string
		dst  *string
	}{{"before", &c.Before}, {"after", &c.After}} {
		member, present := fields[value.name]
		if !present {
			continue
		}
		if json.Unmarshal(member, value.dst) != nil || *value.dst == "" {
			return Change{}, errors.New("invalid preview change value")
		}
	}
	return c, nil
}

func decodePreviewTexts(raw json.RawMessage) ([]string, error) {
	var texts []string
	if json.Unmarshal(raw, &texts) != nil {
		return nil, errors.New("invalid preview warnings or blockers")
	}
	return texts, nil
}
