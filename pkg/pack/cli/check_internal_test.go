package cli

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

// A stage with errors may also have stopped early: why it did is said.
func TestAStageThatFailedAndStoppedSaysWhy(t *testing.T) {
	text := checkText(plugincheck.Report{Verdict: "fail", Stages: []plugincheck.Stage{
		{Stage: plugincheck.StageUI, State: plugincheck.StateFailed, Reason: "pnpm run build did not end within 10m0s"},
		{Stage: plugincheck.StageGo, State: plugincheck.StateFailed},
	}})
	require.Contains(t, text, "not finished: ui (pnpm run build did not end within 10m0s)\n")
	require.NotContains(t, text, "go (")
}
