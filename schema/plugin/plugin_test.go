package plugin_test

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
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

//nolint:gochecknoglobals // A test flag.
var update = flag.Bool("update", false, "rewrite schema/plugin/v1.json from the manifest key table")

const schemaID = "https://omniview.dev/schema/plugin/v1.json"

func generate(t *testing.T) []byte {
	t.Helper()
	root := reflect.TypeFor[config.PluginMeta]()
	data, err := manifestschema.Generate(manifestschema.NewTable(root), manifestschema.Options{
		ID:    schemaID,
		Title: "Omniview plugin.yaml",
		Description: "The plugin manifest. Generated from the key table of config.PluginMeta. " +
			"The loader also checks ids, paths and cross-field rules that this schema does not.",
		Enums: []manifestschema.Enum{{Struct: root, Key: "capabilities", Values: capability.Names()}},
		// Retired keys whose empty form the loader reads: SDK v0.58.0 and earlier wrote
		// them on every serialisation (see config.retiredKeys). A value is refused.
		Tolerated: []manifestschema.Tolerated{
			{Struct: root, Key: "dependencies", Schema: `{"type":["array","null"],"maxItems":0}`},
			{Struct: root, Key: "components", Schema: `{"type":["object","null"],"properties":` +
				`{"resource":{"type":["array","null"],"maxItems":0}},"additionalProperties":false}`},
		},
	})
	require.NoError(t, err)
	return data
}

// TestSchemaIsCurrent fails when v1.json differs from what the key table
// generates. Run `go test ./schema/plugin -update` to rewrite it.
func TestSchemaIsCurrent(t *testing.T) {
	want := generate(t)
	if *update {
		require.NoError(t, os.WriteFile("v1.json", want, 0o644))
	}
	got, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got), "schema/plugin/v1.json is out of date: run go test ./schema/plugin -update")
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

// validate reads a manifest the way an editor does: YAML into plain JSON values.
func validate(t *testing.T, schema *jsonschema.Schema, manifest []byte) error {
	t.Helper()
	var value any
	require.NoError(t, yaml.Unmarshal(manifest, &value))
	wire, err := json.Marshal(value)
	require.NoError(t, err)
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
	require.NoError(t, err)
	return schema.Validate(instance)
}

func load(manifest []byte) error {
	var meta config.PluginMeta
	return meta.Load(bytes.NewReader(manifest))
}

func files(t *testing.T, patterns ...string) []string {
	t.Helper()
	var out []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		require.NoError(t, err)
		out = append(out, matches...)
	}
	require.NotEmpty(t, out)
	return out
}

// TestSchemaNeverRefusesWhatTheLoaderAccepts is the one promise of the schema.
func TestSchemaNeverRefusesWhatTheLoaderAccepts(t *testing.T) {
	schema := compile(t)
	corpus := files(t,
		"../../examples/*/plugin.yaml",
		"../../examples/themes/*/plugin.yaml",
		"testdata/accept/*.yaml",
	)
	for _, path := range corpus {
		t.Run(path, func(t *testing.T) {
			manifest, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, load(manifest), "the loader must accept a file of the accept corpus")
			require.NoError(t, validate(t, schema, manifest))
		})
	}
}

// TestSchemaRefusesWhatTheLoaderRefusesByKey: an unknown key, a retired key and
// an unknown capability fail in both, so an editor shows the typo.
func TestSchemaRefusesWhatTheLoaderRefusesByKey(t *testing.T) {
	schema := compile(t)
	for _, path := range files(t, "testdata/reject/*.yaml") {
		t.Run(path, func(t *testing.T) {
			manifest, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Error(t, load(manifest), "the loader must refuse a file of the reject corpus")
			require.Error(t, validate(t, schema, manifest))
		})
	}
}

// TestLoaderOnlyRefusals documents the direction that is not promised: the
// loader checks values and cross-field rules, and the schema accepts these.
func TestLoaderOnlyRefusals(t *testing.T) {
	schema := compile(t)
	for _, path := range files(t, "testdata/loader-only/*.yaml") {
		t.Run(path, func(t *testing.T) {
			manifest, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Error(t, load(manifest))
			require.NoError(t, validate(t, schema, manifest))
		})
	}
}

func TestSchemaEnumsAreTheCapabilityList(t *testing.T) {
	var document struct {
		Properties struct {
			Capabilities struct {
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"capabilities"`
		} `json:"properties"`
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &document))
	require.Equal(t, capability.Names(), document.Properties.Capabilities.Items.Enum)
	require.NotEmpty(t, document.Defs)
}

func TestEveryObjectRefusesUnknownProperties(t *testing.T) {
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	var walk func(any)
	count := 0
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			if properties, ok := node["properties"]; ok {
				_ = properties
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
	require.Greater(t, count, 5)
	require.True(t, strings.HasSuffix(string(data), "}\n"))
}
