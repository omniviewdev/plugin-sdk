package link

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// KeyField declares one key that the records of a resource type carry: where in the body its value is, and what kind of
// value it is.
type KeyField struct {
	// Kind is the name of the kind of the value: a core kind, or a kind the plugin adds in its catalog.
	Kind string `json:"kind"`
	// Path is where the value is in the body of the record, in the syntax of github.com/tidwall/gjson that [ValidPath]
	// admits: members joined by dots, an index of an array, and "#" for every element of an array. The path of an
	// annotation escapes the dots of its name: `metadata.annotations.example\.com/name`.
	Path string `json:"path"`
	// Split, when it is not empty, is the one ASCII character that separates the values that the field holds in
	// one text, as the commas of an annotation that lists security groups do. The space around each value is
	// removed.
	Split string `json:"split,omitempty"`
	// Relationship, when it is not empty, says that the record refers to the value under that relationship, as an
	// Ingress "uses" a security group, and does not hold it: a reference. It is a relationship of the vocabulary and
	// holds no slash. Empty says that the record holds the value: an identity.
	Relationship string `json:"relationship,omitempty"`
	// When, when it is not nil, says when the field is read: only for a record whose body meets the condition. For
	// any other record the field reads nothing and drops nothing, as it does for a path that is absent: a value that
	// is not read is not one that its kind refuses. Two fields that differ only in their condition are two fields: a
	// volume is held by one kind or another, by the driver that serves it.
	When *KeyCondition `json:"when,omitempty"`
}

// KeyCondition says when a key field is read: only when the text at Path is one of Values, or, with Prefix set, begins
// with one of them. A body whose Path reads no text, because it is absent or null or is a number, a flag, an object or
// a list, does not meet the condition.
type KeyCondition struct {
	// Path is where the text is in the body. It is a path that [ValidPath] admits, with no "#": a condition reads one
	// text.
	Path string `json:"path"`
	// Values are the texts, from 1 to MaxConditionValues of them, each from 1 to MaxConditionValueBytes bytes. They
	// are compared as they are written, case included.
	Values []string `json:"values"`
	// Prefix says that the text meets the condition when it begins with one of the values, and does not have to be
	// one.
	Prefix bool `json:"prefix,omitempty"`
}

// same reports whether two conditions are one: the same path, the same values in the same order, and the same
// comparison. No condition is the same as no condition.
func (c *KeyCondition) same(other *KeyCondition) bool {
	if c == nil || other == nil {
		return c == other
	}
	return c.Path == other.Path && c.Prefix == other.Prefix && slices.Equal(c.Values, other.Values)
}

// validate refuses a condition that reads more than one text, or lists no value, too many, or one that is no text.
func (c *KeyCondition) validate() error {
	if err := ValidPath(c.Path); err != nil {
		return err
	}
	if readsEachElement(c.Path) {
		return invalidf("the path %q uses #, and a condition reads one text, not every element of an array", c.Path)
	}
	if len(c.Values) < 1 || len(c.Values) > MaxConditionValues {
		return invalidf("the condition lists %d values, from 1 to %d", len(c.Values), MaxConditionValues)
	}
	for i, value := range c.Values {
		if value == "" || len(value) > MaxConditionValueBytes || !utf8.ValidString(value) {
			return invalidf("value %d of the condition must be text of 1 to %d bytes", i, MaxConditionValueBytes)
		}
	}
	return nil
}

// same reports whether two declarations are one: the same kind, path, separator, relationship and condition.
func (f KeyField) same(other KeyField) bool {
	return f.Kind == other.Kind && f.Path == other.Path && f.Split == other.Split &&
		f.Relationship == other.Relationship && f.When.same(other.When)
}

// ConnectionKey is a key that identifies what a connection reaches: the cluster of a connection to a cluster, the
// account of a connection to an account. It is held by the connection, so that a connection and what it reaches are
// one thing seen twice, and the value is the one of the connection that declares it.
type ConnectionKey struct {
	Kind string `json:"kind"`
	// Value is the value of the key, in any spelling that the kind accepts.
	Value string `json:"value"`
}

// Declarations is what a plugin declares of keys, gathered from its catalog.
type Declarations struct {
	// Owner is the name of the plugin: the kinds that it adds are named under it.
	Owner string
	// Kinds are the kinds that the plugin adds to the core kinds.
	Kinds []KindSpec
	// Types are the keys of each resource type, by the name of the type.
	Types map[string][]KeyField
	// Connection are the keys of the connection that the catalog is for.
	Connection []ConnectionKey
}

