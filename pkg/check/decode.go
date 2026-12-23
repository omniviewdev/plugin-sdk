package check

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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

// keyAndValue is the number of nodes that one member of a mapping takes in the tree of a file.
const keyAndValue = 2

// memberRefusal is the sentence for a file that the typed decoder refused after every rule of the shape of a pack had
// passed. The decoder's own diagnostics can quote the file, so only the line of the first one is read.
const memberRefusal = "a member is unknown, repeated or of the wrong type"

// DecodePack reads one pack from data, in YAML or in JSON, which is a form of YAML. It is the one reader of the pack
// files of a plugin, and the file is not trusted: it checks the size, the depth, the number of members, the kinds of
// node and the repeated keys before anything is allocated for a value, then checks every node against the type that it
// becomes. It refuses an alias, an anchor, an explicit tag, a merge key, a key that is not a string, a repeated key, a
// member that no type has, a node of the wrong kind, a number that is not an integer where an integer is wanted, a
// binding that does not declare exactly one kind and any text after the first document.
//
// The YAML tag ! with no name is not an explicit tag. The parser drops it, it stands for no type and it changes no
// value, so a file that has one is read as if it had none.
//
// A refusal names the line, and the field as a path of the names of the format, such as checks[2].target. A name that
// the file chose, such as the name of a binding, of a param or of an evidence, is shown as *, and so is a member that
// no type has. It never quotes a value, a name or a diagnostic of the file. DecodePack checks the form of a pack and
// no more: Validate checks what its members mean.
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
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return Pack{}, &decodeError{line: root.Line, message: "a check pack is a mapping"}
	}
	if err := checkBounds(&doc, 0); err != nil {
		return Pack{}, err
	}
	if err := checkPackShape(root); err != nil {
		return Pack{}, err
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var pack Pack
	if err := decoder.Decode(&pack); err != nil {
		return Pack{}, refusalOf(err)
	}
	var rest yaml.Node
	if err := decoder.Decode(&rest); !errors.Is(err, io.EOF) {
		return Pack{}, &decodeError{message: "a check pack must contain exactly one YAML document"}
	}
	return pack, nil
}

// decodeError is a refusal of a pack file. It names a line, and a path of the format, and never a name or a value that
// the file chose.
type decodeError struct {
	line    int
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

// ValueFreeProblem gives the path, line and sentence of the refusal, which hold nothing that the file chose.
func (e *decodeError) ValueFreeProblem() (string, int, string) {
	return renderPath(e.path), e.line, e.message
}

// within makes e a refusal of a member of the node that is being walked: it puts the step to the member first.
func (e *decodeError) within(part pathPart) *decodeError {
	e.path = append([]pathPart{part}, e.path...)
	return e
}

// pathPart is one step down a pack file: the name of a member, or the position in a list.
type pathPart struct {
	name    string
	index   int
	indexed bool
}

func memberPart(name string) pathPart { return pathPart{name: name, index: 0, indexed: false} }

func itemPart(i int) pathPart { return pathPart{name: "", index: i, indexed: true} }

// partOf returns the step from node to its child number i.
func partOf(node *yaml.Node, i int) pathPart {
	if node.Kind == yaml.MappingNode {
		return memberPart(node.Content[i&^1].Value)
	}
	return itemPart(i)
}

// checkBounds refuses a node that has an alias, an anchor, a tag, too many members or too much depth, and a mapping
// that has a key which is not a plain string, which also refuses a merge key, or a key that it has twice. It refuses a
// repeated key itself, so that the typed decoder never has to collect a diagnostic for each pair of equal keys. depth
// is the depth of node.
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
		return &decodeError{line: node.Line, path: nil, message: message}
	}
	var keys map[string]struct{}
	if node.Kind == yaml.MappingNode {
		keys = make(map[string]struct{}, len(node.Content)/keyAndValue)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%keyAndValue == 0 {
			// Only string keys, never YAML merge keys that could override a field.
			if child.ShortTag() != yamlStringTag {
				return &decodeError{line: child.Line, path: nil, message: "a key is not a plain string"}
			}
			if _, repeated := keys[child.Value]; repeated {
				return (&decodeError{line: child.Line, path: nil, message: "a member is repeated"}).
					within(memberPart(child.Value))
			}
			keys[child.Value] = struct{}{}
		}
		if refusal := checkBounds(child, depth+1); refusal != nil {
			if node.Kind == yaml.DocumentNode {
				return refusal
			}
			return refusal.within(partOf(node, i))
		}
	}
	return nil
}

// refusalOf turns an error of the typed decoder into a refusal that quotes nothing. Every rule of the shape of a pack
// has passed before the typed decoder runs, so this is a refusal that no rule foresaw: it names the line of the first
// diagnostic, and no more. The text of a diagnostic is not formatted for any but the first, since a decoder can collect
// as many as the file has members.
func refusalOf(err error) *decodeError {
	var refusal *decodeError
	if errors.As(err, &refusal) {
		return refusal
	}
	var typed *yaml.TypeError
	if errors.As(err, &typed) && len(typed.Errors) > 0 {
		return &decodeError{line: lineIn(typed.Errors[0]), path: nil, message: memberRefusal}
	}
	return &decodeError{line: lineIn(err.Error()), path: nil, message: memberRefusal}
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
