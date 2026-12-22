package celprofile

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The pointer to a value is built only for a refusal: a value that converts gives none, and a refused one gives
// its tokens from the value up, unescaped until the refusal becomes an error.
func TestThePointerToAValueIsBuiltFromARefusal(t *testing.T) {
	nested := func(leaf resourcev2.Value) resourcev2.Value {
		return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			"x/~": {Kind: "list", List: []resourcev2.Value{{Kind: "null"}, leaf}},
		}}
	}
	_, refused := toNative(nested(resourcev2.Value{Kind: "null"}))
	require.Nil(t, refused)

	_, refused = toNative(nested(resourcev2.Value{Kind: "int64", Int: "nope"}))
	require.NotNil(t, refused)
	require.Equal(t, []string{"1", "x/~"}, refused.path)
	require.ErrorContains(t, refused.err(), "invalid int64 value at pointer '/x~1~0/1'")
}

// BenchmarkToCELUnderALongKey converts many values under one long key, where a pointer for each would copy the
// key for each. No figure is recorded.
func BenchmarkToCELUnderALongKey(b *testing.B) {
	list := make([]resourcev2.Value, 1000)
	for i := range list {
		list[i] = resourcev2.Value{Kind: "null"}
	}
	value := resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
		strings.Repeat("k", 1<<16): {Kind: "list", List: list},
	}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ToCEL(value); err != nil {
			b.Fatal(err)
		}
	}
}
