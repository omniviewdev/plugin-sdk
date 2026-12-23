package pack

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Stamping writes another version or id into a packed file. A file in which nothing differs keeps its source bytes.

// stampManifest writes version and id, where set and different, into the top-level keys of a manifest.
func stampManifest(data []byte, version, id string) ([]byte, error) {
	return rewriteYAML(data, func(document *yaml.Node) bool {
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			return false
		}
		changed := false
		members := document.Content[0].Content
		for i := 0; i+1 < len(members); i += 2 {
			value := ""
			switch members[i].Value {
			case "version":
				value = version
			case "id":
				value = id
			}
			if value != "" && members[i+1].Value != value {
				members[i+1].SetString(value)
				changed = true
			}
		}
		return changed
	})
}

// stampChecks moves the id of each check of a pack from one owner's prefix to another's. No member of the format names
// a check of a pack by its id.
func stampChecks(data []byte, from, to string) ([]byte, error) {
	return rewriteYAML(data, func(document *yaml.Node) bool {
		if len(document.Content) != 1 {
			return false
		}
		changed := false
		for _, check := range member(document.Content[0], "checks").Content {
			id := member(check, "id")
			if rest, found := strings.CutPrefix(id.Value, from); found {
				id.Value = to + rest
				changed = true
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

// stampVisualPack moves the id of a visual pack from one owner's prefix to another's, and changes no other byte. A
// document that is not an object is returned as it is, for its validator to refuse.
func stampVisualPack(data []byte, from, to string) ([]byte, error) {
	id, start, end := topLevelID(data)
	rest, found := strings.CutPrefix(id, from)
	if !found {
		return data, nil
	}
	moved, err := json.Marshal(to + rest)
	if err != nil {
		return nil, err
	}
	return slices.Concat(data[:start], moved, data[end:]), nil
}

// topLevelID is the text of the id member of a JSON object and the bytes that hold it, or "" when there is none.
func topLevelID(data []byte) (string, int, int) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return "", 0, 0
	}
	for decoder.More() {
		key, err := decoder.Token()
		var raw json.RawMessage
		if err != nil || decoder.Decode(&raw) != nil {
			break
		}
		var id string
		if key == "id" && json.Unmarshal(raw, &id) == nil {
			end := int(decoder.InputOffset())
			return id, end - len(raw), end
		}
	}
	return "", 0, 0
}
