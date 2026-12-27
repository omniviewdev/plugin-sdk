package resourcev2

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The raw JSON admission of a type's presentation. The typed decode of a document
// builds every column, path, role map and string before the bounds of the block are
// checked, so the reader holds each bound as it reads the tokens, and refuses a
// document that breaks one before the typed decode runs. A count over its bound and
// a text over its bound are RESOURCE_LIMIT; a member it does not know, a repeated
// member, a null and a value of the wrong kind are INVALID_REQUEST. The rules that
// need the whole value (a cell kind, a role, the shape of a path segment) are
// TypePresentation.Validate's.
//
// The decoder copies a whole token into a string before its length can be checked,
// so each string is first bounded on its raw bytes. A part of a presentation read
// on its own passes the same admission before its typed decode. No error holds a
// member name or a value of the document.

// presentationEnumBytes bounds the text of a cell kind, a role and a list mode.
const presentationEnumBytes = 16

// presentationKeyBytes is the length of the longest member name of a presentation.
const presentationKeyBytes = len("statusConditions")

const unknownPresentationMember = "unknown presentation member"

// admitPresentationJSON runs the raw admission of one part of a presentation that
// is read on its own, before the typed decode of it, which refuses what follows the
// part.
func admitPresentationJSON(data []byte, part func(*jsonTreeReader) error) error {
	if len(data) > MaxMessageBytes {
		return limited("JSON byte limit")
	}
	if err := checkUnicode(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return part(&jsonTreeReader{decoder: decoder, data: data, mode: jsonReadDomain})
}

// next is the document from the start of its next token, past the separators before
// it. The decoder has not read the token.
func (r *jsonTreeReader) next() []byte {
	return bytes.TrimLeft(r.data[r.decoder.InputOffset():], " \t\r\n,:")
}

// longString reports whether the next token is a string whose raw bytes are more
// than any string of limit bytes is written in: at most jsonEscapeBytes of them,
// a \uXXXX escape, for one byte of text. A string that ends within the bound, or
// that the document ends within, is the decoder's to read.
func (r *jsonTreeReader) longString(limit int) bool {
	rest := r.next()
	if len(rest) == 0 || rest[0] != '"' {
		return false
	}
	bound, escaped := limit*jsonEscapeBytes, false
	for n, c := range rest[1:] {
		switch {
		case escaped:
			escaped = false
		case c == '"':
			return n > bound
		case c == '\\':
			escaped = true
		}
		if n >= bound {
			return true
		}
	}
	return false
}

// isPresentationMember reports whether the object member being read is the
// presentation of a type: the member of a type read on its own (the root of the
// document) or of an element of the "types" list of a catalog.
func (r *jsonTreeReader) isPresentationMember(key, parent string, depth int) bool {
	if r.mode != jsonReadDomain || key != "presentation" {
		return false
	}
	return depth == 0 && parent == "" || depth == 2 && parent == "types"
}

// count charges one node and one field of the document, as the generic reader does.
func (r *jsonTreeReader) count() error {
	r.nodes++
	r.fields++
	if r.fields > maxDomainFields || r.nodes > maxDomainNodes {
		return limited("JSON complexity limit")
	}
	return nil
}

// presentationBlock reads the object that holds a type's presentation.
func (r *jsonTreeReader) presentationBlock() error {
	return r.presentationObject(func(key string) error {
		switch key {
		case "columns":
			return r.presentationColumns()
		case "createdField", "statusField", "leavingField":
			return r.presentationPath()
		case "statusRoles":
			return r.presentationRoles()
		case "conditionsField":
			return r.presentationConditions()
		case "statusConditions":
			return r.presentationStatusConditions()
		case "readOnlyPaths":
			return r.presentationReadOnlyPaths()
		case "group":
			return r.presentationString(MaxPresentationGroupBytes)
		case "list":
			return r.presentationString(presentationEnumBytes)
		}
		return invalid(unknownPresentationMember)
	})
}

// presentationObject reads one object whose members member reads. It refuses a
// repeated member, and a value that is not an object, null included.
func (r *jsonTreeReader) presentationObject(member func(key string) error) error {
	if err := r.expectDelim('{', "presentation object"); err != nil {
		return err
	}
	seen := map[string]bool{}
	for r.decoder.More() {
		if err := r.count(); err != nil {
			return err
		}
		if r.longString(presentationKeyBytes) {
			return invalid(unknownPresentationMember)
		}
		token, err := r.decoder.Token()
		if err != nil {
			return invalid("invalid JSON member")
		}
		key, ok := token.(string)
		if !ok {
			return invalid("invalid JSON key")
		}
		if seen[key] {
			return invalid("duplicate JSON member")
		}
		seen[key] = true
		if err = member(key); err != nil {
			return err
		}
	}
	return r.expectDelim('}', "presentation object")
}

func (r *jsonTreeReader) expectDelim(want json.Delim, what string) error {
	if err := r.count(); err != nil {
		return err
	}
	if rest := r.next(); len(rest) == 0 || json.Delim(rest[0]) != want {
		return invalid(fmt.Sprintf("%s must be %q", what, string(want)))
	}
	if _, err := r.decoder.Token(); err != nil {
		return invalid("invalid JSON")
	}
	return nil
}

// presentationString reads a string of at most limit bytes.
func (r *jsonTreeReader) presentationString(limit int) error {
	if err := r.count(); err != nil {
		return err
	}
	const tooLong = "presentation text exceeds its byte limit"
	if rest := r.next(); len(rest) == 0 || rest[0] != '"' {
		return invalid("presentation text must be a string")
	}
	if r.longString(limit) {
		return limited(tooLong)
	}
	token, err := r.decoder.Token()
	if err != nil {
		return invalid("invalid JSON")
	}
	if s, ok := token.(string); !ok || len(s) > limit {
		return limited(tooLong)
	}
	return nil
}

// presentationBool reads true or false.
func (r *jsonTreeReader) presentationBool() error {
	if err := r.count(); err != nil {
		return err
	}
	token, err := r.decoder.Token()
	if err != nil {
		return invalid("invalid JSON")
	}
	if _, ok := token.(bool); !ok {
		return invalid("presentation flag must be true or false")
	}
	return nil
}

// presentationPath reads a path: an array of at most MaxFieldPathSegments strings
// of at most MaxFieldPathSegmentBytes bytes.
func (r *jsonTreeReader) presentationPath() error {
	if err := r.expectDelim('[', "presentation path"); err != nil {
		return err
	}
	for n := 0; r.decoder.More(); n++ {
		if n == MaxFieldPathSegments {
			return limited("presentation path has too many segments")
		}
		if err := r.presentationString(MaxFieldPathSegmentBytes); err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation path")
}

func (r *jsonTreeReader) presentationReadOnlyPaths() error {
	if err := r.expectDelim('[', "presentation read-only paths"); err != nil {
		return err
	}
	for n := 0; r.decoder.More(); n++ {
		if n == MaxPresentationReadOnlyPaths {
			return limited("presentation declares too many read-only paths")
		}
		if err := r.presentationPath(); err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation read-only paths")
}

// presentationRoles reads the map of status words to roles: at most
// MaxPresentationStatusRoles words of at most MaxStatusWordBytes bytes, each with a
// role of at most presentationEnumBytes.
func (r *jsonTreeReader) presentationRoles() error {
	if err := r.expectDelim('{', "presentation status roles"); err != nil {
		return err
	}
	words := map[string]bool{}
	for n := 0; r.decoder.More(); n++ {
		if n == MaxPresentationStatusRoles {
			return limited("presentation declares too many status words")
		}
		if err := r.count(); err != nil {
			return err
		}
		const tooLong = "presentation status word exceeds its byte limit"
		if r.longString(MaxStatusWordBytes) {
			return limited(tooLong)
		}
		token, err := r.decoder.Token()
		if err != nil {
			return invalid("invalid JSON member")
		}
		word, ok := token.(string)
		if !ok {
			return invalid("invalid JSON key")
		}
		if len(word) > MaxStatusWordBytes {
			return limited(tooLong)
		}
		if words[word] {
			return invalid("duplicate JSON member")
		}
		words[word] = true
		if err = r.presentationString(presentationEnumBytes); err != nil {
			return err
		}
	}
	return r.expectDelim('}', "presentation status roles")
}

// presentationStatusConditions reads the status conditions: an array of at most
// MaxPresentationStatusConditions objects whose strings are at most
// MaxStatusWordBytes bytes.
func (r *jsonTreeReader) presentationStatusConditions() error {
	if err := r.expectDelim('[', "presentation status conditions"); err != nil {
		return err
	}
	for n := 0; r.decoder.More(); n++ {
		if n == MaxPresentationStatusConditions {
			return limited("presentation declares too many status conditions")
		}
		if err := r.presentationStatusCondition(); err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation status conditions")
}

// presentationStatusCondition reads one status condition.
func (r *jsonTreeReader) presentationStatusCondition() error {
	return r.presentationObject(func(key string) error {
		switch key {
		case conditionTypeKey, "true", "false":
			return r.presentationString(MaxStatusWordBytes)
		}
		return invalid(unknownPresentationMember)
	})
}

func (r *jsonTreeReader) presentationConditions() error {
	return r.presentationObject(func(key string) error {
		if key == "path" {
			return r.presentationPath()
		}
		if isConditionMemberKey(key) {
			return r.presentationString(MaxFieldPathSegmentBytes)
		}
		if key == "withoutStatus" {
			return r.presentationBool()
		}
		return invalid(unknownPresentationMember)
	})
}

// isConditionMemberKey reports whether key is a JSON member of a ConditionsHint that names a member of a condition.
func isConditionMemberKey(key string) bool {
	switch key {
	case conditionTypeKey, "status", conditionReasonKey, "message", "time":
		return true
	}
	return false
}

// conditionTypeKey is the JSON member of a ConditionsHint that names the type member of a condition, and of a
// StatusCondition that names its condition type.
const conditionTypeKey = "type"

// conditionReasonKey is the JSON member of a ConditionsHint that names the reason member of a condition.
const conditionReasonKey = "reason"

func (r *jsonTreeReader) presentationColumns() error {
	if err := r.expectDelim('[', "presentation columns"); err != nil {
		return err
	}
	for n := 0; r.decoder.More(); n++ {
		if n == MaxPresentationColumns {
			return limited("presentation declares too many columns")
		}
		if err := r.presentationColumn(); err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation columns")
}

// presentationColumn reads one column.
func (r *jsonTreeReader) presentationColumn() error {
	return r.presentationObject(func(key string) error {
		switch key {
		case "id":
			return r.presentationString(MaxColumnIDBytes)
		case "title":
			return r.presentationString(MaxColumnTitleBytes)
		case "path":
			return r.presentationPath()
		case "cell":
			return r.presentationString(presentationEnumBytes)
		case "priority":
			return r.presentationNumber()
		case "description":
			return r.presentationString(MaxColumnDescriptionBytes)
		}
		return invalid(unknownPresentationMember)
	})
}

func (r *jsonTreeReader) presentationNumber() error {
	if err := r.count(); err != nil {
		return err
	}
	token, err := r.decoder.Token()
	if err != nil {
		return invalid("invalid JSON")
	}
	if _, ok := token.(json.Number); !ok {
		return invalid("presentation priority must be a number")
	}
	return nil
}
