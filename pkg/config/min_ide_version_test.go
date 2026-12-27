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

// The process of a plugin reads its own manifest with LoadRunning: a key that this SDK does not know is left out and
// named, at any depth, and everything else is held to as Load holds it.
func TestLoadRunningNamesAndLeavesOutUnknownKeys(t *testing.T) {
	manifest := strictBase + "not_yet: 1\nrequires:\n  later: 2\nmaintainers:\n  - name: Ada\n    phone: 3\n"
	var meta config.PluginMeta
	require.Error(t, meta.Load(strings.NewReader(manifest)))
	ignored, err := meta.LoadRunning(strings.NewReader(manifest))
	require.NoError(t, err)
	require.Equal(t, []string{"not_yet", "requires.later", "maintainers[0].phone"}, ignored)
	require.Equal(t, "Ada", meta.Maintainers[0].Name)

	_, err = meta.LoadRunning(strings.NewReader("id: Not Valid\nnot_yet: 1\n"))
	require.ErrorIs(t, err, config.ErrInvalidPluginID)
	_, err = meta.LoadRunning(strings.NewReader(strictBase + "not_yet: &a 1\n"))
	require.ErrorContains(t, err, "anchors")
}

// A capability of a newer SDK is left out as a key of it is, so that the process of a plugin runs on.
func TestLoadRunningNamesAndLeavesOutUnknownCapabilities(t *testing.T) {
	manifest := "id: acme\nversion: 1.0.0\ncapabilities: [resource, holograms, \"Not A Name\"]\n" +
		"holograms: {files: [a.yaml]}\n"
	var meta config.PluginMeta
	require.Error(t, meta.Load(strings.NewReader(manifest)))
	ignored, err := meta.LoadRunning(strings.NewReader(manifest))
	require.NoError(t, err)
	require.Equal(t, []string{"holograms", "capabilities[holograms]", "capabilities[*]"}, ignored)
	require.Equal(t, []string{"resource"}, meta.Capabilities)

	_, err = meta.LoadRunning(strings.NewReader("id: acme\ncapabilities: [resource, 1]\n"))
	require.ErrorContains(t, err, "capabilities must be a list of strings")
}
