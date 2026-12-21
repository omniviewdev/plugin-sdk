package resourcev2

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// The raw JSON admission of a field patch. The typed decode of a request builds every change, path and value
// before the bounds of the patch are checked, and Go's decoder binds a member to a field without regard to its
// case and reads a null as no value, so the reader holds each bound and each rule as it reads the tokens, and
// refuses a document that breaks one before the typed decode runs. A count or a size over its bound is
// RESOURCE_LIMIT; a member it does not know, a member in another case, a repeated member, a null and a value of
// the wrong kind are INVALID_REQUEST. None of its sentences holds a member name, a path or a value. The rules
// that need the whole value (the shape of a path segment, a value's kind, overlapping changes and the exact
// bytes of the patch) are validatePatch's.

// maxPatchJSONBytes is the most the tokens of a patch may spell. The tagged JSON of a value spells every node
// with the name of its kind, so its text is larger than its wire form: the reader holds this ceiling, which
// four times MaxPatchBytes makes loose, to bound what the typed decode builds, and validatePatch holds the exact
// MaxPatchBytes on the decoded value.
const maxPatchJSONBytes = 4 * MaxPatchBytes

// patchJSON reads the tokens of a patch from decoder and charges them to its budget.
type patchJSON struct {
	decoder *json.Decoder
	changes int
	bytes   int
	nodes   int
}

func (p *patchJSON) charge(n int) error {
	p.bytes += n
	if p.bytes > maxPatchJSONBytes {
		return limited("JSON patch exceeds its byte limit")
	}
	return nil
}

func (p *patchJSON) node() error {
	p.nodes++
	if p.nodes > maxDomainNodes {
		return limited("JSON patch exceeds its complexity limit")
	}
	return nil
}

func (p *patchJSON) token() (json.Token, error) {
	if err := p.node(); err != nil {
		return nil, err
	}
	token, err := p.decoder.Token()
	if err != nil {
		return nil, invalid("invalid JSON")
	}
	return token, nil
}

func (p *patchJSON) end(want json.Delim) error {
	token, err := p.decoder.Token()
	if err != nil || token != want {
		return invalid("invalid JSON")
	}
	return nil
}

// array reads the changes of a patch whose opening bracket is read.
func (p *patchJSON) array() error {
	for p.decoder.More() {
		p.changes++
		if p.changes > MaxPatchChanges {
			return limited("JSON patch has too many changes")
		}
		if err := p.change(); err != nil {
			return err
		}
	}
	return p.end(']')
}

// change reads one change: an object of the members path, value, remove, expected and expectedAbsent, by those
// exact names, each at most once.
func (p *patchJSON) change() error {
	token, err := p.token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return invalid("a JSON patch change must be an object")
	}
	var seen [patchMembers]bool
	for p.decoder.More() {
		key, keyErr := p.token()
		if keyErr != nil {
			return keyErr
		}
		name, ok := key.(string)
		if !ok {
			return invalid("invalid JSON key")
		}
		slot, known := patchMemberSlot(name)
		if !known {
			return invalid("a JSON patch change has a member it does not know, or in another case")
		}
		if seen[slot] {
			return invalid("a JSON patch change repeats a member")
		}
		seen[slot] = true
		switch name {
		case patchMemberPath:
			err = p.path()
		case patchMemberValue, patchMemberExpected:
			err = p.value()
		default:
			err = p.boolean()
		}
		if err != nil {
			return err
		}
	}
	return p.end('}')
}

// patchMemberSlot numbers the members of a change by their exact names.
func patchMemberSlot(name string) (int, bool) {
	switch name {
	case patchMemberPath:
		return slotPath, true
	case patchMemberValue:
		return slotValue, true
	case patchMemberRemove:
		return slotRemove, true
	case patchMemberExpected:
		return slotExpected, true
	case patchMemberAbsent:
		return slotAbsent, true
	}
	return 0, false
}

// The members of a change, by their exact names, and the slot of each in the record of those seen.
const (
	patchMemberPath     = "path"
	patchMemberValue    = "value"
	patchMemberRemove   = "remove"
	patchMemberExpected = "expected"
	patchMemberAbsent   = "expectedAbsent"
)

const (
	slotPath = iota
	slotValue
	slotRemove
	slotExpected
	slotAbsent
	patchMembers
)

// path reads a path: a list of at most MaxFieldPathSegments strings of at most MaxFieldPathSegmentBytes bytes.
func (p *patchJSON) path() error {
	token, err := p.token()
	if err != nil {
		return err
	}
	if token != json.Delim('[') {
		return invalid("a JSON patch path must be a list")
	}
	for n := 0; p.decoder.More(); n++ {
		if n == MaxFieldPathSegments {
			return limited("JSON patch path has too many segments")
		}
		segment, segmentErr := p.token()
		if segmentErr != nil {
			return segmentErr
		}
		text, ok := segment.(string)
		if !ok {
			return invalid("a JSON patch path segment must be a string")
		}
		if len(text) > MaxFieldPathSegmentBytes {
			return limited("JSON patch path segment exceeds its byte limit")
		}
		if err = p.charge(len(text)); err != nil {
			return err
		}
	}
	return p.end(']')
}

// value reads a tagged value without building it: an object, never a null, to the depth a value may have.
func (p *patchJSON) value() error {
	token, err := p.token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') {
		return invalid("a JSON patch value must be an object")
	}
	for depth := 1; depth > 0; {
		if token, err = p.token(); err != nil {
			return err
		}
		switch t := token.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				depth++
				if depth > taggedChildDepth*MaxValueDepth+1 {
					return limited("JSON patch value exceeds its depth limit")
				}
			} else {
				depth--
			}
		case string:
			err = p.charge(len(t))
		case json.Number:
			err = p.charge(len(t))
		default:
			err = p.charge(1)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *patchJSON) boolean() error {
	token, err := p.token()
	if err != nil {
		return err
	}
	if _, ok := token.(bool); !ok {
		return invalid("a JSON patch flag must be a boolean")
	}
	return nil
}

// patchArray reads the list of changes that the current member holds, and stops at the first change that breaks a
// bound or a rule, before the typed decode builds the list.
func (r *jsonTreeReader) patchArray() (any, error) {
	p := patchJSON{decoder: r.decoder, nodes: r.nodes}
	if err := p.array(); err != nil {
		return nil, err
	}
	r.nodes = p.nodes
	return true, nil
}

// UnmarshalJSON decodes a change by the rules of the raw reader above, and so by the exact names of its members,
// each at most once, with no null.
func (c *FieldChange) UnmarshalJSON(data []byte) error {
	if len(data) > maxPatchJSONBytes {
		return limited("JSON patch exceeds its byte limit")
	}
	if err := checkUnicode(data); err != nil {
		return err
	}
	p := patchJSON{decoder: json.NewDecoder(bytes.NewReader(data))}
	p.decoder.UseNumber()
	if err := p.change(); err != nil {
		return err
	}
	if _, err := p.decoder.Token(); !errors.Is(err, io.EOF) {
		return invalid("trailing JSON")
	}
	type plain FieldChange
	var out plain
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		if ErrorCode(err) != errorCodeInternal {
			return err
		}
		return invalid("invalid patch change JSON")
	}
	*c = FieldChange(out)
	return nil
}

// MarshalJSON writes a request. A request that carries a patch is validated first, and its patch is never
// dropped: an empty one is refused, not written as a request without one.
func (v MutationRequest) MarshalJSON() ([]byte, error) {
	if v.Patch != nil {
		if err := ValidateMutationRequest(v); err != nil {
			return nil, err
		}
	}
	type plain MutationRequest
	return json.Marshal(plain(v))
}
