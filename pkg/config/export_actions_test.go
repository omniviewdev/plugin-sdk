package config_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// An export names the actions that a fix of another plugin's check may suggest. Naming one opens nothing by itself:
// only a type that is lent for update is changed.

func exporting(t *testing.T, lines string) (config.PluginMeta, error) {
	t.Helper()
	var meta config.PluginMeta
	const head = "id: owner\nname: Owner\nversion: 1.0.0\ncapabilities: [resource]\nexports:\n  connections:\n"
	err := meta.Load(strings.NewReader(head + lines))
	return meta, err
}

func TestAnExportNamesTheActionsThatOthersMaySuggest(t *testing.T) {
	meta, err := exporting(t, `    operations: [get, update]
    resource_types: [k8s:/pools]
    actions: [restart, pools.scale]
`)

	require.NoError(t, err)
	require.NoError(t, meta.Validate())
	assert.Equal(t, []string{"restart", "pools.scale"}, meta.Exports.Connections.Actions)
}

func TestAnExportOfActionsIsRefusedWhereItCannotBeMeant(t *testing.T) {
	lent := "    operations: [get, update]\n    resource_types: [k8s:/pools]\n"
	many := make([]string, 101)
	for i := range many {
		many[i] = "a" + strconv.Itoa(i)
	}
	for name, export := range map[string]string{
		"no type is lent for update": "    operations: [get]\n    resource_types: [k8s:/pools]\n    actions: [restart]\n",
		"an empty list":              lent + "    actions: []\n",
		"an empty name":              lent + "    actions: [\"\"]\n",
		"a name written twice":       lent + "    actions: [restart, restart]\n",
		"a name of 129 bytes":        lent + "    actions: [" + strings.Repeat("a", 129) + "]\n",
		"a control character":        lent + "    actions: [\"re\\nstart\"]\n",
		"a hidden mark":              lent + "    actions: [\"re\\u202Estart\"]\n",
		"101 names":                  lent + "    actions: [" + strings.Join(many, ", ") + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			meta, err := exporting(t, export)
			require.NoError(t, err)

			assert.Error(t, meta.Validate())
		})
	}
}

// A further grant that lends update is enough for the list to mean something.
func TestAnExportOfActionsMayLendUpdateInAFurtherGrant(t *testing.T) {
	meta, err := exporting(t, `    operations: [get]
    resource_types: [k8s:/nodes]
    grants:
      - operations: [get, update]
        resource_types: [k8s:/pools]
    actions: [restart]
`)

	require.NoError(t, err)
	assert.NoError(t, meta.Validate())
}
