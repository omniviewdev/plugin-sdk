package contract_test

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

func TestDescribeExampleRoundTrips(t *testing.T) {
	data, err := os.ReadFile("../../schema/contract/describe/examples/backend.json")
	require.NoError(t, err)
	got, err := contract.ParseDescribe(data)
	require.NoError(t, err)
	require.Equal(t, contract.DescribeFormat, got.Format)
	out, err := contract.MarshalDescribe(got)
	require.NoError(t, err)
	require.Equal(t, string(data), string(out))

	empty, err := contract.MarshalDescribe(contract.Describe{Format: contract.DescribeFormat, ID: "a"})
	require.NoError(t, err)
	require.NotContains(t, string(empty), "null")
	_, err = contract.ParseDescribe(empty)
	require.NoError(t, err)
}

func TestDescribeReaderIsBoundedAndValueFree(t *testing.T) {
	const canary = "c4n4ry Secret"
	document := func(edit func(d map[string]any)) []byte {
		d := map[string]any{
			"format": contract.DescribeFormat, "id": "example", "capabilities": []any{"resource"},
			"traits": map[string]any{"resource": []any{"health"}},
		}
		edit(d)
		out, err := json.Marshal(d)
		require.NoError(t, err)
		return out
	}
	_, err := contract.ParseDescribe(document(func(map[string]any) {}))
	require.NoError(t, err, "the unchanged document")
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = "a" + strconv.Itoa(i)
		}
		return out
	}
	cases := map[string][]byte{
		"an unknown member": document(func(d map[string]any) { d[canary] = true }),
		"no capabilities":   document(func(d map[string]any) { delete(d, "capabilities") }),
		"another format":    document(func(d map[string]any) { d["format"] = canary }),
		"an id":             document(func(d map[string]any) { d["id"] = canary }),
		"a capability":      document(func(d map[string]any) { d["capabilities"] = []any{canary} }),
		"a wrong closing delimiter": []byte(
			`{"format":"` + contract.DescribeFormat + `","id":"a","capabilities":["c"}]}`),
		"a capability twice": document(func(d map[string]any) {
			d["capabilities"] = []any{"resource", "resource"}
		}),
		"too many capabilities": document(func(d map[string]any) { d["capabilities"] = many(65) }),
		"a trait":               document(func(d map[string]any) { d["traits"] = map[string]any{"resource": []any{canary}} }),
		"too many traits":       document(func(d map[string]any) { d["traits"] = map[string]any{"resource": many(257)} }),
		"two documents":         append(document(func(map[string]any) {}), `{"a":"`+canary+`"}`...),
		"over size": document(func(d map[string]any) {
			d["id"] = strings.Repeat("a", contract.MaxDescribeBytes)
		}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			got, refused := contract.ParseDescribe(data)
			require.Error(t, refused)
			require.NotContains(t, refused.Error(), "c4n4ry")
			require.Contains(t, refused.Error(), "contract: ", "a sentence of this package, not the decoder's")
			require.Empty(t, got.Format)
		})
	}
}
