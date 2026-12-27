package cli_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"
)

// document is standard output as the one JSON document that it is, held to the published schema.
func document(t *testing.T, schemaFile, out string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(schemaFile)
	require.NoError(t, err)
	var schema any
	require.NoError(t, json.Unmarshal(data, &schema))
	const location = "https://omniview.dev/schema/contract/check-report/v1.json"
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, schema))
	compiled, err := compiler.Compile(location)
	require.NoError(t, err)

	decoder := json.NewDecoder(strings.NewReader(out))
	var report map[string]any
	require.NoError(t, decoder.Decode(&report), out)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF, "one document: "+out)
	require.NoError(t, compiled.Validate(report), out)
	return report
}

func TestCheckSaysAllThatItFindsInOneDocument(t *testing.T) {
	schema, err := filepath.Abs("../../../schema/contract/check-report/v1.json")
	require.NoError(t, err)
	t.Chdir(t.TempDir())
	status, _, diagnostics := run(t, "new", "notes", "--no-install")
	require.Zero(t, status, diagnostics)

	// No lockfile yet: the template ships none, so --no-install leaves the plugin with one error.
	status, out, diagnostics := run(t, "check", "notes", "--quick", "--format", "json")
	require.Equal(t, 1, status, diagnostics)
	require.Empty(t, diagnostics)
	report := document(t, schema, out)
	require.Equal(t, "fail", report["verdict"])
	require.Contains(t, out, `"rule": "ui.lock"`)

	require.NoError(t, os.WriteFile("notes/ui/pnpm-lock.yaml", []byte("lockfileVersion: '9.0'\n"), 0o600))
	status, out, diagnostics = run(t, "check", "notes", "--quick", "--format", "json")
	require.Zero(t, status, diagnostics)
	report = document(t, schema, out)
	require.Equal(t, "unverified", report["verdict"])
	require.Equal(t, []any{"offers (--quick builds no UI)"}, report["notCompared"])
	_, out, _ = run(t, "check", "notes", "--quick")
	require.Regexp(t, `(?m)^not compared: offers \(--quick builds no UI\)$`, out)

	status, out, _ = run(t, "check", "notes", "--quick", "--publish", "--format", "json")
	require.Equal(t, 1, status)
	require.Equal(t, "fail", document(t, schema, out)["verdict"])

	// A folder that is not there, and one whose manifest does not load, are reports too.
	for _, folder := range []string{"nowhere", t.TempDir()} {
		status, out, _ = run(t, "check", folder, "--format", "json")
		require.Equal(t, 1, status)
		require.Equal(t, "fail", document(t, schema, out)["verdict"])
	}
}

func TestCheckWritesALineForEachFindingWithWhatToDo(t *testing.T) {
	t.Chdir(t.TempDir())
	status, _, diagnostics := run(t, "new", "notes", "--no-install")
	require.Zero(t, status, diagnostics)
	manifest, err := os.ReadFile("notes/plugin.yaml")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile("notes/plugin.yaml", append(manifest, "descripton: x\n"...), 0o600))

	status, out, diagnostics := run(t, "check", "notes", "--quick")
	require.Equal(t, 1, status, diagnostics)
	require.Contains(t, out, `error manifest.invalid: unknown key "descripton"`)
	require.Regexp(t, `(?m)^plugin\.yaml:\d+: error manifest\.invalid: .+ Fix: .+$`, out)
	require.Regexp(t, `(?m)^fail · \d+ errors?, \d+ warnings?`, out)
}

func TestCheckRefusesAFormatItDoesNotHave(t *testing.T) {
	status, out, diagnostics := run(t, "check", "--format", "yaml")
	require.Equal(t, 2, status)
	require.Empty(t, out)
	require.Contains(t, diagnostics, "--format")
}
