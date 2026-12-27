package view_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

//nolint:gochecknoglobals // A test flag.
var update = flag.Bool("update", false, "rewrite schema/view/v1.json from pkg/view")

// TestSchemaIsCurrent fails when v1.json differs from what pkg/view writes. Run `go test ./schema/view -update` to
// rewrite it.
func TestSchemaIsCurrent(t *testing.T) {
	want, err := view.Schema()
	require.NoError(t, err)
	if *update {
		require.NoError(t, os.WriteFile("v1.json", want, 0o644))
	}
	got, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, got), "schema/view/v1.json is out of date: run go test ./schema/view -update")
}

// validate reads a view the way an editor does: YAML into plain JSON values.
func validate(t *testing.T, schema *jsonschema.Schema, file string) error {
	t.Helper()
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	var value any
	require.NoError(t, yaml.Unmarshal(data, &value))
	wire, err := json.Marshal(value)
	require.NoError(t, err)
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
	require.NoError(t, err)
	return schema.Validate(instance)
}

func compile(t *testing.T) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile("v1.json")
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(view.SchemaID, document))
	schema, err := compiler.Compile(view.SchemaID)
	require.NoError(t, err)
	return schema
}

// The corpus of pkg/view, both ways: the schema takes every good file and refuses every bad one, but those that are
// named here, so that a new exception is a decision.
func TestSchemaAgainstTheCorpus(t *testing.T) {
	schema := compile(t)
	good, err := filepath.Glob(filepath.Join("..", "..", "pkg", "view", "testdata", "good", "*.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, good)
	for _, file := range good {
		t.Run(filepath.Base(file), func(t *testing.T) {
			require.NoError(t, validate(t, schema, file))
		})
	}
	// These are faults of how the YAML is written, which no schema sees. Every other bad file has a fault besides those
	// of uniqueness, words and UTF-16 units, which the schema refuses too.
	beyond := map[string]bool{
		// A plain word is a type beside a provider, which the schema does not tie together.
		"types.yaml":  true,
		"anchor.yaml": true, "duplicate-key.yaml": true, "merge.yaml": true, "not-yaml.yaml": true,
		"roles-word.yaml": true, "tag.yaml": true, "two-documents.yaml": true, "unknown-alias.yaml": true,
	}
	bad, err := filepath.Glob(filepath.Join("..", "..", "pkg", "view", "testdata", "bad", "*.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, bad)
	for _, file := range bad {
		name := filepath.Base(file)
		t.Run(name, func(t *testing.T) {
			if beyond[name] {
				return
			}
			require.Error(t, validate(t, schema, file))
		})
	}
}
