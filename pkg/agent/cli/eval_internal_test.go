package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

// runEval runs "agent eval" in plugin folder dir with the test seam h and the test binary as runner.
func runEval(t *testing.T, h hooks, dir string) (int, string, string) {
	t.Helper()
	t.Setenv("OV_EVAL_CLI_TEST_HELPER", "scripted")
	group := &cobra.Command{Use: "agent", SilenceErrors: true, SilenceUsage: true}
	group.AddCommand(evalCommand(h))
	root := &cobra.Command{Use: "ov", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(group)
	args := []string{"agent", "eval", dir, "--run", "r1", "--runner", os.Args[0]}
	var out, diagnostics bytes.Buffer
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	status := cliexit.Render(args, &out, &diagnostics, root.ExecuteContext(t.Context()))
	return status, out.String(), diagnostics.String()
}

func newWidgets(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	t.Chdir(work)
	group := &cobra.Command{Use: "agent", SilenceErrors: true, SilenceUsage: true}
	group.AddCommand(newCommand(hooks{}))
	root := &cobra.Command{Use: "ov", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(group)
	root.SetArgs([]string{"agent", "new", "widgets"})
	root.SetOut(&bytes.Buffer{})
	require.NoError(t, root.ExecuteContext(t.Context()))
	return filepath.Join(work, "widgets")
}

// A failed write removes what the run created and nothing else: not the run folder that another creator
// put at a name, not the results of an earlier run.
func TestEvalRollbackKeepsWhatItDidNotCreate(t *testing.T) {
	dir := newWidgets(t)
	earlier := filepath.Join(dir, ".ov", "agent-evals", "inspect_resource", "earlier")
	require.NoError(t, os.MkdirAll(earlier, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(earlier, "grading.json"), []byte("{}\n"), 0o600))
	before := snapshot(t, dir)

	status, out, diagnostics := runEval(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if strings.HasSuffix(name, "/r1/grading.json") {
			// A folder at the name of the last file makes its create fail.
			require.NoError(t, root.Mkdir(name, 0o750))
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Empty(t, out)

	after := snapshot(t, dir)
	for name, text := range before {
		require.Equal(t, text, after[name], name)
	}
	extra := map[string]string{}
	for name, text := range after {
		if _, ok := before[name]; !ok {
			extra[name] = text
		}
	}
	require.Equal(t, map[string]string{
		".ov/agent-evals/inspect_resource/r1/":              "",
		".ov/agent-evals/inspect_resource/r1/grading.json/": "",
	}, extra, "the run's own files are removed; the folder made by the other creator and the folder that holds it stay")
}

// The results of the run go into the run folder this run made, and the run folder is not one it found.
func TestEvalRefusesARunFolderAnotherCreatorMade(t *testing.T) {
	dir := newWidgets(t)
	status, _, diagnostics := runEval(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if strings.HasSuffix(name, "/r1") {
			require.NoError(t, root.Mkdir(name, 0o750))
			theirs := filepath.Join(dir, filepath.FromSlash(name), "theirs.txt")
			require.NoError(t, os.WriteFile(theirs, []byte("theirs\n"), 0o600))
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Equal(t, "agent_eval_failed: the run r1 of the skill already exists\n", diagnostics)
	after := snapshot(t, dir)
	require.Equal(t, "theirs\n", after[".ov/agent-evals/inspect_resource/r1/theirs.txt"])
	require.NotContains(t, after, ".ov/agent-evals/inspect_resource/r1/baseline.json")
}
