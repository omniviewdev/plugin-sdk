package contract_test

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// app is the contract of one build of Omniview, from testdata/fit: its index, merged with the index of the SDK it
// pins as the app merges them, and the snapshots of both.
func app(t *testing.T, commit string) (contract.Index, fstest.MapFS) {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", "fit", "app-"+commit+".tar.gz"))
	require.NoError(t, err)
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	require.NoError(t, err)
	files := fstest.MapFS{}
	for reader := tar.NewReader(unzipped); ; {
		header, next := reader.Next()
		if errors.Is(next, io.EOF) {
			break
		}
		require.NoError(t, next)
		data, read := io.ReadAll(reader)
		require.NoError(t, read)
		files[header.Name] = &fstest.MapFile{Data: data}
	}
	index, err := contract.ParseIndex(files["host.json"].Data)
	require.NoError(t, err)
	sdk, err := contract.ParseIndex(files["sdk.json"].Data)
	require.NoError(t, err)
	index.Surfaces = append(index.Surfaces, sdk.Surfaces...)
	return index, files
}

// The contract.json of real archives against the indexes of real app builds: a plugin that runs on a build is never
// said not to fit it. Each refusal here is one of a build that lacks what the plugin uses.
//
// The archives (darwin_arm64): Kubernetes 0.21.3-feature-ui-next.493.1 and .506.1 and AWS 0.1.4 of its packing branch,
// from their CI runs; Karpenter 686dfc7 and GitHub Actions c6140ed, packed with `ov plugin pack`. The builds are
// commits of omniviewdev/omniview: ea97d5992e (26 Dec), 008a300f44 (25 Dec, evening) and 5e69f619b0 (25 Dec, 02:43,
// kit revision 17).
func TestRealPluginsAgainstRealBuilds(t *testing.T) {
	const (
		head, evening, early = "ea97d5992e", "008a300f44", "5e69f619b0"
		fits                 = contract.FitFits
	)
	table := map[string]map[string]contract.Fit{
		"kubernetes-493": {head: fits, evening: fits, early: contract.FitTooNew},
		"kubernetes-506": {head: fits, evening: fits, early: contract.FitTooNew},
		"aws-k4":         {head: fits, evening: fits, early: fits},
		"karpenter":      {head: fits, evening: fits, early: fits},
		// host/kit-cells@0 came after these two builds, and nothing says it is newer: missing.
		"github-actions": {head: fits, evening: contract.FitMissing, early: contract.FitMissing},
	}
	for _, commit := range []string{head, evening, early} {
		index, snapshots := app(t, commit)
		folder, err := snapshots.Sub("snapshots")
		require.NoError(t, err)
		for plugin, want := range table {
			t.Run(commit+"/"+plugin, func(t *testing.T) {
				data, read := os.ReadFile(filepath.Join("testdata", "fit", plugin+".json"))
				require.NoError(t, read)
				report := contract.CheckDocumentWithFolder(contract.Plugin{}, data, index, folder)
				require.Equal(t, want[commit], report.Fit, "%s %v", report.Reason, report.Findings)
				require.Equal(t, want[commit] != fits, report.Fit.Refuses(), report.Findings)
			})
		}
	}
}

// The same Karpenter archive with a use of a surface that Kubernetes would own: no app index can hold it, so it is no
// reason to refuse.
func TestARealPluginThatUsesAnotherPluginsSurfaceIsNotRefused(t *testing.T) {
	index, snapshots := app(t, "ea97d5992e")
	folder, err := snapshots.Sub("snapshots")
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join("testdata", "fit", "karpenter.json"))
	require.NoError(t, err)
	facts, err := contract.ParseFacts(data)
	require.NoError(t, err)
	facts.Uses = append(facts.Uses, need("kubernetes/extension-points@1", 0))

	report := contract.CheckWithFolder(facts, index, folder)
	require.Equal(t, contract.VerifyFail, report.Verdict)
	require.Equal(t, contract.FitUnknown, report.Fit, report.Reason)
	require.False(t, report.Fit.Refuses())
}
