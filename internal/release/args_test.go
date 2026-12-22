package release

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The contract rules of a release run the whole of internal/contractgen, never a chosen few of its tests: a stale
// committed index (TestCommittedFilesAreAFreshGeneration) is found whatever the baseline is. With a baseline the
// previous tag is named and required; without one, -against is given empty and explicitly, because left out it defaults to
// origin/main, which is not the previous tag.
func TestTheContractRulesRunWholeAndNameTheirBaseline(t *testing.T) {
	require.Equal(t,
		[]string{"test", "./internal/contractgen", "-count=1", "-against=v0.60.0", "-against-required"},
		contractArgs("v0.60.0", true))
	require.Equal(t,
		[]string{"test", "./internal/contractgen", "-count=1", "-against="},
		contractArgs("v0.59.0", false))
}
