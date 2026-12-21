package cli //nolint:testpackage // Check the escape of a manifest error, which no manifest can be made to hold.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShownEscapesWhatAManifestErrorCanHold(t *testing.T) {
	got := shown("plugin.yaml: line 3: key \"\x1b[31mred\x07\" \u202e is <not> known\n  at $")
	require.Equal(t, `plugin.yaml: line 3: key \"\x1b[31mred\a\" \u202e is <not> known at $`, got)
	require.Equal(t, `\xff\xfe`, shown("\xff\xfe"))
}

func TestShownIsBounded(t *testing.T) {
	got := shown(strings.Repeat("a", maxShownBytes+100))
	require.Equal(t, strings.Repeat("a", maxShownBytes)+"...", got)
}
