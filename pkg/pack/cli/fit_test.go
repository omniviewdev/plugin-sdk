package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

// An author reads first which way the plugin does not fit, in the words of the app; with no host nothing is said.
func TestVerifyLeadsWithTheFit(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "data-only"))))
	out := filepath.Join(dir, "dist")
	status, _, diagnostics := run(t, "pack", "--dir", dir, "--out", out)
	require.Zero(t, status, diagnostics)
	archive := filepath.Join(out, "data-only.tar.gz")

	status, printed, diagnostics := run(t, "verify", archive, "--format", "json")
	require.Zero(t, status, diagnostics)
	require.Contains(t, printed, `"fit": "unknown"`)

	// A host that lacks every surface of the SDK that the plugin uses.
	host := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(host, "index.json"), []byte(
		`{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},"surfaces":[]}`), 0o600))
	sdk := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(sdk, "pkg", "contract"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sdk, "pkg", "contract", "index.json"), []byte(
		`{"format":"omniview.contract-index/v1","build":{"owner":"sdk","version":"dev"},"surfaces":[]}`), 0o600))

	status, printed, diagnostics = run(t, "verify", archive, "--host", host, "--host-sdk", sdk)
	require.Equal(t, cliexit.StatusInvalid, status, diagnostics)
	first, rest, _ := strings.Cut(printed, "\n")
	require.Regexp(t, `^uses something this Omniview does not have: sdk/[a-z-]+@[0-9]+ is not here$`, first)
	require.Contains(t, rest, "K001 error")
	require.Contains(t, rest, "verdict: fail")
}
