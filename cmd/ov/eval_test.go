package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The context that main hands to run is cancelled by an interrupt. A run that is cancelled stops, writes
// nothing and exits with the tool-failure status; the runner is never started.
func TestEvalStopsWhenTheContextIsCancelled(t *testing.T) {
	t.Chdir(t.TempDir())
	status, _, diagnostics := execute(t, "agent", "new", "widgets")
	require.Zero(t, status, diagnostics)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, errOut bytes.Buffer
	status = run(ctx, []string{"agent", "eval", "widgets", "--runner", filepath.Join(os.TempDir(), "no-such-runner")},
		&out, &errOut)
	require.Equal(t, 5, status)
	require.Empty(t, out.String())
	require.Equal(t, "agent_eval_failed: skill inspect_resource: case 1 (unexpected-state): "+
		"the baseline answer failed: interrupted\n", errOut.String())
	require.NoDirExists(t, filepath.Join("widgets", ".ov"))
}
