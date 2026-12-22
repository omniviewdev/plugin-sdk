package celprofile_test

import (
	"testing"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
)

// TestNumericComparisonsAreExact pins that the SDK builds on the
// omniviewdev/cel-go fork. 9223372036854775807 is 2^63-1 and the double
// 9223372036854775808.0 is 2^63. Upstream cel-go v0.33.1 rounds the integer to
// the double and gets each of these wrong: the first two in its ordering of
// numbers, the last in the set that constant folding builds for `in`. The cases
// are from the fork's receipt, docs/numeric-comparison-review.md.
func TestNumericComparisonsAreExact(t *testing.T) {
	env := checkedEnv(t)
	options, refused := celprofile.ProgramOptions()
	require.NoError(t, refused)
	for _, tc := range []struct {
		source string
		want   types.Bool
	}{
		{`dyn(9223372036854775807) < 9223372036854775808.0`, types.True},
		{`dyn(9223372036854775808.0) <= 9223372036854775807`, types.False},
		{`dyn(9223372036854775808.0) in [9223372036854775807]`, types.False},
	} {
		t.Run(tc.source, func(t *testing.T) {
			ast, issues := env.Compile(tc.source)
			require.NoError(t, issues.Err())
			program, err := env.Program(ast, options...)
			require.NoError(t, err)
			out, _, err := program.Eval(cel.NoVars())
			require.NoError(t, err)
			require.Equal(t, tc.want, out)
		})
	}
}
