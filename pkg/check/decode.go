package check

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// MaxPackBytes is the most bytes a pack file has.
	MaxPackBytes = 256 << 10
	// MaxChecksPerPack is the most checks a pack has.
	MaxChecksPerPack = 128
	// MaxPackDepth is the deepest nesting that a pack file has.
	MaxPackDepth = 32
	// MaxPackChildren is the most members that one list or mapping of a pack file has, a key and its value counting as
	// two.
	MaxPackChildren = 256
)

// memberRefusal is the one sentence for a member that the typed decoder refused. The decoder's own diagnostics can
// quote the file, so only the line of the first one is read.
const memberRefusal = "a member is unknown, repeated or of the wrong type"

// DecodePack reads one pack from data, in YAML or in JSON, which is a form of YAML. It is the one reader of the pack
// files of a plugin, and the file is not trusted: it checks the size, the depth, the number of members and the kinds of
// node before anything is allocated for a value, and refuses an alias, an anchor, a tag, a merge key, a key that is not
// a string, a member that no type has, a repeated member, a binding that does not hold exactly one declaration and any
// text after the first document.
//
// A refusal names the line, and the field as a path of the names of the format, such as checks[2].target. A name that
// the file chose, such as the name of a binding or of a param, is shown as *. It never quotes a value, a name or a
// diagnostic of the file. DecodePack checks the form of a pack and no more: Validate checks what its members mean.
func DecodePack(data []byte) (Pack, error) {
	if len(data) > MaxPackBytes {
		return Pack{}, fmt.Errorf("a check pack is at most %d bytes", MaxPackBytes)
	}
	// Inspect the tree before any alias expansion or typed allocation. Node.Decode lacks KnownFields, so the typed
	// decoder reads the same bytes again.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Pack{}, &decodeError{line: lineIn(err.Error()), message: "the check pack is not valid YAML"}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return Pack{}, &decodeError{message: "the check pack is empty"}
	}
	if root := doc.Content[0]; root.Kind != yaml.MappingNode {
		return Pack{}, &decodeError{line: root.Line, message: "a check pack is a mapping"}
	}
	if err := checkBounds(&doc, 0); err != nil {
		return Pack{}, err
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var pack Pack
	if err := decoder.Decode(&pack); err != nil {
		return Pack{}, locateRefusal(doc.Content[0], err)
	}
	var rest yaml.Node
	if err := decoder.Decode(&rest); !errors.Is(err, io.EOF) {
		return Pack{}, &decodeError{message: "a check pack must contain exactly one YAML document"}
	}
	if err := checkBindings(doc.Content[0], pack); err != nil {
		return Pack{}, err
	}
	return pack, nil
}

// decodeError is a refusal of a pack file. It names a line, and a path of the format, and never a name or a value that
// the file chose. A refusal of a whole node has the column of the node too, and the one of a member has no column.
type decodeError struct {
	line    int
	column  int
	path    []pathPart
	message string
}

func (e *decodeError) Error() string {
	var text strings.Builder
	if e.line > 0 {
		fmt.Fprintf(&text, "line %d: ", e.line)
	}
	if len(e.path) > 0 {
		text.WriteString(renderPath(e.path))
		text.WriteString(": ")
	}
	text.WriteString(e.message)
	return text.String()
}

// pathPart is one step down a pack file: the name of a member, or the position in a list.
type pathPart struct {
	name    string
	index   int
	indexed bool
}

// partOf returns the step from node to its child number i.
func partOf(node *yaml.Node, i int) pathPart {
	if node.Kind == yaml.MappingNode {
		return pathPart{name: node.Content[i&^1].Value, index: 0, indexed: false}
	}
	return pathPart{name: "", index: i, indexed: true}
}

// renderPath writes a path with the names of the format, and * for any other name.
func renderPath(parts []pathPart) string {
	known := knownMembers()
	var text strings.Builder
	for _, part := range parts {
		if part.indexed {
			fmt.Fprintf(&text, "[%d]", part.index)
			continue
		}
		if text.Len() > 0 {
			text.WriteByte('.')
		}
		if known[part.name] {
			text.WriteString(part.name)
		} else {
			text.WriteByte('*')
		}
	}
	return text.String()
}

// knownMembers returns the names that the types of a pack give to their members, in YAML or in JSON. It is only needed
// when a file is refused, so it is not kept.
func knownMembers() map[string]bool {
	known := map[string]bool{}
	collectMembers(reflect.TypeFor[Pack](), known, map[reflect.Type]bool{})
	return known
}

func collectMembers(t reflect.Type, known map[string]bool, seen map[reflect.Type]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("yaml")
		if tag == "" {
			tag = field.Tag.Get("json")
		}
		if name, _, _ := strings.Cut(tag, ","); name != "" && name != "-" {
			known[name] = true
		}
		collectMembers(field.Type, known, seen)
	}
}

