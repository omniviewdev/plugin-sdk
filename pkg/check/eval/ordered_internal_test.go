package eval

import (
	"testing"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"github.com/stretchr/testify/require"
)

// counted is a map that says how often it is walked and how often it is sized.
type counted struct {
	traits.Mapper
	walked, sized *int
}

func (c counted) Iterator() traits.Iterator {
	*c.walked++
	return c.Mapper.Iterator()
}

func (c counted) AggregateSize(types.AggregateSizer) uint32 {
	*c.sized++
	return 7
}

// Memory tracking looks at the size of a map again and again: an ordered map gives the one that its map holds, without
// a walk, and it sorts its keys once however often it is walked.
func TestAnOrderedMapSortsOnceAndKeepsItsSize(t *testing.T) {
	var walked, sized int
	m := orderedOf(counted{
		Mapper: types.NewStringStringMap(types.DefaultTypeAdapter, map[string]string{"b": "", "a": ""}),
		walked: &walked, sized: &sized,
	}, 2)
	visitor, ok := m.(types.AggregateSizeVisitor)
	require.True(t, ok, "the size that the map holds is not hidden")
	require.EqualValues(t, 7, visitor.AggregateSize(nil))
	require.Equal(t, 1, sized)
	require.Zero(t, walked)
	iterable, ok := m.(traits.Iterable)
	require.True(t, ok)
	for range 3 {
		it := iterable.Iterator()
		var keys []ref.Val
		for it.HasNext() == types.True {
			keys = append(keys, it.Next())
		}
		require.Equal(t, []ref.Val{types.String("a"), types.String("b")}, keys)
	}
	require.Equal(t, 1, walked)
}

// A map in a map of the body is one value however often it is read, so it too is sorted once.
func TestANestedMapIsWrappedOnce(t *testing.T) {
	adapter := orderedAdapter{memo: mapMemo{}}
	inner := map[string]any{"b": 1, "a": 2}
	first, second := adapter.NativeToValue(inner), adapter.NativeToValue(inner)
	require.Same(t, first, second)
}
