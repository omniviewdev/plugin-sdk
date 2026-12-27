package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/pack/cli"
)

// run runs `ov plugin` with args and gives its exit status, output and diagnostics.
func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	command := cli.NewCommand()
	command.SilenceErrors, command.SilenceUsage = true, true
	command.SetFlagErrorFunc(cliexit.FlagError)
	command.SetArgs(args)
	command.SetOut(&out)
	command.SetErr(&diagnostics)
	status := cliexit.Render(args, &out, &diagnostics, command.ExecuteContext(t.Context()))
	return status, out.String(), diagnostics.String()
}

func TestPackWritesAnArchiveOfADataPlugin(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "data-only"))))
	out := filepath.Join(dir, "dist")
	status, printed, diagnostics := run(t, "pack", "--dir", dir, "--out", out)
	require.Zero(t, status, diagnostics)
	require.Equal(t, filepath.Join(out, "data-only.tar.gz")+"\n", printed)
}

func TestARefusedPackExitsAsInvalidAndSaysWhy(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "data-only"))))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "checks", "nodes.yaml"), []byte("schema: c4n4ry\n"), 0o600))
	status, printed, diagnostics := run(t, "pack", "--dir", dir, "--out", filepath.Join(dir, "dist"))
	require.Equal(t, cliexit.StatusInvalid, status)
	require.Empty(t, printed)
	require.Contains(t, diagnostics, "K010 checks/nodes.yaml")
	require.NotContains(t, diagnostics, "c4n4ry")
	require.NoDirExists(t, filepath.Join(dir, "dist"))
}

func TestVerifyReportsAndExitsByItsVerdict(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "data-only"))))
	out := filepath.Join(dir, "dist")
	status, _, diagnostics := run(t, "pack", "--dir", dir, "--out", out)
	require.Zero(t, status, diagnostics)
	archive := filepath.Join(out, "data-only.tar.gz")

	status, printed, diagnostics := run(t, "verify", archive)
	require.Zero(t, status, diagnostics)
	require.Contains(t, printed, "contract.no-host")
	require.Contains(t, printed, "verdict: unverified")

	status, printed, diagnostics = run(t, "verify", archive, "--format", "json")
	require.Zero(t, status, diagnostics)
	require.Contains(t, printed, `"format": "omniview.verify-report/v1"`)

	bad := filepath.Join(dir, "bad.tar.gz")
	require.NoError(t, os.WriteFile(bad, []byte("c4n4ry"), 0o600))
	status, printed, diagnostics = run(t, "verify", bad)
	require.Equal(t, cliexit.StatusInvalid, status)
	require.Empty(t, printed)
	require.NotContains(t, diagnostics, "c4n4ry")

	status, _, _ = run(t, "verify", filepath.Join(dir, "absent.tar.gz"))
	require.Equal(t, cliexit.StatusFailure, status)
}

func TestCommandsRefuseBadUse(t *testing.T) {
	for _, args := range [][]string{
		{"describe"}, {"describe", "a", "b"}, {"pack", "extra"}, {"pack", "--nope"},
		{"pack", "--host-sdk", "x"}, {"verify"},
		{"verify", "a", "--host-sdk", "x"}, {"verify", "a", "--format", "yaml"},
		// An unset variable of a script leaves the flag empty, which is not the same as not asking for a host.
		{"pack", "--host", ""}, {"pack", "--host-sdk", ""}, {"verify", "a", "--host", ""},
		{"verify", "a", "--host-sdk", ""}, {"verify", "a", "--host", "", "--host-sdk", ""},
		{"verify", "a", "--host", "x", "--host-sdk", ""},
	} {
		status, _, _ := run(t, args...)
		require.Equal(t, cliexit.StatusUsage, status, "%v", args)
	}
}