// checkBounds refuses a node that has an alias, an anchor, a tag, too many members or too much depth, and a mapping
// that has a key which is not a plain string, which also refuses a merge key. depth is the depth of node.
func checkBounds(node *yaml.Node, depth int) *decodeError {
	const yamlStringTag = "!!str"
	var message string
	switch {
	case depth > MaxPackDepth:
		message = fmt.Sprintf("oversized: nested deeper than %d levels", MaxPackDepth)
	case len(node.Content) > MaxPackChildren:
		message = fmt.Sprintf("oversized: more than %d members", MaxPackChildren)
	case node.Kind == yaml.AliasNode:
		message = "an alias is not allowed"
	case node.Anchor != "":
		message = "an anchor is not allowed"
	case node.Style&yaml.TaggedStyle != 0:
		message = "a tag is not allowed"
	}
	if message != "" {
		return &decodeError{line: node.Line, column: 0, path: nil, message: message}
	}
	for i, child := range node.Content {
		// Only string keys, never YAML merge keys that could override a field.
		if node.Kind == yaml.MappingNode && i%2 == 0 && child.ShortTag() != yamlStringTag {
			return &decodeError{line: child.Line, column: 0, path: nil, message: "a key is not a plain string"}
		}
		if refusal := checkBounds(child, depth+1); refusal != nil {
			if node.Kind != yaml.DocumentNode {
				refusal.path = append([]pathPart{partOf(node, i)}, refusal.path...)
			}
			return refusal
		}
	}
	return nil
}

// checkBindings refuses a binding that the typed decoder read as nothing, which it does for an empty value.
func checkBindings(root *yaml.Node, pack Pack) *decodeError {
	for i := range pack.Checks {
		for name, binding := range pack.Checks[i].Bind {
			if _, ok := binding.Kind(); ok {
				continue
			}
			refusal := &decodeError{
				line: 0, column: 0, message: errBindingKind.Error(),
				path: []pathPart{{name: "checks"}, {index: i, indexed: true}, {name: "bind"}, {name: name}},
			}
			if node := memberOf(memberOf(itemOf(memberOf(root, "checks"), i), "bind"), name); node != nil {
				refusal.line = node.Line
			}
			return refusal
		}
	}
	return nil
}

// memberOf returns the value of the member name of a mapping, or nil.
func memberOf(node *yaml.Node, name string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == name {
			return node.Content[i+1]
		}
	}
	return nil
}

// itemOf returns the item i of a list, or nil.
func itemOf(node *yaml.Node, i int) *yaml.Node {
	if node == nil || node.Kind != yaml.SequenceNode || i >= len(node.Content) {
		return nil
	}
	return node.Content[i]
}

// locateRefusal turns an error of the typed decoder into a refusal that quotes nothing. A refusal that this package
// made, of a whole node, is put at the path of the node. Any other refusal is a member of the container that has a
// member at the line of the first diagnostic.
func locateRefusal(root *yaml.Node, err error) *decodeError {
	var refusal *decodeError
	if errors.As(err, &refusal) {
		refusal.path, _ = locateNode(root, refusal.line, refusal.column)
		return refusal
	}
	text := err.Error()
	if typed := (*yaml.TypeError)(nil); errors.As(err, &typed) && len(typed.Errors) > 0 {
		text = typed.Errors[0]
	}
	line := lineIn(text)
	path, _ := locateMember(root, line)
	return &decodeError{line: line, column: 0, path: path, message: memberRefusal}
}

// lineIn reads the number after the first "line " of text, and no other word of it. It is 0 when there is none.
func lineIn(text string) int {
	const (
		maxDigits = 9
		decimal   = 10
	)
	_, after, ok := strings.Cut(text, "line ")
	if !ok {
		return 0
	}
	line := 0
	for i := 0; i < len(after) && i < maxDigits && after[i] >= '0' && after[i] <= '9'; i++ {
		line = line*decimal + int(after[i]-'0')
	}
	return line
}

func isContainer(node *yaml.Node) bool {
	return node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode
}

// locateNode returns the path of the first container of the file that begins at line and column.
func locateNode(node *yaml.Node, line, column int) ([]pathPart, bool) {
	if node.Line == line && node.Column == column && isContainer(node) {
		return nil, true
	}
	for i, child := range node.Content {
		if !isContainer(child) {
			continue
		}
		if path, ok := locateNode(child, line, column); ok {
			return append([]pathPart{partOf(node, i)}, path...), true
		}
	}
	return nil, false
}

// locateMember returns the path of the deepest container of the file that has a member at line: a key or a plain value
// of a mapping, or an item of a list that is not itself a container.
func locateMember(node *yaml.Node, line int) ([]pathPart, bool) {
	for i, child := range node.Content {
		if !isContainer(child) {
			continue
		}
		if path, ok := locateMember(child, line); ok {
			return append([]pathPart{partOf(node, i)}, path...), true
		}
	}
	for _, child := range node.Content {
		if child.Line == line && !isContainer(child) {
			return nil, true
		}
	}
	return nil, false
}
