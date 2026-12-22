package contract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The committed index validates against the format schema that the host and the SDK share.
func TestEmbeddedIndexValidatesAgainstTheSchema(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(moduleRoot(t), "schema", "contract", "index", "v1.json"))
	require.NoError(t, err)
	var schemaDocument any
	require.NoError(t, json.Unmarshal(data, &schemaDocument))
	const location = "https://omniview.dev/schema/contract/index/v1.json"
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, schemaDocument))
	schema, err := compiler.Compile(location)
	require.NoError(t, err)

	var index any
	require.NoError(t, json.Unmarshal([]byte(contract.EmbeddedIndex()), &index))
	require.NoError(t, schema.Validate(index))
}

// The index is bounded by bytes, not by time: it stays well under the limit that a reader enforces before decoding.
func TestEmbeddedIndexIsUnderTheLimit(t *testing.T) {
	require.Equal(t, 256<<10, contract.MaxIndexBytes)
	require.Less(t, len(contract.EmbeddedIndex()), contract.MaxIndexBytes)
}

// The index holds one snapshot for each row of the table, in table order, owned by the SDK and with no commit, and it
// is what MarshalIndex writes for what ParseIndex reads.
func TestEmbeddedIndexHoldsTheTable(t *testing.T) {
	index, err := contract.ParseIndex([]byte(contract.EmbeddedIndex()))
	require.NoError(t, err)
	require.Equal(t, contract.IndexFormat, index.Format)
	require.Equal(t, contract.IndexOwnerSDK, index.Build.Owner)
	require.NotEmpty(t, index.Build.Version)
	require.Empty(t, index.Build.Commit, "a commit cannot hold its own hash")

	table := contract.Surfaces()
	require.Len(t, index.Surfaces, len(table))
	for i, surface := range table {
		got := index.Surfaces[i]
		require.Equal(t, surface.ID, got.ID)
		require.Equal(t, surface.Native, got.Native)
		require.Equal(t, surface.Kind, got.Kind)
		require.Equal(t, surface.Direction, got.Direction)
	}

	again, err := contract.MarshalIndex(index)
	require.NoError(t, err)
	require.Equal(t, contract.EmbeddedIndex(), string(again))
}

func TestParseRefusesWhatItShouldNot(t *testing.T) {
	const head = `{"format":"omniview.contract-index/v1","build":{"owner":"sdk","version":"dev"},"surfaces":[]}`
	_, err := contract.ParseIndex([]byte(head))
	require.NoError(t, err)

	_, err = contract.ParseIndex([]byte(strings.Replace(head, "/v1", "/v2", 1)))
	require.ErrorContains(t, err, "format")
	_, err = contract.ParseIndex([]byte(strings.Replace(head, `"surfaces"`, `"extra":1,"surfaces"`, 1)))
	require.ErrorContains(t, err, "unknown field")
	_, err = contract.ParseIndex([]byte(head + head))
	require.ErrorContains(t, err, "more than one value")

	huge := []byte(head + strings.Repeat(" ", contract.MaxIndexBytes))
	_, err = contract.ParseIndex(huge)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	_, err = contract.ParseSnapshot(huge)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
}

func TestSnapshotFileIsOneToOneWithTheID(t *testing.T) {
	seen := map[string]string{}
	for _, surface := range contract.Surfaces() {
		name := contract.SnapshotFile(surface.ID)
		require.NotContains(t, name, "/")
		require.Empty(t, seen[name], "%s and %s share a file", surface.ID, seen[name])
		seen[name] = surface.ID
	}
	require.Equal(t, "sdk__resource@5.json", contract.SnapshotFile("sdk/resource@5"))
}
