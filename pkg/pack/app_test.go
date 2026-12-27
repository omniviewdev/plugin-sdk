package pack_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// A kept copy may be replaced or removed by another run: what was opened is read whole, and stays.
func TestAnAppIsReadWholeWhenItIsOpened(t *testing.T) {
	items := []contract.Item{{Key: "export:Stack"}, {Key: "prop:Stack.gap"}}
	surface := contract.Snapshot{
		ID: "host/kit@0", Native: "@omniviewdev/kit", Kind: []string{"ts"}, Direction: "provided",
		Digest: contract.ItemsDigest(items), Items: items,
	}
	snapshot, err := contract.MarshalSnapshot(surface)
	require.NoError(t, err)
	surface.Items = items[:1]
	index, err := contract.MarshalIndex(contract.Index{
		Format: contract.IndexFormat, Build: contract.Build{Owner: "host", Version: "1.0.0"},
		Surfaces: []contract.Snapshot{surface},
	})
	require.NoError(t, err)
	dir := t.TempDir()
	put(t, dir, "index.json", string(index))
	put(t, dir, filepath.Join("snapshots", contract.SnapshotFile(surface.ID)), string(snapshot))

	_, _, members := packed(t)
	changeFacts(t, members, func(facts *contract.Facts) {
		facts.Uses = []contract.Use{{Surface: "host/kit@0", Items: []string{"prop:Stack.gap"}}}
	})

	app, err := pack.ReadApp(dir)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(dir))
	report, notCompared, err := app.Compare(
		contract.Plugin{ID: "backend", Version: "1.0.0"}, []byte(members[contract.FactsFile].content), "")
	require.NoError(t, err)
	require.Equal(t, contract.VerifyPass, report.Verdict, report.Findings)
	require.Equal(t, contract.FitFits, report.Fit)
	require.Empty(t, notCompared)
}
