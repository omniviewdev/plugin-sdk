//go:build unix

package plugincheck_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

const borrowing = `capabilities: [resource]
requires:
  connections:
    - plugin: owner
      grants:
        - {operations: [get, update], resource_types: [a/nodes]}
        - {operations: [get], resource_types: [a/pools]}
`

// ownerDir is the folder of an owner that exports the types for get, and a/nodes for update.
func ownerDir(t *testing.T, types string) string {
	t.Helper()
	const export = "id: owner\nexports:\n  connections:\n    operations: [get, update]\n    resource_types: "
	return write(t, map[string]string{"plugin.yaml": export + "[" + types + "]\n"})
}

func notExported(report plugincheck.Report) []string {
	var said []string
	for _, f := range report.Findings {
		if f.Rule == plugincheck.RuleNotExported {
			said = append(said, string(f.Severity)+" "+f.Message)
		}
	}
	slices.Sort(said)
	return said
}

func TestCheckWarnsOfWhatAnOwnerDoesNotExport(t *testing.T) {
	head, _, found := strings.Cut(manifest, "capabilities:")
	require.True(t, found)
	plugin := goFiles(files(), goMain)
	plugin["plugin.yaml"] = head + borrowing
	dir := write(t, plugin)

	report := check(t, plugincheck.Options{Dir: dir, Quick: true, Owners: []string{ownerDir(t, "a/nodes")}})

	warned := string(contract.SeverityWarning) + " owner does not export a/pools for get: "
	assert.Equal(t, []string{warned + "the app does not start the plugin."}, notExported(report))
	require.Len(t, report.Asks.Connections, 2, "a grant is said apart from another")
	assert.Equal(t, []string{"get", "update"}, report.Asks.Connections[0].Operations)
	assert.Equal(t, 1, report.Asks.Connections[0].ResourceTypes)
	assert.Equal(t, []string{"get"}, report.Asks.Connections[1].Operations)

	plugin["plugin.yaml"] += "      optional: true\n"
	report = check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true, Owners: []string{ownerDir(t, "a/nodes")}})
	assert.Equal(t, []string{warned + "the plugin runs without it."}, notExported(report))

	report = check(t, plugincheck.Options{Dir: dir, Quick: true, Owners: []string{ownerDir(t, "a/nodes, a/pools")}})
	assert.Empty(t, notExported(report))

	bare := write(t, map[string]string{"plugin.yaml": "id: owner\n"})
	report = check(t, plugincheck.Options{Dir: dir, Quick: true, Owners: []string{bare}})
	assert.Len(t, notExported(report), 2, "each type that an owner without exports does not offer")
}
