package link

import (
	"slices"
	"strings"

	"github.com/tidwall/gjson"
)

// maxArrayDepth is how many arrays deep a path may reach: "#" over "#" reads an array of arrays.
const maxArrayDepth = 4

// DropReason says why a value that a record holds is not a key.
type DropReason string

// The reasons.
const (
	// DropUnresolved says that the kind does not accept the value: it is not a value of the kind.
	DropUnresolved DropReason = "unresolved"
	// DropNotText says that the path reads something that is not text: a number, a flag or an object names nothing.
	DropNotText DropReason = "notText"
	// DropTooLong says that the value is longer than MaxKeyValueBytes.
	DropTooLong DropReason = "tooLong"
	// DropOverCap says that the record already carries MaxKeysPerResource keys: the keys of the fields declared first
	// stay.
	DropOverCap DropReason = "overCap"
)

// Drop is a value that a record holds and that is no key, with the kind of the field that read it. It carries no
// part of the value: a value may be a secret.
type Drop struct {
	Kind   string
	Reason DropReason
}

// Extractor reads the keys of the records of one resource type, from the fields the type declares. It is made once for
// a type, and read for every record. It is safe for concurrent use.
type Extractor struct {
	fields []extractField
	// conditions are the distinct conditions of the fields. Each is a copy that the extractor owns, so that fields that
	// share a condition read it once for a record, and a caller that changes its declarations changes nothing here.
	conditions []KeyCondition
}

type extractField struct {
	kind         Kind
	path         string
	split        byte
	relationship string
	// condition is the place of the condition of the field among the conditions of the extractor, counted from 1. Zero
	// says that the field has none.
	condition int
}

// verdict is what a record is known to say of one condition.
type verdict uint8

// The verdicts. A record is read for a condition the first time a field asks, and not again.
const (
	verdictUnknown verdict = iota
	verdictMet
	verdictNotMet
)

// NewExtractor makes the extractor of the keys of a type. The fields are validated as [Validate] validates them,
// with the kinds of table.
func NewExtractor(table *Table, fields []KeyField) (*Extractor, error) {
	if err := validateFields("", fields, table); err != nil {
		return nil, err
	}
	e := &Extractor{fields: make([]extractField, len(fields))}
	for i, f := range fields {
		kind, _ := table.Lookup(f.Kind)
		e.fields[i] = extractField{kind: kind, path: f.Path, relationship: f.Relationship}
		if f.Split != "" {
			e.fields[i].split = f.Split[0]
		}
		if f.When != nil {
			e.fields[i].condition = e.conditionOf(f.When)
		}
	}
	return e, nil
}

// conditionOf returns the place of the condition among the conditions of the extractor, counted from 1, and adds the
// condition when no field has one that is the same.
func (e *Extractor) conditionOf(c *KeyCondition) int {
	for i := range e.conditions {
		if e.conditions[i].same(c) {
			return i + 1
		}
	}
	e.conditions = append(e.conditions, KeyCondition{Path: c.Path, Values: slices.Clone(c.Values), Prefix: c.Prefix})
	return len(e.conditions)
}

// meets reports whether the body meets the condition: the text at its path is one of its values, or begins with one
// when the condition has a prefix. A path that reads no text is not met.
func (c *KeyCondition) meets(body []byte) bool {
	text := gjson.GetBytes(body, c.Path)
	if text.Type != gjson.String {
		return false
	}
	for _, value := range c.Values {
		if text.Str == value || c.Prefix && strings.HasPrefix(text.Str, value) {
			return true
		}
	}
	return false
}

// Extract appends the keys of a record to keys and returns the result. body is the JSON of the record. A key is held or
// referred to as its field says, its value is written as its kind writes it, and a key a record carries twice is one.
// The keys come in the order of the fields, and in the order of the body within one field. A field with a condition
// that the record does not meet is not read: it gives no key and drops nothing. A value that is no key is reported to
// drop, which may be nil, and is left out; a record carries at most MaxKeysPerResource keys, counted from the length
// of keys when Extract is called. The keys are appended to keys, so a caller that reuses one buffer for every record
// allocates nothing for them.
func (e *Extractor) Extract(body []byte, keys []Key, drop func(Drop)) []Key {
	r := run{keys: keys, start: len(keys), drop: drop, field: nil}
	// A type declares at most MaxKeyFieldsPerType fields, so it has at most that many conditions.
	var verdicts [MaxKeyFieldsPerType]verdict
	for i := range e.fields {
		field := &e.fields[i]
		if field.condition != 0 && !e.met(body, &verdicts[field.condition-1], field.condition-1) {
			continue
		}
		r.field = field
		r.read(gjson.GetBytes(body, field.path), 0)
	}
	return r.keys
}

// met reports whether the body meets the condition at index, and keeps what it found in the verdict of the condition.
func (e *Extractor) met(body []byte, known *verdict, index int) bool {
	if *known == verdictUnknown {
		*known = verdictNotMet
		if e.conditions[index].meets(body) {
			*known = verdictMet
		}
	}
	return *known == verdictMet
}

// run is the reading of one record.
type run struct {
	keys  []Key
	start int
	drop  func(Drop)
	field *extractField
}

func (r *run) read(value gjson.Result, depth int) {
	switch {
	case !value.Exists() || value.Type == gjson.Null:
	case value.IsArray():
		if depth >= maxArrayDepth {
			r.dropped(DropNotText)
			return
		}
		value.ForEach(func(_, item gjson.Result) bool {
			r.read(item, depth+1)
			return true
		})
	case value.Type == gjson.String:
		r.text(value.Str)
	default:
		r.dropped(DropNotText)
	}
}

// text reads the text of a field, which holds one value, or a list of them when the field has a separator.
func (r *run) text(text string) {
	sep := r.field.split
	if sep == 0 {
		r.add(text)
		return
	}
	for {
		end := strings.IndexByte(text, sep)
		if end < 0 {
			r.add(strings.TrimSpace(text))
			return
		}
		r.add(strings.TrimSpace(text[:end]))
		text = text[end+1:]
	}
}

func (r *run) add(item string) {
	switch {
	case item == "":
		return
	case len(item) > MaxKeyValueBytes:
		r.dropped(DropTooLong)
		return
	}
	value, ok := r.field.kind.Normalize(item)
	if !ok {
		r.dropped(DropUnresolved)
		return
	}
	key := Key{Kind: r.field.kind.Name, Value: value, Relationship: r.field.relationship}
	for i := r.start; i < len(r.keys); i++ {
		if r.keys[i] == key {
			return
		}
	}
	if len(r.keys)-r.start >= MaxKeysPerResource {
		r.dropped(DropOverCap)
		return
	}
	r.keys = append(r.keys, key)
}

func (r *run) dropped(reason DropReason) {
	if r.drop != nil {
		r.drop(Drop{Kind: r.field.kind.Name, Reason: reason})
	}
}
