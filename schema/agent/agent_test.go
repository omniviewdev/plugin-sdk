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
	skill, evals := reflect.TypeFor[agent.Skill](), reflect.TypeFor[agent.Evals]()
	table := manifestschema.NewTable(reflect.TypeFor[agent.Prompt](), skill, evals)
	data, err := manifestschema.Generate(table, manifestschema.Options{
		ID:    schemaID,
		Title: "Omniview agent pack",
		Description: "The root describes the front matter of a prompt file under agent/prompts/; #/$defs/Skill " +
			"the front matter of a skill's SKILL.md; #/$defs/Evals a skill's evals/evals.json. Generated from " +
			"the key tables of agent.Prompt, agent.Skill and agent.Evals. The loader also checks names, bounds, " +
			"kinds, uses, the body and evals.json as strict JSON, which this schema does not.",
		Defs: []reflect.Type{skill, evals},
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

// compile compiles the schema at fragment: "" for the prompt, or a $defs
// pointer.
func compile(t *testing.T, fragment string) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(schemaID, document))
	schema, err := compiler.Compile(schemaID + fragment)
	require.NoError(t, err)
	return schema
}

const (
	skillFragment = "#/$defs/Skill"
	evalsFragment = "#/$defs/Evals"
)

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

// TestSchemaNeverRefusesWhatTheLoaderAccepts covers every prompt, skill and
// evals.json of the valid fixture, which pkg/agent's tests load without a
// finding.
func TestSchemaNeverRefusesWhatTheLoaderAccepts(t *testing.T) {
	valid := filepath.Join("..", "..", "pkg", "agent", "testdata", "valid", "agent")
	for _, tc := range []struct {
		glob, fragment string
		document       func(t *testing.T, text string) []byte
	}{
		{"prompts/*.prompt.md", "", frontMatter},
		{"skills/*/SKILL.md", skillFragment, frontMatter},
		{"skills/*/evals/evals.json", evalsFragment, func(_ *testing.T, text string) []byte { return []byte(text) }},
	} {
		schema := compile(t, tc.fragment)
		paths, err := filepath.Glob(filepath.Join(valid, filepath.FromSlash(tc.glob)))
		require.NoError(t, err)
		require.NotEmpty(t, paths, tc.glob)
		for _, p := range paths {
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			require.NoError(t, validate(t, schema, tc.document(t, string(data))), p)
		}
	}
}

// TestSchemaRefusesUnknownKeys: an unknown key fails in both, so an editor
// shows the typo.
func TestSchemaRefusesUnknownKeys(t *testing.T) {
	for _, tc := range []struct {
		name, fragment, text string
	}{
		{"prompt", "", "name: explain\ncolour: red\n"},
		{"argument", "", "name: explain\narguments:\n  - name: widget\n    kind: text\n    colour: red\n"},
		{"skill", skillFragment, "name: crash-loop\ncolour: red\n"},
		{"use", skillFragment, "name: crash-loop\nuses:\n  w: {url: x}\n"},
		{"evals", evalsFragment, `{"skill_name": "crash-loop", "model": "x"}`},
		{"case", evalsFragment, `{"evals": [{"id": 1, "weight": 2}]}`},
	} {
		require.Error(t, validate(t, compile(t, tc.fragment), []byte(tc.text)), tc.name)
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
	require.Equal(t, 6, count, "the prompt, its argument, the skill, a use, evals.json and a case")
}
