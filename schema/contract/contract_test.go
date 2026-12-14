package contract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

var formats = []string{"index", "facts", "verify-report"}

func compile(t *testing.T, format string) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(format, "v1.json"))
	require.NoError(t, err)
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	location := "https://omniview.dev/schema/contract/" + format + "/v1.json"
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, document))
	schema, err := compiler.Compile(location)
	require.NoError(t, err)
	return schema
}

func load(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var document map[string]any
	require.NoError(t, json.Unmarshal(data, &document))
	return document
}

func TestExamplesValidate(t *testing.T) {
	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			schema := compile(t, format)
			examples, err := filepath.Glob(filepath.Join(format, "examples", "*.json"))
			require.NoError(t, err)
			require.NotEmpty(t, examples)
			for _, example := range examples {
				require.NoError(t, schema.Validate(load(t, example)), example)
			}
		})
	}
}

// first returns the first element of the array stored under key.
func first(document map[string]any, key string) map[string]any {
	return document[key].([]any)[0].(map[string]any)
}

func TestSchemasRefuse(t *testing.T) {
	cases := []struct {
		name    string
		example string
		mutate  func(map[string]any)
	}{
		{"index: other format", "index/examples/host.json", func(d map[string]any) { d["format"] = "omniview.contract-index/v2" }},
		{"index: surface id without a major", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["id"] = "host/kit" }},
		{"index: item without since", "index/examples/host.json", func(d map[string]any) {
			delete(first(first(d, "surfaces"), "items"), "since")
		}},
		{"index: negative revision", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["revision"] = -1 }},
		{"index: unknown direction", "index/examples/host.json", func(d map[string]any) { first(d, "surfaces")["direction"] = "sideways" }},
		{"index: build without commit", "index/examples/host.json", func(d map[string]any) { delete(d["build"].(map[string]any), "commit") }},
		{"facts: other format", "facts/examples/backend-and-ui.json", func(d map[string]any) { d["format"] = "omniview.plugin-facts/v2" }},
		{"facts: uses entry without required", "facts/examples/backend-and-ui.json", func(d map[string]any) { delete(first(d, "uses"), "required") }},
		{"facts: unknown field", "facts/examples/backend-and-ui.json", func(d map[string]any) { d["minIdeVersion"] = "0.30.0" }},
		{"facts: short binary hash", "facts/examples/backend-and-ui.json", func(d map[string]any) { first(d, "binaries")["sha256"] = "abc" }},
		{"facts: duplicate item", "facts/examples/backend-and-ui.json", func(d map[string]any) {
			first(d, "uses")["items"] = []any{"op:ancillary.describe", "op:ancillary.describe"}
		}},
		{"report: unknown verdict", "verify-report/examples/fail.json", func(d map[string]any) { d["verdict"] = "incompatible" }},
		{"report: tier out of range", "verify-report/examples/fail.json", func(d map[string]any) { d["tier"] = 4 }},
		{"report: rule id", "verify-report/examples/fail.json", func(d map[string]any) { first(d, "findings")["rule"] = "surface-missing" }},
		{"report: finding without message", "verify-report/examples/fail.json", func(d map[string]any) { delete(first(d, "findings"), "message") }},
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			format := filepath.Dir(c.example)
			format = filepath.Dir(format)
			schema, ok := schemas[format]
			if !ok {
				schema = compile(t, format)
				schemas[format] = schema
			}
			document := load(t, c.example)
			require.NoError(t, schema.Validate(document), "the unmutated example must be valid")
			c.mutate(document)
			require.Error(t, schema.Validate(document))
		})
	}
}
