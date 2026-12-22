package resourcev2

import (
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

// presentationEnumBytes bounds the text of a cell kind, a role and a list mode.
const presentationEnumBytes = 16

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
	seen := map[string]bool{}
	return r.presentationObject(seen, func(key string) error {
		switch key {
		case "columns":
			return r.presentationColumns()
		case "createdField", "statusField":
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
		return invalid("unknown presentation member: " + key)
	})
}

// presentationObject reads one object whose members member reads. It refuses a
// repeated member, and a value that is not an object, null included.
func (r *jsonTreeReader) presentationObject(seen map[string]bool, member func(key string) error) error {
	if err := r.expectDelim('{', "presentation object"); err != nil {
		return err
	}
	for r.decoder.More() {
		if err := r.count(); err != nil {
			return err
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
	token, err := r.decoder.Token()
	if err != nil {
		return invalid("invalid JSON")
	}
	if delim, ok := token.(json.Delim); !ok || delim != want {
		return invalid(fmt.Sprintf("%s must be %q", what, string(want)))
	}
	return nil
}

// presentationString reads a string of at most limit bytes.
func (r *jsonTreeReader) presentationString(limit int) error {
	if err := r.count(); err != nil {
		return err
	}
	token, err := r.decoder.Token()
	if err != nil {
		return invalid("invalid JSON")
	}
	s, ok := token.(string)
	if !ok {
		return invalid("presentation text must be a string")
	}
	if len(s) > limit {
		return limited("presentation text exceeds its byte limit")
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
		token, err := r.decoder.Token()
		if err != nil {
			return invalid("invalid JSON member")
		}
		word, ok := token.(string)
		if !ok {
			return invalid("invalid JSON key")
		}
		if len(word) > MaxStatusWordBytes {
			return limited("presentation status word exceeds its byte limit")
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
		err := r.presentationObject(map[string]bool{}, func(key string) error {
			switch key {
			case conditionTypeKey, "true", "false":
				return r.presentationString(MaxStatusWordBytes)
			}
			return invalid("unknown presentation member: " + key)
		})
		if err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation status conditions")
}

func (r *jsonTreeReader) presentationConditions() error {
	return r.presentationObject(map[string]bool{}, func(key string) error {
		if key == "path" {
			return r.presentationPath()
		}
		if isConditionMemberKey(key) {
			return r.presentationString(MaxFieldPathSegmentBytes)
		}
		return invalid("unknown presentation member: " + key)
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
		err := r.presentationObject(map[string]bool{}, func(key string) error {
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
			return invalid("unknown presentation member: " + key)
		})
		if err != nil {
			return err
		}
	}
	return r.expectDelim(']', "presentation columns")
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
