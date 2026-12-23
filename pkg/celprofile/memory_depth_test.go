package celprofile_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/celprofile"
)

// evaluate runs source over self under the options of the profile.
func evaluate(t *testing.T, source string, self any) error {
	t.Helper()
	parser, err := celprofile.Parser()
	require.NoError(t, err)
	env, err := parser.Extend(cel.Variable("self", cel.DynType))
	require.NoError(t, err)
	ast, issues := env.Compile(source)
	require.NoError(t, issues.Err())
	options, err := celprofile.ProgramOptions()
	require.NoError(t, err)
	program, err := env.Program(ast, options...)
	require.NoError(t, err)
	_, _, err = program.Eval(map[string]any{"self": self})
	return err
}

// A check per container of a real Pod is within the memory limit: a body is deeper than the five levels that the
// engine's own calculator counts before it calls a value too large.
func TestACheckPerContainerOfARealPodIsWithinTheMemoryLimit(t *testing.T) {
	data, err := os.ReadFile("testdata/pod.json")
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(data, &body))
	self := map[string]any{"body": body}
	for _, source := range []string{
		`self.body.spec.containers.exists(c, c.image.endsWith(":latest"))`,
		`self.body.status.containerStatuses.exists(s, has(s.state.waiting) && s.state.waiting.reason == "CrashLoopBackOff")`,
		`self.body.spec.containers.all(c, has(c.resources))`,
		`self.body.spec.volumes.exists(v, has(v.projected))`,
		`self.body.metadata.labels.size() > 0 && self.body.spec != null`,
	} {
		require.NoError(t, evaluate(t, source, self), source)
	}
}

// nested holds value under depth lists.
func nested(value any, depth int) any {
	for range depth {
		value = []any{value}
	}
	return value
}

// The limit holds however deep what is large is: it is counted down to the depth, and what is deeper counts as over.
func TestAValueOverTheMemoryLimitIsRefusedAtAnyDepth(t *testing.T) {
	large := make([]any, 9000)
	for i := range large {
		large[i] = strings.Repeat("x", 80)
	}
	for _, depth := range []int{1, 8, 40, 62} {
		err := evaluate(t, `self.body != null`, map[string]any{"body": nested(large, depth)})
		require.ErrorContains(t, err, "memory", "large under %d levels", depth)
	}
	require.NoError(t, evaluate(t, `self.body != null`, map[string]any{"body": nested("x", celprofile.MaxMemoryDepth-2)}))
	err := evaluate(t, `self.body != null`, map[string]any{"body": nested("x", celprofile.MaxMemoryDepth+1)})
	require.ErrorContains(t, err, "memory", "what is deeper than the depth is over, however small")
}
