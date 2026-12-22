package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// retiredKey is one row of the retired-key table.
type retiredKey struct {
	// sentence says what became of the key. It names the key and never a value.
	sentence string
	// emptyForm reports whether a value is the empty form that released tools
	// wrote for the key, which the loader reads and ignores. It is nil for a
	// key no released tool wrote with an empty value: any value is refused.
	emptyForm func(*yaml.Node) bool
}

// retiredKeys maps a top-level plugin.yaml key that the manifest no longer has
// to its row. The strict decode consults it only for a top-level key the key
// table does not know, so a nested key of the same name
// (state_isolation.schema_version) is not affected.
//
// A key has an empty form when SDK v0.58.0 and earlier wrote it on every
// serialisation of a PluginMeta, so dev links, workspace archives and exported
// theme bundles already on disk carry it:
//
//   - dependencies and components had no omitempty tag, so they were written as
//     `dependencies: []` and `components: {resource: []}` even when unset.
//   - schema_version and sdk_protocol_version had omitempty and were written
//     only when set. Nothing wrote them empty, so no value is tolerated.
//   - theme was refused long before; it never had an empty form.
//
// Only that empty form is read. A value is refused with the sentence. This SDK
// never writes any of these keys.
//
//nolint:gochecknoglobals // Read-only table.
var retiredKeys = map[string]retiredKey{
	"theme":          {sentence: `plugin manifest key "theme" has been renamed to "accent"`},
	"schema_version": {sentence: `plugin manifest key "schema_version" was removed; delete it`},
	"sdk_protocol_version": {
		sentence: `plugin manifest key "sdk_protocol_version" was removed; the SDK sends the protocol it was built with`,
	},
	"dependencies": {
		sentence: `plugin manifest key "dependencies" was removed; ` +
			`declare a connection dependency under requires.connections`,
		emptyForm: emptyList,
	},
	"components": {
		sentence:  `plugin manifest key "components" was removed; contributions are declared by the plugin's UI build`,
		emptyForm: emptyComponents,
	},
}

// RetiredKey reports the sentence the loader gives for a top-level manifest key
// that was removed, and whether the key is one of them. A tool that reports a
// retired key without loading the manifest reads it here. The loader refuses
// the key when it has a value; see retiredKeys for the empty form it ignores.
func RetiredKey(key string) (string, bool) {
	row, ok := retiredKeys[key]
	return row.sentence, ok
}

// toleratedRetiredValue is the strict walk's hook: it reports whether a
// top-level key that the key table does not know is a retired key written
// with its empty form.
func toleratedRetiredValue(key string, value *yaml.Node) bool {
	row := retiredKeys[key]
	return row.emptyForm != nil && row.emptyForm(value)
}

// plainNode is a node with no alias, anchor or tag: the walk does not visit a
// value it skips, so the empty-form checks refuse these themselves.
func plainNode(node *yaml.Node) bool {
	return node.Kind != yaml.AliasNode && node.Anchor == "" && node.Style&yaml.TaggedStyle == 0
}

func nullNode(node *yaml.Node) bool {
	return plainNode(node) && node.Kind == yaml.ScalarNode && node.ShortTag() == "!!null"
}

// emptyList is `[]`, null or no value.
func emptyList(node *yaml.Node) bool {
	return nullNode(node) || (plainNode(node) && node.Kind == yaml.SequenceNode && len(node.Content) == 0)
}

// emptyComponents is `{resource: []}` as the old serialiser wrote it, and also
// `{}`, `{resource: null}`, null and no value.
func emptyComponents(node *yaml.Node) bool {
	if nullNode(node) {
		return true
	}
	if !plainNode(node) || node.Kind != yaml.MappingNode {
		return false
	}
	const keyAndValue = 2
	switch len(node.Content) {
	case 0:
		return true
	case keyAndValue:
		key := node.Content[0]
		return plainNode(key) && key.Kind == yaml.ScalarNode && key.ShortTag() == yamlStrTag &&
			key.Value == "resource" && emptyList(node.Content[1])
	default:
		return false
	}
}

// retiredKeyError names the retired key, its line and its path. root is the
// manifest's mapping node, which holds the key.
func retiredKeyError(root *yaml.Node, key, sentence string) error {
	line := 0
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			line = root.Content[i].Line
			break
		}
	}
	return &RetiredKeyError{Key: key, Line: line, Sentence: sentence}
}

// RetiredKeyError is the error of a manifest that has a retired top-level key with a value. A tool that reports the
// refusal reads the key, the line and the loader's sentence from it with errors.As, and never from the message.
type RetiredKeyError struct {
	Key      string
	Line     int
	Sentence string
}

func (e *RetiredKeyError) Error() string {
	return fmt.Sprintf("plugin.yaml: line %d: %s (at %s)", e.Line, e.Sentence, e.Key)
}

// RetiredKey is the refused key, its line and the loader's sentence for it.
func (e *RetiredKeyError) RetiredKey() (string, int, string) { return e.Key, e.Line, e.Sentence }
