package agent_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/agent"
)

//nolint:gochecknoglobals // A test flag.
var update = flag.Bool("update", false, "rewrite schema/agent/v1.json from the front matter key table")

const schemaID = "https://omniview.dev/schema/agent/v1.json"

func generate(t *testing.T) []byte {
	t.Helper()
	data, err := manifestschema.Generate(manifestschema.NewTable(reflect.TypeFor[agent.Prompt]()), manifestschema.Options{
		ID:    schemaID,
		Title: "Omniview agent prompt front matter",
		Description: "The front matter of a prompt file under agent/prompts/. Generated from the key table of " +
			"agent.Prompt. The loader also checks names, bounds, kinds and the body, which this schema does not.",
	})
	require.NoError(t, err)
	return data
}

// TestSchemaIsCurrent fails when v1.json differs from what the key table
// generates. Run `go test ./schema/agent -update` to rewrite it.
func TestSchemaIsCurrent(t *testing.T) {
	want := generate(t)
	if *update {
		require.NoError(t, os.WriteFile("v1.json", want, 0o644))
	}
	got, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got), "schema/agent/v1.json is out of date: run go test ./schema/agent -update")
}

func compile(t *testing.T) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(schemaID, document))
	schema, err := compiler.Compile(schemaID)
	require.NoError(t, err)
	return schema
}

// frontMatter returns the YAML between the fences at the top of a file.
func frontMatter(t *testing.T, text string) []byte {
	t.Helper()
	rest, ok := strings.CutPrefix(text, "---\n")
	require.True(t, ok)
	yamlText, _, ok := strings.Cut(rest, "\n---\n")
	require.True(t, ok)
	return []byte(yamlText)
}

// validate reads front matter the way an editor does: YAML into plain JSON values.
func validate(t *testing.T, schema *jsonschema.Schema, data []byte) error {
	t.Helper()
	var value any
	require.NoError(t, yaml.Unmarshal(data, &value))
	wire, err := json.Marshal(value)
	require.NoError(t, err)
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
	require.NoError(t, err)
	return schema.Validate(instance)
}

// TestSchemaNeverRefusesWhatTheLoaderAccepts covers every prompt of the valid
// fixture, which pkg/agent's tests load without a finding.
func TestSchemaNeverRefusesWhatTheLoaderAccepts(t *testing.T) {
	schema := compile(t)
	valid := filepath.Join("..", "..", "pkg", "agent", "testdata", "valid")
	paths, err := filepath.Glob(filepath.Join(valid, "agent", "prompts", "*.prompt.md"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, p := range paths {
		data, readErr := os.ReadFile(p)
		require.NoError(t, readErr)
		require.NoError(t, validate(t, schema, frontMatter(t, string(data))), p)
	}
}

// TestSchemaRefusesUnknownKeys: an unknown key fails in both, so an editor
// shows the typo.
func TestSchemaRefusesUnknownKeys(t *testing.T) {
	schema := compile(t)
	for name, text := range map[string]string{
		"top level": "name: explain\ncolour: red\n",
		"argument":  "name: explain\narguments:\n  - name: widget\n    kind: text\n    colour: red\n",
	} {
		require.Error(t, validate(t, schema, []byte(text)), name)
	}
}

func TestEveryObjectRefusesUnknownProperties(t *testing.T) {
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	count := 0
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			if _, ok := node["properties"]; ok {
				count++
				require.Equal(t, false, node["additionalProperties"])
			}
			for _, child := range node {
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	walk(document)
	require.Equal(t, 2, count, "the prompt and its argument")
}
