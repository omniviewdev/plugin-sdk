package pack

import (
	"bytes"
	"encoding/json"
	"strings"

	"gopkg.in/yaml.v3"
)

// Stamping writes another version or id into a packed file. A file in which nothing differs keeps its source bytes.

// stampManifest writes version and id, where set and different, into the top-level keys of a manifest. A manifest with
// no version is given the key, as a host does at install.
func stampManifest(data []byte, version, id string) ([]byte, error) {
	return rewriteYAML(data, func(document *yaml.Node) bool {
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			return false
		}
		changed := false
		mapping := document.Content[0]
		for key, value := range map[string]string{"id": id, "version": version} {
			held := member(mapping, key)
			if value == "" || held.Value == value {
				continue
			}
			changed = true
			if held.Kind != 0 {
				held.SetString(value)
				continue
			}
			var name, text yaml.Node
			name.SetString(key)
			text.SetString(value)
			mapping.Content = append(mapping.Content, &name, &text)
		}
		return changed
	})
}

// stampChecks moves what a check pack says of its own plugin from one id to another: the ids of its checks, the check
// ids that a binding of findings filters by, and the plugin of each action of a fix and of its rollback. A target keeps
// its provider, which names resources and not the plugin's install.
func stampChecks(data []byte, from, to string) ([]byte, error) {
	return rewriteYAML(data, func(document *yaml.Node) bool {
		if len(document.Content) != 1 {
			return false
		}
		changed := false
		checkID := func(id *yaml.Node) {
			if rest, found := strings.CutPrefix(id.Value, from+"/"); found {
				id.Value, changed = to+"/"+rest, true
			}
		}
		plugin := func(action *yaml.Node) {
			if id := member(action, "plugin"); id.Value == from {
				id.Value, changed = to, true
			}
		}
		for _, check := range member(document.Content[0], "checks").Content {
			checkID(member(check, "id"))
			bindings := member(check, "bind").Content
			for i := 1; i < len(bindings); i += 2 {
				for _, id := range member(member(bindings[i], "findings"), "checks").Content {
					checkID(id)
				}
			}
			for _, fix := range member(check, "fixes").Content {
				plugin(member(fix, "action"))
				plugin(member(member(fix, "rollback"), "action"))
			}
		}
		return changed
	})
}

// member is the value of a mapping's key, or an empty node when the node is no mapping or has no such key.
func member(node *yaml.Node, key string) *yaml.Node {
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == key {
				return node.Content[i+1]
			}
		}
	}
	return &yaml.Node{}
}

// rewriteYAML encodes a document again when edit changes it. A file that is not one YAML document is returned as it
// is, for its validator to refuse.
func rewriteYAML(data []byte, edit func(*yaml.Node) bool) ([]byte, error) {
	var document yaml.Node
	if !readable(data, &document) || !edit(&document) {
		return data, nil
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(yamlIndent)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

const yamlIndent = 2

func readable(data []byte, document *yaml.Node) bool { return yaml.Unmarshal(data, document) == nil }

// stampVisualPack moves the id of a visual pack from one plugin id to another, and what its graph section holds as the
// plugin's own: the providers its hints target under the old id, its relation types, and the facts its selectors name.
// A host drops a whole pack whose graph names another plugin's. Where resources keep a provider that is not the
// plugin's id, the moved hints match nothing; the pack loads. The targets of styles keep their provider. No other byte
// changes.
func stampVisualPack(data []byte, from, to string) []byte {
	prefixed := func(separator string) func(string) (string, bool) {
		return func(text string) (string, bool) {
			rest, found := strings.CutPrefix(text, from+separator)
			return to + separator + rest, found
		}
	}
	data = rewriteJSON(data, []string{"id"}, prefixed("/"))
	const graph, types, lenses, typ = "graph", "types", "lenses", "type"
	data = rewriteJSON(data, []string{graph, types, anyElement, "target", "provider"}, func(id string) (string, bool) {
		return to, id == from
	})
	for _, path := range [][]string{
		{graph, types, anyElement, "when", anyElement, "field"},
		{graph, "relations", anyElement, typ},
		{graph, lenses, anyElement, "relations", anyElement},
		{graph, lenses, anyElement, "groupBy", anyElement, typ},
		{graph, lenses, anyElement, "boundaries", anyElement, typ},
	} {
		data = rewriteJSON(data, path, prefixed("."))
	}
	return data
}

const anyElement = "*"

// rewriteJSON replaces the strings at path, where edit says so, and no other byte. A document that is not of the path's
// shape is returned as it is, for its validator to refuse.
func rewriteJSON(data []byte, path []string, edit func(string) (string, bool)) []byte {
	if len(path) == 0 {
		return rewriteString(data, edit)
	}
	var out []byte
	copied := 0
	for _, value := range valuesAt(data, path[0]) {
		start, end := value[0], value[1]
		//nolint:gosec // valuesAt gives offsets inside data, in order.
		out = append(append(out, data[copied:start]...), rewriteJSON(data[start:end], path[1:], edit)...)
		copied = end
	}
	if copied == 0 {
		return data
	}
	return append(out, data[copied:]...)
}

func rewriteString(data []byte, edit func(string) (string, bool)) []byte {
	var text string
	if json.Unmarshal(data, &text) != nil {
		return data
	}
	moved, changed := edit(text)
	if !changed {
		return data
	}
	quoted, err := json.Marshal(moved)
	if err != nil {
		return data
	}
	return quoted
}

// valuesAt is where the values that step leads to begin and end: the member of that name of an object, or for
// anyElement every element of an array. It is empty for a document of another shape.
func valuesAt(data []byte, step string) [][2]int {
	opening := json.Delim('{')
	if step == anyElement {
		opening = '['
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != opening {
		return nil
	}
	var found [][2]int
	for decoder.More() {
		follow := step == anyElement
		if !follow {
			key, err := decoder.Token()
			if err != nil {
				break
			}
			follow = key == step
		}
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			break
		}
		if follow {
			end := int(decoder.InputOffset())
			found = append(found, [2]int{end - len(raw), end})
		}
	}
	return found
}
