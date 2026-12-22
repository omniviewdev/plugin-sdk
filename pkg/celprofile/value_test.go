package celprofile_test

import (
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func object(fields map[string]resourcev2.Value) resourcev2.Value {
	return resourcev2.Value{Kind: "map", Map: fields}
}

func TestToCEL(t *testing.T) {
	v, err := celprofile.ToCEL(object(map[string]resourcev2.Value{
		"t": {Kind: "timestamp", Timestamp: "2026-11-01T00:00:00Z"},
		"u": {Kind: "uint64", Uint: "18446744073709551615"},
		"d": {Kind: "double", Double: 1.5},
		"n": {Kind: "null"},
		"l": {Kind: "list", List: []resourcev2.Value{{Kind: "int64", Int: "-2"}, {Kind: "string", String: "a"}}},
		"b": {Kind: "bool", Bool: true},
	}))
	require.NoError(t, err)

	env := checkedEnv(t, cel.Variable("resource", cel.DynType))
	ast, issues := env.Compile(`resource.t == timestamp("2026-11-01T00:00:00Z") && resource.u == 18446744073709551615u` +
		` && resource.d == 1.5 && resource.n == null && resource.l == [-2, "a"] && resource.b`)
	require.NoError(t, issues.Err())
	program, err := env.Program(ast)
	require.NoError(t, err)
	out, _, err := program.Eval(map[string]any{"resource": v})
	require.NoError(t, err)
	require.Equal(t, types.True, out)

	_, err = celprofile.ToCEL(object(map[string]resourcev2.Value{
		"x/~": object(map[string]resourcev2.Value{"y": {Kind: "int64", Int: "nope"}}),
	}))
	requireRefusal(t, "INVALID_REQUEST", "invalid int64 value at pointer '/x~1~0/y'", err)

	_, err = celprofile.ToCEL(resourcev2.Value{Kind: "bogus"})
	requireRefusal(t, "INVALID_REQUEST", `unknown value kind "bogus" at pointer ''`, err)
}
