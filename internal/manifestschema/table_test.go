package manifestschema //nolint:testpackage // Check the walk's node count rather than timing it.

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCheckErrorCarriesTheLine(t *testing.T) {
	type manifest struct {
		Name string `yaml:"name"`
	}
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte("name: x\n\ncolour: red\n"), &doc))
	_, err := NewTable(reflect.TypeFor[manifest]()).Check(doc.Content[0])
	require.EqualError(t, err, `line 3: unknown key "colour" (at colour)`)
	require.ErrorIs(t, err, ErrUnknownKey)
	var nodeErr *NodeError
	require.ErrorAs(t, err, &nodeErr)
	require.Equal(t, 3, nodeErr.Line)
}

func TestWalkStopsAtFirstAlias(t *testing.T) {
	// A valid alias requires a preceding anchor. Parse the whole stream but walk
	// the second item, so rejecting the anchor cannot mask an alias expansion.
	const size = 10 << 20
	name := strings.Repeat("a", 512)
	var text strings.Builder
	text.Grow(size + 1024)
	text.WriteString("- &" + name + " [private]\n- tags: [[")
	for text.Len() < size {
		text.WriteString("*")
		text.WriteString(name)
		text.WriteString(",")
	}
	text.WriteString("]]\n")
	var doc yaml.Node
	require.NoError(t, yaml.NewDecoder(strings.NewReader(text.String())).Decode(&doc))
	type manifest struct {
		Tags [][]string `yaml:"tags"`
	}
	table := NewTable(reflect.TypeFor[manifest]())
	w := walker{table: table}
	err := w.value(doc.Content[0].Content[1], table.root)
	require.EqualError(t, err, "line 2: YAML aliases are not allowed (at tags[0][0])")
	require.Equal(t, 5, w.nodes, "root, key, two sequences and the first alias")
}
