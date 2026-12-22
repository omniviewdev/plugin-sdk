package celprofile_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The pointer to a value is built only for a refusal: a long key above many values is not copied for each of
// them. The bound is far from both: a copy for each value is 64 MiB.
func TestToCELDoesNotCopyThePathOfEveryValue(t *testing.T) {
	const keyBytes, elements = 1 << 16, 1000
	list := make([]resourcev2.Value, elements)
	for i := range list {
		list[i] = resourcev2.Value{Kind: "null"}
	}
	key := strings.Repeat("k", keyBytes)
	value := object(map[string]resourcev2.Value{key: {Kind: "list", List: list}})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := celprofile.ToCEL(value)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20))
}
