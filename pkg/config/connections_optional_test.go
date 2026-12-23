package config_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func TestARequirementMayBeOptional(t *testing.T) {
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(`
id: consumer
requires:
  connections:
    - plugin: owner
      operations: [get]
      resource_types: [a/b]
      optional: true
    - plugin: other
      operations: [get]
      resource_types: [a/b]
`)))
	require.NoError(t, meta.Validate())

	require.Len(t, meta.Requires.Connections, 2)
	assert.True(t, meta.Requires.Connections[0].Optional)
	assert.False(t, meta.Requires.Connections[1].Optional)
}
