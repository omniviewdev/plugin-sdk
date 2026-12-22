package celprofile

import (
	"os"
	"testing"

	"cel.dev/cel-go/cel"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func requireForkRefusal(t *testing.T, err error) {
	t.Helper()
	var operation *resourcev2.ResourceOperationError
	require.ErrorAs(t, err, &operation)
	require.Equal(t, "UNSUPPORTED", operation.Code)
	require.Equal(t, "the CEL profile needs the omniviewdev cel-go fork; add this line to go.mod: "+forkReplace,
		operation.Message)
}

func TestProbeAcceptsTheFork(t *testing.T) {
	answers, err := probeNumeric()
	require.NoError(t, err)
	require.Equal(t, numericAnswers{true, false, false}, answers)
	require.NoError(t, exactNumeric())
}

func TestJudgeRefusesUpstreamAnswers(t *testing.T) {
	for name, answers := range map[string]numericAnswers{
		"cel-go v0.33.1":           {false, true, true},
		"the ordering uncorrected": {false, true, false},
		"the set uncorrected":      {true, false, true},
	} {
		t.Run(name, func(t *testing.T) { requireForkRefusal(t, judgeNumeric(answers)) })
	}
}

// TestForkReplaceIsTheOneInGoMod keeps the line a refusal prints the line the
// SDK itself builds with.
func TestForkReplaceIsTheOneInGoMod(t *testing.T) {
	gomod, err := os.ReadFile("../../go.mod")
	require.NoError(t, err)
	require.Contains(t, string(gomod), "\n"+forkReplace+"\n")
}

// Not parallel: it stands upstream's verdict in for the probe's.
func TestEveryEntryPointRefusesUpstream(t *testing.T) {
	env, err := Parser()
	require.NoError(t, err)
	ast, issues := env.Parse(`true`)
	require.NoError(t, issues.Err())
	checked, issues := env.Compile(`true`)
	require.NoError(t, issues.Err())

	probed := exactNumeric
	t.Cleanup(func() { exactNumeric = probed })
	exactNumeric = func() error { return judgeNumeric(numericAnswers{false, true, true}) }

	var refused *cel.Env
	refused, err = Parser()
	requireForkRefusal(t, err)
	require.Nil(t, refused)
	requireForkRefusal(t, Admit(ast, func(string) bool { return false }))
	requireForkRefusal(t, AdmitRegex(checked))
	options, err := ProgramOptions()
	requireForkRefusal(t, err)
	require.Nil(t, options)
	value, err := ToCEL(resourcev2.Value{Kind: "null"})
	requireForkRefusal(t, err)
	require.Nil(t, value)
}
