package check

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file checks the tree of a pack file against the types that it becomes, before the typed decoder reads it. The
// typed decoder says only that something is wrong and where it stopped, and it reads 0.5 into an integer as 0. Here the
// node that is wrong is known, so a refusal names it, whatever the layout of the file.

const (
	messageNoMember  = "no such member"
	messageMapping   = "a mapping is expected here"
	messageList      = "a list is expected here"
	messageValue     = "a single value is expected here"
	messageInteger   = "an integer is expected here"
	messageBoolean   = "true or false is expected here"
	messageParamForm = "a param is a mapping of a valid schema and a default, and no other member"

	tagNull = "!!null"
)

// isNull reports whether node is the YAML null, which is also what a member with no value is.
func isNull(node *yaml.Node) bool { return node.Kind == yaml.ScalarNode && node.ShortTag() == tagNull }

// checkPackShape checks the root of a pack file against Pack.
func checkPackShape(root *yaml.Node) *decodeError { return checkShape(root, reflect.TypeFor[Pack]()) }

// checkShape checks node against t, and returns the refusal of the first node that does not fit, with the path from
// node to it. A null node is the zero value of any type but a binding or a param, which are not optional.
func checkShape(node *yaml.Node, t reflect.Type) *decodeError {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case reflect.TypeFor[Binding]():
		return checkBindingShape(node)
	case reflect.TypeFor[Param]():
		return checkParamShape(node)
	case reflect.TypeFor[json.RawMessage]():
		return nil
	}
	if isNull(node) {
		return nil
	}
	switch kind := t.Kind(); {
	case kind == reflect.Struct:
		return checkStructShape(node, t)
	case kind == reflect.Map:
		return checkMapShape(node, t)
	case kind == reflect.Slice:
		return checkSliceShape(node, t)
	case kind >= reflect.Int && kind <= reflect.Int64:
		return scalarOf(node, "!!int", messageInteger)
	case kind == reflect.Bool:
		return scalarOf(node, "!!bool", messageBoolean)
	case kind == reflect.String:
		return scalarOf(node, "", messageValue)
	default:
		return nil
	}
}

// scalarOf refuses a node that is not a scalar, and one whose tag is not tag, unless tag is empty. A string takes the
// text of a scalar of any tag, as the decoder reads it.
func scalarOf(node *yaml.Node, tag, message string) *decodeError {
	if node.Kind != yaml.ScalarNode || (tag != "" && node.ShortTag() != tag) {
		return &decodeError{line: node.Line, path: nil, message: message}
	}
	return nil
}

func checkStructShape(node *yaml.Node, t reflect.Type) *decodeError {
	if node.Kind != yaml.MappingNode {
		return &decodeError{line: node.Line, path: nil, message: messageMapping}
	}
	for i := 0; i < len(node.Content); i += keyAndValue {
		key, value := node.Content[i], node.Content[i+1]
		field, ok := fieldNamed(t, key.Value)
		if !ok {
			return (&decodeError{line: key.Line, path: nil, message: messageNoMember}).within(memberPart(key.Value))
		}
		if refusal := checkShape(value, field.Type); refusal != nil {
			return refusal.within(memberPart(key.Value))
		}
	}
	return nil
}

func checkMapShape(node *yaml.Node, t reflect.Type) *decodeError {
	if node.Kind != yaml.MappingNode {
		return &decodeError{line: node.Line, path: nil, message: messageMapping}
	}
	for i := 0; i < len(node.Content); i += keyAndValue {
		if refusal := checkShape(node.Content[i+1], t.Elem()); refusal != nil {
			return refusal.within(memberPart(node.Content[i].Value))
		}
	}
	return nil
}

func checkSliceShape(node *yaml.Node, t reflect.Type) *decodeError {
	if node.Kind != yaml.SequenceNode {
		return &decodeError{line: node.Line, path: nil, message: messageList}
	}
	for i, item := range node.Content {
		if refusal := checkShape(item, t.Elem()); refusal != nil {
			return refusal.within(itemPart(i))
		}
	}
	return nil
}

// checkBindingShape checks a binding: a mapping of exactly one of the six declarations, that is not null.
func checkBindingShape(node *yaml.Node) *decodeError {
	kind := &decodeError{line: node.Line, path: nil, message: errBindingKind.Error()}
	if isNull(node) {
		return kind
	}
	if node.Kind != yaml.MappingNode {
		return &decodeError{line: node.Line, path: nil, message: messageMapping}
	}
	t := reflect.TypeFor[Binding]()
	for i := 0; i < len(node.Content); i += keyAndValue {
		key := node.Content[i]
		if _, ok := fieldNamed(t, key.Value); !ok {
			return (&decodeError{line: key.Line, path: nil, message: messageNoMember}).within(memberPart(key.Value))
		}
	}
	if len(node.Content) != keyAndValue {
		return kind
	}
	key, value := node.Content[0], node.Content[1]
	if isNull(value) {
		return kind
	}
	field, _ := fieldNamed(t, key.Value)
	if refusal := checkShape(value, field.Type); refusal != nil {
		return refusal.within(memberPart(key.Value))
	}
	return nil
}

// checkParamShape checks a param: a mapping that Param reads. Param reads its own members, so that its schema has the
// one reader of the schema dialect, and refuses a member that it does not have.
func checkParamShape(node *yaml.Node) *decodeError {
	if node.Kind != yaml.MappingNode {
		return &decodeError{line: node.Line, path: nil, message: messageMapping}
	}
	var param Param
	if err := param.UnmarshalYAML(node); err != nil {
		line := lineIn(err.Error())
		if line == 0 {
			line = node.Line
		}
		return &decodeError{line: line, path: nil, message: messageParamForm}
	}
	return nil
}

// fieldNamed returns the field of the struct t that a pack writes under name.
func fieldNamed(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("yaml")
		if tag == "" {
			tag = field.Tag.Get("json")
		}
		if member, _, _ := strings.Cut(tag, ","); member == name && name != "" && name != "-" {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

// renderPath writes a path with the names of the format and the positions of lists. A name is shown only when the
// type that the step leaves has a member of that name. Every other name was chosen by the file, as the name of a
// binding is, or is a member that no type has, and is shown as *, also when some other type of the format has a member
// of the same name.
func renderPath(parts []pathPart) string {
	t := reflect.TypeFor[Pack]()
	var text strings.Builder
	for _, part := range parts {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if part.indexed {
			fmt.Fprintf(&text, "[%d]", part.index)
			if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
				t = t.Elem()
			} else {
				t = nil
			}
			continue
		}
		if text.Len() > 0 {
			text.WriteByte('.')
		}
		name := "*"
		var next reflect.Type
		switch {
		case t == nil:
		case t.Kind() == reflect.Struct:
			if field, ok := fieldNamed(t, part.name); ok {
				name, next = part.name, field.Type
			}
		case t.Kind() == reflect.Map:
			next = t.Elem()
		}
		text.WriteString(name)
		t = next
	}
	return text.String()
}
