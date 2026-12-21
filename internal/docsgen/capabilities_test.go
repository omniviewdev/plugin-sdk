package docsgen_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// The guide lists every manifest capability name once, in table order, and no other.
func TestCapabilitiesGuideListsTheCapabilityList(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "capabilities.md"))
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(doc), "<!-- capability-names:start")
	require.True(t, ok, "docs/capabilities.md lost its capability-names start marker")
	table, _, ok := strings.Cut(rest, "<!-- capability-names:end -->")
	require.True(t, ok, "docs/capabilities.md lost its capability-names end marker")

	var names []string
	for _, line := range strings.Split(table, "\n") {
		cell, _, found := strings.Cut(strings.TrimPrefix(line, "| `"), "` |")
		if strings.HasPrefix(line, "| `") && found {
			names = append(names, cell)
		}
	}
	require.Equal(t, capability.Names(), names)
}
