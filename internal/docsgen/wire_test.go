package docsgen_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/docsgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// updateEnvironment makes the drift test rewrite the table in the guide instead of failing on it.
const updateEnvironment = "DOCSGEN_UPDATE"

const guideFilePermissions = 0o644

// extraRows is the rows of the guide that are not a surface of pkg/contract: the cookie key of the handshake.
const extraRows = 1

func TestCapabilitiesGuideCarriesTheWireVersionsOfTheCode(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "capabilities.md")
	doc, err := os.ReadFile(path)
	require.NoError(t, err)

	if os.Getenv(updateEnvironment) != "" {
		updated, updateErr := docsgen.Update(string(doc), docsgen.WireRows())
		require.NoError(t, updateErr)
		require.NoError(t, os.WriteFile(path, []byte(updated), guideFilePermissions))
		return
	}
	require.NoError(t, docsgen.Check(string(doc), docsgen.WireRows()),
		"a wire constant changed without the table in docs/capabilities.md: "+
			"run `%s=1 go test ./internal/docsgen` and commit the guide", updateEnvironment)
}

func TestAChangedConstantFailsTheCheck(t *testing.T) {
	rows := docsgen.WireRows()
	require.NotEmpty(t, rows)
	guide := "before\n" + docsgen.TableStart + "\n" + docsgen.TableEnd + "\nafter\n"
	current, err := docsgen.Update(guide, rows)
	require.NoError(t, err)
	require.NoError(t, docsgen.Check(current, rows))

	for index := range rows {
		changed := slices.Clone(rows)
		changed[index].Value += "1"
		require.ErrorIs(t, docsgen.Check(current, changed), docsgen.ErrStale, rows[index].Contract)
	}
}

// The guide's table is the contract table: one row for each surface of pkg/contract, in its order, so a surface
// added to the table is a row in the guide and a surface removed is a row less.
func TestEverySurfaceOfTheTableHasARow(t *testing.T) {
	surfaces := contract.Surfaces()
	rows := docsgen.WireRows()
	require.Len(t, rows, len(surfaces)+extraRows)
	for index, surface := range surfaces {
		require.Equal(t, surface.ID, rows[index].Surface)
		require.NotEmpty(t, rows[index].Contract, surface.ID)
		require.NotEmpty(t, rows[index].Value, surface.ID)
		require.Contains(t, rows[index].Symbol, "contract."+surface.Native, surface.ID)
	}
}

func TestAGuideWithoutTheMarkersIsRefused(t *testing.T) {
	rows := docsgen.WireRows()
	for name, guide := range map[string]string{
		"none":       "text\n",
		"end first":  docsgen.TableEnd + "\n" + docsgen.TableStart + "\n",
		"two tables": docsgen.TableStart + docsgen.TableEnd + docsgen.TableStart + docsgen.TableEnd,
	} {
		_, err := docsgen.Update(guide, rows)
		require.ErrorIs(t, err, docsgen.ErrMarkers, name)
	}
}
