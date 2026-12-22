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
	require.ErrorContains(t, err, "not one the format names")
	_, err = contract.ParseIndex([]byte(head + head))
	require.ErrorContains(t, err, "more than one value")

	huge := []byte(head + strings.Repeat(" ", contract.MaxIndexBytes))
	_, err = contract.ParseIndex(huge)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	_, err = contract.ParseSnapshot(append(huge, make([]byte, contract.MaxSnapshotBytes-contract.MaxIndexBytes)...))
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
}

// The readers are exact: a member is spelled as the format spells it, a member is there once, and the document is one
// value and then its end. encoding/json alone accepts a member in any case, the last of two equal members, and a
// closing bracket after the value.
func TestReadersAreExact(t *testing.T) {
	const snapshot = `{"id":"sdk/capabilities@1","native":"CapabilitiesMajor","revision":0,"kind":["enum"],` +
		`"direction":"produced","items":[{"key":"capability:a","since":0}]}`
	const index = `{"format":"omniview.contract-index/v1","build":{"owner":"sdk","version":"dev"},` +
		`"surfaces":[` + snapshot + `]}`
	_, err := contract.ParseSnapshot([]byte(snapshot))
	require.NoError(t, err)
	_, err = contract.ParseIndex([]byte(index))
	require.NoError(t, err)

	bad := map[string]struct {
		from, to string
	}{
		"duplicate member":            {`"revision":0,`, `"revision":0,"revision":1,`},
		"duplicate member of an item": {`"since":0}`, `"since":0,"since":1}`},
		"member in another case":      {`"items"`, `"Items"`},
		"upper case member":           {`"id"`, `"ID"`},
		"item member in another case": {`"key"`, `"KEY"`},
		"trailing bracket":            {`]}`, `]}]`},
		"trailing brace":              {`]}`, `]}}`},
		"trailing garbage":            {`]}`, `]} x`},
		"second value":                {`]}`, `]}{}`},
	}
	for name, change := range bad {
		t.Run("snapshot "+name, func(t *testing.T) {
			_, parseErr := contract.ParseSnapshot([]byte(strings.Replace(snapshot, change.from, change.to, 1)))
			require.Error(t, parseErr)
		})
		t.Run("index "+name, func(t *testing.T) {
			_, parseErr := contract.ParseIndex([]byte(strings.Replace(index, change.from, change.to, 1)))
			require.Error(t, parseErr)
		})
	}

	for name, change := range map[string]struct{ from, to string }{
		"duplicate build":        {`"surfaces"`, `"build":{},"surfaces"`},
		"duplicate build member": {`"version":"dev"`, `"version":"dev","version":"x"`},
		"format in upper case":   {`"format"`, `"Format"`},
		"build in upper case":    {`"build"`, `"BUILD"`},
		"trailing bracket":       {`}]}`, `}]}]`},
	} {
		t.Run("index only "+name, func(t *testing.T) {
			_, parseErr := contract.ParseIndex([]byte(strings.Replace(index, change.from, change.to, 1)))
			require.Error(t, parseErr)
		})
	}

	// Space around the value is not a second value.
	_, err = contract.ParseIndex([]byte("\n" + index + "\n\n"))
	require.NoError(t, err)
}

// A snapshot file holds every item; the index holds the structural ones, so that it stays under its limit however many
// fields the protos grow. The detail of a field, an enum value, a reservation and a JSON property is the snapshot's.
func TestIndexHoldsNoDetail(t *testing.T) {
	for key, detail := range map[string]bool{
		"field:omniview.x.v1.M.f=1:singular:string": true,
		"value:omniview.x.v1.E.V=0":                 true,
		"reserved:omniview.x.v1.M:number=3":         true,
		"prop:pkg.T.name:string":                    true,
		"member:DataTableProps.columns":             true,
		"export:DataTable":                          false,
		"member":                                    false,
		"rpc:omniview.x.v1.S.M:a->b":                false,
		"message:omniview.x.v1.M":                   false,
		"enum:omniview.x.v1.E":                      false,
		"trait:watch":                               false,
		"capability:log":                            false,
		"key:id":                                    false,
		"fieldset:x":                                false,
	} {
		require.Equal(t, detail, contract.IsDetail(key), key)
	}

	index, err := contract.ParseIndex([]byte(contract.EmbeddedIndex()))
	require.NoError(t, err)
	var items int
	for _, surface := range index.Surfaces {
		for _, item := range surface.Items {
			items++
			require.False(t, contract.IsDetail(item.Key), "%s: %s", surface.ID, item.Key)
		}
	}
	require.Positive(t, items)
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
