package pack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const checksManifest = `id: acme-checks
version: 0.1.0
name: Widget checks
description: Checks of a widget.
capabilities: [checks]
min_ide_version: 0.37.0
requires: {connections: [{plugin: acme, operations: [catalog, get, enumerate], resource_types: ["acme::v1::Widget"]}]}
checks: {packs: [checks/widget.yaml]}
`

const widgetChecks = `schema: omniview.checks/v1
checks:
  - id: acme-checks/widget.stopped
    version: 1.0.0
    title: A widget stopped
    category: availability
    class: widgets.widget.stopped
    severity: error
    maturity: stable
    target: { provider: acme, type: acme::v1::Widget }
    when: self.facts.stopped == true
    message: "Widget {self.facts.name} stopped"
    docs: docs/stopped.md
    fixes:
      - { id: by-hand, title: Start it by hand, steps: fixes/start.md }
`

func checksPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "plugin.yaml", checksManifest)
	put(t, dir, "checks/widget.yaml", widgetChecks)
	put(t, dir, "docs/stopped.md", "# A widget stopped\n")
	put(t, dir, "fixes/start.md", "Start the widget.\n")
	return dir
}

// The files that a check names are read by a host from the installed plugin, so a package holds them.
func TestAPackHoldsTheFilesThatItsChecksName(t *testing.T) {
	dir := checksPlugin(t)
	result, err := pack.Build(t.Context(), pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")})
	require.NoError(t, err)
	_, members := read(t, result.Written[0])
	assert.Equal(t, "# A widget stopped\n", members["docs/stopped.md"].content)
	assert.Equal(t, "Start the widget.\n", members["fixes/start.md"].content)

	report, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: result.Written[0]})
	require.NoError(t, err)
	for _, finding := range report.Findings {
		assert.NotEqual(t, contract.SeverityError, finding.Severity, finding.Message)
	}
}

func TestAFileThatACheckNamesAndIsNotThereIsRefused(t *testing.T) {
	dir := checksPlugin(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "docs", "stopped.md")))
	require.NoError(t, os.Remove(filepath.Join(dir, "fixes", "start.md")))
	findings := refusals(t, dir)
	require.Len(t, findings, 2)
	assert.Contains(t, findings[0].Message, "docs/stopped.md")
	assert.Contains(t, findings[1].Message, "fixes/start.md")
}

// A host shows no file of a check over 64 KiB, so a package does not take one.
func TestAFileOfACheckThatNoHostShowsIsRefused(t *testing.T) {
	dir := checksPlugin(t)
	put(t, dir, "fixes/start.md", strings.Repeat("a", 64<<10+1))
	findings := refusals(t, dir)
	require.Len(t, findings, 1)
	assert.Contains(t, findings[0].Message, "fixes/start.md")

	put(t, dir, "fixes/start.md", strings.Repeat("a", 64<<10))
	require.NoError(t, pack.CheckData(dir))
}