// Table returns the kinds the declarations can use: the core kinds, and the kinds the plugin adds.
func (d Declarations) Table() (*Table, error) {
	if len(d.Kinds) > MaxKindSpecs {
		return nil, invalidf("a plugin adds at most %d kinds", MaxKindSpecs)
	}
	kinds := make([]Kind, len(d.Kinds))
	for i, spec := range d.Kinds {
		kind, err := NewKind(d.Owner, spec)
		if err != nil {
			return nil, err
		}
		kinds[i] = kind
	}
	return Core().With(kinds...)
}

// Validate refuses declarations the host would refuse: a kind that is not valid, a type that declares more than
// MaxKeyFieldsPerType keys, a key of a kind nobody declared, a path that [ValidPath] refuses, a separator that is
// not one ASCII character, a relationship that is not text of a relationship, a condition that is not valid, two keys
// that declare the same (two that differ in their condition do not), a connection that declares more than
// MaxConnectionKeys keys or a value its kind does not accept. The error wraps [ErrInvalid] and names the type and the
// key. That a relationship is one of the vocabulary is checked where the vocabulary is.
func Validate(d Declarations) error {
	table, err := d.Table()
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(d.Types)) {
		if err = validateFields(name, d.Types[name], table); err != nil {
			return err
		}
	}
	return validateConnectionKeys(d.Connection, table)
}

func validateFields(typeName string, fields []KeyField, table *Table) error {
	if len(fields) > MaxKeyFieldsPerType {
		return invalidf("the type %q declares %d keys, at most %d", typeName, len(fields), MaxKeyFieldsPerType)
	}
	for i := range fields {
		if err := fields[i].validate(table); err != nil {
			return invalidf("key %d of the type %q: %v", i, typeName, err)
		}
		if slices.ContainsFunc(fields[:i], fields[i].same) {
			return invalidf("key %d of the type %q repeats an earlier key", i, typeName)
		}
	}
	return nil
}

func (f KeyField) validate(table *Table) error {
	if strings.HasPrefix(f.Kind, "@") {
		return invalidf("the kind %q begins with @, which the history keeps for the references it stores", f.Kind)
	}
	if _, ok := table.Lookup(f.Kind); !ok {
		return invalidf("the kind %q is neither a core kind nor one the plugin adds", f.Kind)
	}
	if err := ValidPath(f.Path); err != nil {
		return err
	}
	if f.Split != "" && !validSeparator(f.Split) {
		return invalidf("the separator %q must be one ASCII character that is not a letter or a digit", f.Split)
	}
	if f.Relationship != "" && !validRelationshipText(f.Relationship) {
		return invalidf(
			"the relationship %q must be at most %d letters, digits, dots, hyphens and underscores",
			f.Relationship,
			MaxRelationshipBytes,
		)
	}
	if f.When != nil {
		if err := f.When.validate(); err != nil {
			return fmt.Errorf("the condition: %w", err)
		}
	}
	return nil
}

func validSeparator(s string) bool {
	return len(s) == 1 && s[0] > ' ' && s[0] < 0x7f && !isAlnum(s[0]) && s[0] != '\\' || s == " "
}

func validRelationshipText(s string) bool {
	return len(s) <= MaxRelationshipBytes &&
		allBytes(s, func(c byte) bool { return isAlnum(c) || c == '.' || c == '-' || c == '_' })
}

func validateConnectionKeys(keys []ConnectionKey, table *Table) error {
	if len(keys) > MaxConnectionKeys {
		return invalidf("a connection declares %d keys, at most %d", len(keys), MaxConnectionKeys)
	}
	seen := make(map[Key]struct{}, len(keys))
	for i, key := range keys {
		kind, ok := table.Lookup(key.Kind)
		if !ok {
			return invalidf(
				"key %d of the connection: the kind %q is neither a core kind nor one the plugin adds",
				i,
				key.Kind,
			)
		}
		value, ok := kind.Normalize(key.Value)
		if !ok {
			return invalidf("key %d of the connection: the value is not one that the kind %q accepts", i, key.Kind)
		}
		identity := Key{Kind: key.Kind, Value: value, Relationship: ""}
		if _, repeated := seen[identity]; repeated {
			return invalidf("key %d of the connection repeats an earlier key", i)
		}
		seen[identity] = struct{}{}
	}
	return nil
}
