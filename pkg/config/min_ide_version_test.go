package config_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func TestLoadReadsTheOldestOmniviewAPluginRunsOn(t *testing.T) {
	for _, version := range []string{"0.37.0", "1.2.3"} {
		var meta config.PluginMeta
		require.NoError(t, meta.Load(strings.NewReader(strictBase+"min_ide_version: "+version+"\n")))
		require.Equal(t, version, meta.MinIDEVersion)
	}
}

func TestLoadRefusesAMinimumThatIsNotAVersion(t *testing.T) {
	for _, value := range []string{"0.37", "1.2.3-rc.1", "v0.37.0", "latest", `">= 0.37.0"`, "00.37.0"} {
		var meta config.PluginMeta
		require.ErrorContains(t, meta.Load(strings.NewReader(strictBase+"min_ide_version: "+value+"\n")),
			"min_ide_version", value)
	}
}
